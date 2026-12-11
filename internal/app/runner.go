package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	// maxSteps bounds the model calls of one task, Auto Reviews included,
	// so a model that never finishes cannot spend without end.
	maxSteps = 50
	// maxCutAnswers is how many answers in a row the output cap may cut
	// before the task fails: the model keeps writing more than fits.
	maxCutAnswers = 3
	// maxOutputTokens caps one answer, reasoning included.
	maxOutputTokens = 16384
)

var (
	// errStopped is the cause of a runner's context when its task's owner
	// stops it.
	errStopped = errors.New("the task was stopped")
	// errTaskEnded tells a runner started for a task that ended before it
	// to exit.
	errTaskEnded = errors.New("the task has ended")
)

// taskEnd ends a task with status, which is Done or Failed.
type taskEnd struct {
	status port.TaskStatus
}

func (e *taskEnd) Error() string {
	return fmt.Sprintf("the task ends %s %s", e.status.State, e.status.Problem)
}

func failed(problem port.TaskProblem) error {
	return &taskEnd{port.TaskStatus{State: port.TaskFailed, Problem: problem}}
}

// runner drives one task of one bot through the states of port.TaskState,
// as the only writer of its status, in a bounded loop of model calls and
// tool calls (a ReAct loop). Messages posted while it runs are held in
// storage until the next model call appends them to the transcript.
type runner struct {
	a      *agent
	bot    port.BotID
	task   port.TaskID
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}
	// resumed is closed once the runner's first transaction, which
	// settles what a restart cut short, has ended.
	resumed chan struct{}
	// decided is signalled when a card of the task is decided.
	decided chan struct{}

	// Only the runner's goroutine uses these.
	status port.TaskStatus
	// origin is what started the task, which sets when its cards lapse.
	origin port.TaskOrigin
	// tainted is whether the next call follows a turn that read outside
	// content (Invariant 5).
	tainted bool
	// steps counts the task's model calls that answered, its Auto Reviews
	// included, as TaskModelCalls counts them, for maxSteps.
	steps int
	env   *taskEnv
	// ran holds the results of the calls of the answer being acted on that
	// have run, until runCalls stores them as one tool message. A task cut
	// short in between answers those calls with them, so the transcript
	// tells the model what the call records say.
	ran []port.ToolResultPart

	mu sync.Mutex
	// +checklocks:mu
	closed bool
	// +checklocks:mu
	stoppedBy string
}

// runnerFor returns the runner of bot, starting one for task when the bot
// has none. A runner of another task is the bot's last one, still ending;
// the caller waits for it.
func (a *agent) runnerFor(bot port.BotID, task port.TaskID) (*runner, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.closing {
		return nil, errShuttingDown
	}

	if r, ok := a.runners[bot]; ok {
		return r, nil
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	r := &runner{a: a, bot: bot, task: task, ctx: ctx, cancel: cancel, done: make(chan struct{}), resumed: make(chan struct{}), decided: make(chan struct{}, 1)}
	a.runners[bot] = r
	a.work.Go(r.run)

	return r, nil
}

// wait returns once the runner has exited, or with the cause of ctx.
func (r *runner) wait(ctx context.Context) error {
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// stop ends the task as stopped by actor, from whatever it is doing.
func (r *runner) stop(actor string) {
	r.mu.Lock()
	if r.stoppedBy == "" {
		r.stoppedBy = actor
	}
	r.mu.Unlock()

	r.cancel(errStopped)
}

// join holds po for the next model call and logs it in one transaction, so
// a message the chat shows is never lost with the process, unless the runner
// no longer takes messages.
func (r *runner) join(ctx context.Context, po post) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return false, nil
	}

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.HoldMessage(ctx, r.bot, userMessage(po.text)); err != nil {
			return err
		}

		return appendEvents(ctx, tx, po.actor, posted(r.bot, r.task, port.MessageUser, po.text))
	})
	if err != nil {
		return false, err
	}

	return true, nil
}

// closeIfIdle stops taking messages when none is held, so the task can end
// without one; it reports whether it did. The messages held since the last
// model call join the transcript for the next.
func (r *runner) closeIfIdle(ctx context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var held int

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		held, err = tx.AppendHeld(ctx, r.bot)

		return err
	})
	if err != nil {
		return false, fmt.Errorf("append the held messages: %w", err)
	}

	r.closed = held == 0

	return r.closed, nil
}

// close stops taking messages.
func (r *runner) close() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.closed = true
}

func (r *runner) run() {
	defer r.exit()

	err := r.drive(r.ctx)
	cause := context.Cause(r.ctx)

	var end *taskEnd

	switch {
	case errors.Is(cause, errStopped):
		r.mu.Lock()
		actor := r.stoppedBy
		r.mu.Unlock()

		r.finish(port.TaskStatus{State: port.TaskDone, Stopped: true}, actor)
	case errors.Is(cause, errShuttingDown), errors.Is(err, errTaskEnded):
		r.keepRan()
	case errors.As(err, &end):
		r.finish(end.status, botStream(r.bot))
	default:
		slog.ErrorContext(r.ctx, "a task failed", "bot", r.bot, "task", r.task, "err", err)
		r.finish(port.TaskStatus{State: port.TaskFailed, Problem: port.ProblemInternal}, botStream(r.bot))
	}
}

// keepRan stores the results of the calls that ran when the runner exits
// without ending its task, since a restart would lose them; the calls cut
// short are answered with them, since a call's result must follow it. The
// messages held stay held for the task's next model call, or the bot's
// next task's first.
func (r *runner) keepRan() {
	ctx := context.WithoutCancel(r.ctx)

	if len(r.ran) == 0 {
		return
	}

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		transcript, err := tx.Transcript(ctx, r.bot)
		if err != nil {
			return err
		}

		calls := unanswered(transcript)
		if len(calls) == 0 {
			return nil
		}

		return r.appendResults(ctx, tx, r.answerRest(calls, unrunAnswer{why: serverStopped}))
	})
	if err != nil {
		slog.ErrorContext(ctx, "the results of the calls that ran could not be stored", "bot", r.bot, "task", r.task, "err", err)
	}
}

func (r *runner) exit() {
	r.close()

	if r.env != nil && r.a.computers.backend() == nil {
		r.a.computers.machine(r.env.owner).releaseAgent(context.WithoutCancel(r.ctx), r.bot)
	}

	r.a.mu.Lock()
	if r.a.runners[r.bot] == r {
		delete(r.a.runners, r.bot)
	}
	closing := r.a.closing
	r.a.mu.Unlock()

	r.cancel(nil)
	close(r.done)

	// A channel message that came in while the bot worked starts its task
	// now. The runner's own work.Go still counts, so this Go comes before
	// shutdown's Wait can return.
	if !closing && r.a.channelsServed() {
		r.a.work.Go(func() { r.a.redispatch(context.WithoutCancel(r.ctx), r.bot) })
	}
}

// drive runs the task until it ends: it returns a *taskEnd, or the error
// that cut it short.
func (r *runner) drive(ctx context.Context) error {
	b, taken, err := r.resume(ctx)
	close(r.resumed)

	if err != nil {
		return err
	}

	caps, err := r.capabilities(ctx, b.Model)
	if err != nil {
		return err
	}

	var mem memoryOf

	err = r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		mem, err = memoryOfBot(ctx, tx, b)

		return err
	})
	if err != nil {
		return err
	}

	r.env = &taskEnv{r: r, owner: b.Owner, model: b.Model, caps: caps, memory: mem}

	tools, err := r.a.toolsFor(ctx, b, r.task, caps)
	if err != nil {
		return err
	}
	r.env.screenAnswers = tools.builtinComputer && caps.Computer == port.ComputerActions
	r.steps = taken

	for cut := 0; ; {
		ans, err := r.turn(ctx, b, tools)
		if err != nil {
			return err
		}

		cut, err = r.act(ctx, ans, tools, cut)
		if err != nil {
			return err
		}
	}
}

// capabilities returns what the bot's model can do, and fails the task on
// the model when the deployment no longer offers it.
func (r *runner) capabilities(ctx context.Context, model port.ModelRef) (port.ModelCapabilities, error) {
	if r.a.model == nil {
		return port.ModelCapabilities{}, failed(port.ProblemModel)
	}

	caps, err := r.a.model.Capabilities(model)
	if err != nil {
		slog.ErrorContext(ctx, "the bot's model is no longer offered", "bot", r.bot, "model", model, "err", err)

		return port.ModelCapabilities{}, failed(port.ProblemModel)
	}

	return caps, nil
}

// turn makes one model call with the transcript as it stands, the messages
// posted since the last call included, and stores the answer.
func (r *runner) turn(ctx context.Context, b port.Bot, tools toolbox) (answer, error) {
	transcript, err := r.readTranscript(ctx)
	if err != nil {
		return answer{}, err
	}

	memory, err := r.recall(ctx, r.env.memory)
	if err != nil {
		return answer{}, err
	}

	r.tainted = r.tainted || b.ReadOutside || readsOutside(transcript) || memory.untrusted || tools.outside() || runsOnOthersText(b)

	return r.ask(ctx, port.ModelRequest{
		Model:           b.Model,
		Instructions:    b.Instructions + memory.text,
		Transcript:      transcript,
		Tools:           tools.specs(),
		Computer:        tools.builtinComputer,
		MaxOutputTokens: maxOutputTokens,
		Search:          r.env.caps.Search,
	})
}

// act runs the tool calls of ans and returns how many answers in a row the
// output cap cut. A task that has nothing left to do ends Done.
func (r *runner) act(ctx context.Context, ans answer, tools toolbox, cut int) (int, error) {
	switch ans.stop {
	case port.StopRefusal:
		return 0, errors.Join(r.answerUnrun(ctx, ans, "the provider refused the request"), failed(port.ProblemModel))
	case port.StopMaxTokens:
		if cut+1 == maxCutAnswers {
			return 0, errors.Join(r.answerUnrun(ctx, ans, "the answer was cut short"), failed(port.ProblemModel))
		}

		return cut + 1, r.goOnAfterCut(ctx, ans)
	case port.StopEndTurn, port.StopToolUse, port.StopPaused:
	}

	if len(ans.calls) > 0 {
		return 0, r.runCalls(ctx, ans.calls, tools)
	}

	if ans.stop != port.StopEndTurn {
		return 0, nil
	}

	idle, err := r.closeIfIdle(ctx)
	if err != nil || !idle {
		return 0, err
	}

	return 0, &taskEnd{port.TaskStatus{State: port.TaskDone}}
}

// runCalls runs calls in order from Working and stores their results as
// one tool message.
func (r *runner) runCalls(ctx context.Context, calls []port.ToolCall, tools toolbox) error {
	if err := r.move(ctx, port.TaskStatus{State: port.TaskWorking}, botStream(r.bot)); err != nil {
		return err
	}

	r.ran = make([]port.ToolResultPart, 0, len(calls))

	for _, call := range calls {
		res, err := r.call(ctx, call, tools)
		if err != nil {
			return err
		}

		r.tainted = r.tainted || res.Untrusted
		r.ran = append(r.ran, res)
	}

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return r.appendResults(ctx, tx, r.ran)
	})
	if err != nil {
		return err
	}

	r.ran = nil

	return nil
}

func imagesOf(res port.ToolResultPart) []port.BlobRef {
	var refs []port.BlobRef

	for _, p := range res.Parts {
		if img, ok := p.(port.ImagePart); ok {
			refs = append(refs, img.PNG)
		}
	}

	return refs
}

// resume loads the task and its bot, and how many model calls the task has
// made, which count toward maxSteps however often it resumes. A task this
// process did not start, or started and lost, is settled first: its calls
// cut short are answered and recorded as failed. A task that has ended makes
// the runner exit.
func (r *runner) resume(ctx context.Context) (port.Bot, int, error) {
	var (
		b     port.Bot
		taken int
	)

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.Task(ctx, r.task)
		if err != nil {
			return err
		}

		if rec.Status.State.Ended() {
			return errTaskEnded
		}

		r.status, r.origin = rec.Status, rec.Origin

		b, err = tx.Bot(ctx, r.bot)
		if err != nil {
			return err
		}

		taken, err = tx.TaskModelCalls(ctx, r.task)
		if err != nil {
			return err
		}

		if rec.Status.State == port.TaskIdle {
			return nil
		}

		if err := r.settleCalls(ctx, tx, unrunAnswer{why: serverStopped}, false); err != nil {
			return err
		}

		if err := r.closeQuestions(ctx, tx); err != nil {
			return err
		}

		return r.closeForms(ctx, tx, port.FormStopped)
	})

	return b, taken, err
}

// runsOnOthersText reports whether b is a member's chat with a Team Bot,
// whose instructions and memory are the Team Bot owner's text, not the
// chat owner's, as a skill another member published is (Invariant 5).
func runsOnOthersText(b port.Bot) bool {
	return b.TeamBot != ""
}

// readsOutside reports whether transcript holds an untrusted result or an
// answer written with a search. The
// model reads the whole transcript, the bot's earlier tasks included, so
// outside content taints every turn after it, in this task and the next.
func readsOutside(transcript []port.Message) bool {
	for _, m := range transcript {
		if m.Searched {
			return true
		}

		for _, p := range m.Parts {
			if res, ok := p.(port.ToolResultPart); ok && res.Untrusted {
				return true
			}
		}
	}

	return false
}

// readTranscript appends the messages held since the last model call and
// returns the transcript the next call carries.
func (r *runner) readTranscript(ctx context.Context) ([]port.Message, error) {
	var transcript []port.Message

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := tx.AppendHeld(ctx, r.bot); err != nil {
			return err
		}

		var err error

		transcript, err = tx.Transcript(ctx, r.bot)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the transcript: %w", err)
	}

	return transcript, nil
}

// reserve runs before each model call of the task, turn or Auto Review.
// It fails the task once the task made maxSteps model calls; then it takes
// the owner's spending slot, and fails the task once the owner's tokens this
// month reached the budget. release gives the slot back. The call holds the
// slot from this check until its usage is stored, so the calls of one
// account's tasks never overlap and each starts with every earlier call
// counted: the month ends under the budget plus the tokens of the one call
// that crossed it. Without a budget it takes no slot.
func (r *runner) reserve(ctx context.Context) (release func(), err error) {
	if r.steps >= maxSteps {
		return nil, failed(port.ProblemStepLimit)
	}

	if r.a.budget == 0 {
		return func() {}, nil
	}

	slot := r.a.spendingSlot(r.env.owner)
	if err := slot.Acquire(ctx, 1); err != nil {
		return nil, context.Cause(ctx)
	}

	if err := r.checkBudget(ctx); err != nil {
		slot.Release(1)

		return nil, err
	}

	return func() { slot.Release(1) }, nil
}

// checkBudget fails the task once its owner's tokens this month reached the
// budget.
func (r *runner) checkBudget(ctx context.Context) error {
	var month port.UsageSummary

	err := r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		month, err = r.a.monthUsage(ctx, tx, r.env.owner, time.Now())

		return err
	})
	if err != nil {
		return err
	}

	if month.Reached {
		return failed(port.ProblemBudget)
	}

	return nil
}

// keepAnswer stores the answer and its usage, and posts its text to the
// chat.
func (r *runner) keepAnswer(ctx context.Context, ans answer) error {
	return r.countModelCall(r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		usage, err := r.recordUsage(ctx, tx, r.env.model, ans.usage)
		if err != nil {
			return err
		}

		facts := []fact{usage}

		if len(ans.parts) > 0 {
			if err := tx.AppendMessages(ctx, r.bot, port.Message{Role: port.MessageAssistant, Parts: ans.parts, Searched: ans.searched}); err != nil {
				return err
			}
		}

		if text := ans.text(); text != "" {
			unread, err := r.raiseMessage(ctx, tx, text)
			if err != nil {
				return err
			}

			facts = append(append(facts, posted(r.bot, r.task, port.MessageAssistant, text)), unread...)
		}

		return appendEvents(ctx, tx, botStream(r.bot), facts...)
	}))
}

// keepUsage stores the usage of a call to model whose answer the task keeps
// nowhere else, as an Auto Review's.
func (r *runner) keepUsage(ctx context.Context, model port.ModelRef, tokens port.TokenUsage) error {
	return r.countModelCall(r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		usage, err := r.recordUsage(ctx, tx, model, tokens)
		if err != nil {
			return err
		}

		return appendEvents(ctx, tx, botStream(r.bot), usage)
	}))
}

// recordUsage stores tokens as the usage of a call to model of the task and
// returns the fact to log.
func (r *runner) recordUsage(ctx context.Context, tx port.RepoTx, model port.ModelRef, tokens port.TokenUsage) (fact, error) {
	usage := port.UsageRecord{Bot: r.bot, Account: r.env.owner, Task: r.task, Model: model, Tokens: tokens}

	return fact{botStream(r.bot), usage}, tx.RecordUsage(ctx, time.Now(), usage)
}

// countModelCall counts a model call toward maxSteps once stored is nil, its
// usage stored, as TaskModelCalls counts it on a resume.
func (r *runner) countModelCall(stored error) error {
	if stored == nil {
		r.steps++
	}

	return stored
}

// move makes s the task's status, as CheckTaskTransition allows, and logs
// the change. A status the task has already changes nothing.
func (r *runner) move(ctx context.Context, s port.TaskStatus, actor string) error {
	if s == r.status {
		return nil
	}

	if err := port.CheckTaskTransition(r.status.State, s); err != nil {
		return err
	}

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return r.store(ctx, tx, statusChange{from: r.status.State, to: s, actor: actor})
	})
	if err != nil {
		return err
	}

	r.status = s

	return nil
}

// statusChange is one move of a task's status, and whose doing it is.
type statusChange struct {
	from  port.TaskState
	to    port.TaskStatus
	actor string
}

// store stores the change of the task's status and logs it.
func (r *runner) store(ctx context.Context, tx port.RepoTx, c statusChange) error {
	if err := tx.SetTaskStatus(ctx, r.task, c.to); err != nil {
		return err
	}

	changed := port.TaskStateChanged{Task: r.task, From: c.from, To: c.to.State, Problem: c.to.Problem, Stopped: c.to.Stopped}
	facts := []fact{{botStream(r.bot), changed}}

	if c.to.State == port.TaskFailed {
		raised, err := r.raiseTaskFailed(ctx, tx, c.to.Problem)
		if err != nil {
			return err
		}

		facts = append(facts, raised)
	}

	return appendEvents(ctx, tx, c.actor, facts...)
}

// toThinking moves the task to Thinking, through Working from Waiting,
// which a task resumed after a restart can be in.
func (r *runner) toThinking(ctx context.Context) error {
	if r.status.State == port.TaskWaiting {
		if err := r.move(ctx, port.TaskStatus{State: port.TaskWorking}, botStream(r.bot)); err != nil {
			return err
		}
	}

	return r.move(ctx, port.TaskStatus{State: port.TaskThinking}, botStream(r.bot))
}

// finish ends the task with status, logged as actor's doing. It runs on
// whatever ended the task, stop included, so it uses a context of its own:
// the task's calls cut short are answered and recorded, a card it waits on
// is denied, and the messages held join the transcript for the bot's next
// task.
func (r *runner) finish(status port.TaskStatus, actor string) {
	ctx := context.WithoutCancel(r.ctx)
	r.close()

	why := "the task failed before the call finished"
	if status.Stopped {
		why = "the task was stopped before the call finished"
	}

	unrun := unrunAnswer{why: why, screen: r.screenForUnanswered(ctx)}

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.Task(ctx, r.task)
		if err != nil || rec.Status.State.Ended() {
			return err
		}

		if err := port.CheckTaskTransition(rec.Status.State, status); err != nil {
			return err
		}

		if err := r.settleCalls(ctx, tx, unrun, status.Stopped); err != nil {
			return err
		}

		if err := r.endVaultUse(ctx, tx); err != nil {
			return err
		}

		if _, err := tx.AppendHeld(ctx, r.bot); err != nil {
			return err
		}

		if err := r.endRun(ctx, tx, status); err != nil {
			return err
		}

		return r.store(ctx, tx, statusChange{from: rec.Status.State, to: status, actor: actor})
	})
	if err != nil {
		slog.ErrorContext(ctx, "the end of a task could not be stored", "bot", r.bot, "task", r.task, "status", status, "err", err)
	}
}

// answer is one finished answer of a model.
type answer struct {
	parts []port.Part
	calls []port.ToolCall
	usage port.TokenUsage
	stop  port.StopReason
	// searched is set for an answer whose request let the model search.
	searched bool
}

// text is what the answer says, for the chat.
func (ans answer) text() string {
	var b strings.Builder
	for _, p := range ans.parts {
		if t, ok := p.(port.TextPart); ok {
			b.WriteString(t.Text)
		}
	}

	return b.String()
}
