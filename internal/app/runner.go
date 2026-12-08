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
	// maxSteps bounds the model calls of one task, so a model that never
	// finishes cannot spend without end.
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
// tool calls (a ReAct loop). Messages posted while it runs wait in its inbox
// for the next model call.
type runner struct {
	a      *agent
	bot    port.BotID
	task   port.TaskID
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}
	// decided is signalled when a card of the task is decided.
	decided chan struct{}

	// Only the runner's goroutine uses these.
	status port.TaskStatus
	// tainted is whether the next card follows a turn that read outside
	// content (Invariant 5).
	tainted bool
	env     *taskEnv

	mu sync.Mutex
	// +checklocks:mu
	inbox []port.Message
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
	r := &runner{a: a, bot: bot, task: task, ctx: ctx, cancel: cancel, done: make(chan struct{}), decided: make(chan struct{}, 1)}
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

// join puts po in the inbox and logs it, unless the runner no longer takes
// messages.
func (r *runner) join(ctx context.Context, po post) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return false, nil
	}

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return appendEvents(ctx, tx, po.actor, posted(r.bot, r.task, port.MessageUser, po.text))
	})
	if err != nil {
		return false, err
	}

	r.inbox = append(r.inbox, userMessage(po.text))

	return true, nil
}

// closeIfIdle stops taking messages when none waits, so the task can end
// without one; it reports whether it did.
func (r *runner) closeIfIdle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.inbox) > 0 {
		return false
	}

	r.closed = true

	return true
}

// close stops taking messages and returns those that wait.
func (r *runner) close() []port.Message {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.closed = true
	inbox := r.inbox
	r.inbox = nil

	return inbox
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
		r.keepInbox()
	case errors.As(err, &end):
		r.finish(end.status, botStream(r.bot))
	default:
		slog.ErrorContext(r.ctx, "a task failed", "bot", r.bot, "task", r.task, "err", err)
		r.finish(port.TaskStatus{State: port.TaskFailed, Problem: port.ProblemInternal}, botStream(r.bot))
	}
}

// keepInbox appends the messages still waiting to the transcript when the
// runner exits without ending its task, so they reach the model when the
// task goes on or the bot's next task starts. The calls cut short are
// answered first, since a call's result must follow it.
func (r *runner) keepInbox() {
	ctx := context.WithoutCancel(r.ctx)

	inbox := r.close()
	if len(inbox) == 0 {
		return
	}

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		transcript, err := tx.Transcript(ctx, r.bot)
		if err != nil {
			return err
		}

		if calls := unanswered(transcript); len(calls) > 0 {
			inbox = append([]port.Message{unrunResults(calls, serverStopped)}, inbox...)
		}

		return tx.AppendMessages(ctx, r.bot, inbox...)
	})
	if err != nil {
		slog.ErrorContext(ctx, "the messages waiting for a task could not be stored", "bot", r.bot, "task", r.task, "err", err)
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
	r.a.mu.Unlock()

	r.cancel(nil)
	close(r.done)
}

// drive runs the task until it ends: it returns a *taskEnd, or the error
// that cut it short.
func (r *runner) drive(ctx context.Context) error {
	b, taken, err := r.resume(ctx)
	if err != nil {
		return err
	}

	caps, err := r.capabilities(ctx, b.Model)
	if err != nil {
		return err
	}

	r.env = &taskEnv{r: r, owner: b.Owner, caps: caps}
	tools := r.a.toolsFor(caps)
	r.env.screenAnswers = tools.builtinComputer && caps.Computer == port.ComputerActions

	for steps, cut := taken, 0; ; steps++ {
		if steps == maxSteps {
			return failed(port.ProblemStepLimit)
		}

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
	if err := r.checkBudget(ctx, b.Owner); err != nil {
		return answer{}, err
	}

	transcript, err := r.readTranscript(ctx)
	if err != nil {
		return answer{}, err
	}

	r.tainted = r.tainted || readsOutside(transcript)

	ans, err := r.ask(ctx, port.ModelRequest{
		Model:           b.Model,
		Instructions:    b.Instructions,
		Transcript:      transcript,
		Tools:           tools.specs(),
		Computer:        tools.builtinComputer,
		MaxOutputTokens: maxOutputTokens,
		Search:          r.env.caps.Search,
	})
	if err != nil {
		return answer{}, err
	}

	return ans, r.keepAnswer(ctx, b, ans)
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

	if ans.stop == port.StopEndTurn && r.closeIfIdle() {
		return 0, &taskEnd{port.TaskStatus{State: port.TaskDone}}
	}

	return 0, nil
}

// runCalls runs calls in order from Working and stores their results as
// one tool message.
func (r *runner) runCalls(ctx context.Context, calls []port.ToolCall, tools toolbox) error {
	if err := r.move(ctx, port.TaskStatus{State: port.TaskWorking}, botStream(r.bot)); err != nil {
		return err
	}

	results := make([]port.ToolResultPart, 0, len(calls))

	for _, call := range calls {
		res, err := r.call(ctx, call, tools)
		if err != nil {
			return err
		}

		r.tainted = r.tainted || res.Untrusted
		results = append(results, res)
	}

	return r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return r.appendResults(ctx, tx, results)
	})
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

// answerUnrun answers each call of ans with a failed result that says why it
// did not run, since a call cut short can still parse, with the screen when
// the model's built-in computer tool needs one.
func (r *runner) answerUnrun(ctx context.Context, ans answer, why string) error {
	if len(ans.calls) == 0 {
		return nil
	}

	results := make([]port.ToolResultPart, len(ans.calls))
	for i, call := range ans.calls {
		results[i] = r.withScreen(ctx, call, unrunResult(call, why))
	}

	return r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return r.appendResults(ctx, tx, results)
	})
}

// goOnAfterCut answers the calls of the cut answer ans, or asks the model to
// go on when it made none, so the transcript does not end with the answer:
// port.Model sends one that does as a prefill, which providers refuse.
func (r *runner) goOnAfterCut(ctx context.Context, ans answer) error {
	if len(ans.calls) > 0 {
		return r.answerUnrun(ctx, ans, "the answer was cut short, so the call did not run")
	}

	return r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return tx.AppendMessages(ctx, r.bot, userMessage("Your answer was cut short at the output limit. Go on in shorter steps."))
	})
}

func unrunResults(calls []port.ToolCall, why string) port.Message {
	parts := make([]port.Part, len(calls))
	for i, c := range calls {
		parts[i] = unrunResult(c, why)
	}

	return port.Message{Role: port.MessageTool, Parts: parts}
}

func unrunResult(c port.ToolCall, why string) port.ToolResultPart {
	return port.ToolResultPart{CallID: c.ID, Parts: []port.Part{port.TextPart{Text: why}}, Failed: true}
}

// serverStopped says why a call cut short by a restart did not finish.
const serverStopped = "the server stopped before the call finished"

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

		r.status = rec.Status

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

		return r.settleCalls(ctx, tx, unrunAnswer{why: serverStopped}, false)
	})

	return b, taken, err
}

// readsOutside reports whether transcript holds an untrusted result. The
// model reads the whole transcript, the bot's earlier tasks included, so
// outside content taints every turn after it, in this task and the next.
func readsOutside(transcript []port.Message) bool {
	for _, m := range transcript {
		for _, p := range m.Parts {
			if res, ok := p.(port.ToolResultPart); ok && res.Untrusted {
				return true
			}
		}
	}

	return false
}

// readTranscript appends the messages posted since the last model call and
// returns the transcript the next call carries. The inbox empties only once
// they are stored, so a shutdown during the read loses none.
func (r *runner) readTranscript(ctx context.Context) ([]port.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	inbox := r.inbox

	var transcript []port.Message

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.AppendMessages(ctx, r.bot, inbox...); err != nil {
			return err
		}

		var err error

		transcript, err = tx.Transcript(ctx, r.bot)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the transcript: %w", err)
	}

	r.inbox = nil

	return transcript, nil
}

// checkBudget fails the task once its owner's tokens this month reached the
// budget.
func (r *runner) checkBudget(ctx context.Context, owner port.AccountID) error {
	if r.a.budget == 0 {
		return nil
	}

	from, to := port.UsageMonth(time.Now())

	var used port.TokenUsage

	err := r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		used, err = tx.AccountTokens(ctx, owner, from, to)

		return err
	})
	if err != nil {
		return fmt.Errorf("read the month's tokens: %w", err)
	}

	if r.a.budget.Reached(used) {
		return failed(port.ProblemBudget)
	}

	return nil
}

// keepAnswer stores the answer and its usage, and posts its text to the
// chat.
func (r *runner) keepAnswer(ctx context.Context, b port.Bot, ans answer) error {
	usage := port.UsageRecord{Bot: r.bot, Account: b.Owner, Task: r.task, Model: b.Model, Tokens: ans.usage}
	actor := botStream(r.bot)

	return r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.RecordUsage(ctx, time.Now(), usage); err != nil {
			return err
		}

		facts := []fact{{botStream(r.bot), usage}}

		if len(ans.parts) > 0 {
			if err := tx.AppendMessages(ctx, r.bot, port.Message{Role: port.MessageAssistant, Parts: ans.parts}); err != nil {
				return err
			}
		}

		if text := ans.text(); text != "" {
			facts = append(facts, posted(r.bot, r.task, port.MessageAssistant, text))
		}

		return appendEvents(ctx, tx, actor, facts...)
	})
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

	return appendEvents(ctx, tx, c.actor, fact{botStream(r.bot), changed})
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
// is denied, and the messages still waiting join the transcript for the
// bot's next task.
func (r *runner) finish(status port.TaskStatus, actor string) {
	ctx := context.WithoutCancel(r.ctx)
	inbox := r.close()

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

		if err := tx.AppendMessages(ctx, r.bot, inbox...); err != nil {
			return err
		}

		return r.store(ctx, tx, statusChange{from: rec.Status.State, to: status, actor: actor})
	})
	if err != nil {
		slog.ErrorContext(ctx, "the end of a task could not be stored", "bot", r.bot, "task", r.task, "status", status, "err", err)
	}
}

// unrunAnswer answers calls that will not run: why they did not, and the
// screen for those that need it.
type unrunAnswer struct {
	why    string
	screen []port.Part
}

// settleCalls answers the calls of the transcript's last message that have
// no results with unrun, and records every call of the
// task still waiting or running as ended: denied by stop when stopped,
// failed otherwise. The card of a call that waited is denied either way,
// since the call can no longer run.
func (r *runner) settleCalls(ctx context.Context, tx port.RepoTx, unrun unrunAnswer, stopped bool) error {
	transcript, err := tx.Transcript(ctx, r.bot)
	if err != nil {
		return err
	}

	if calls := unanswered(transcript); len(calls) > 0 {
		results := make([]port.ToolResultPart, len(calls))
		for i, call := range calls {
			results[i] = unrunResult(call, unrun.why)
			if r.needsScreen(call) {
				results[i].Parts = append(results[i].Parts, unrun.screen...)
			}
		}

		if err := r.appendResults(ctx, tx, results); err != nil {
			return err
		}
	}

	records, err := tx.ToolCalls(ctx, r.task)
	if err != nil {
		return err
	}

	var facts []fact

	for _, rec := range records {
		more, err := r.settleCall(ctx, tx, rec, stopped)
		if err != nil {
			return err
		}

		facts = append(facts, more...)
	}

	return appendEvents(ctx, tx, botStream(r.bot), facts...)
}

func (r *runner) settleCall(ctx context.Context, tx port.RepoTx, rec port.ToolCallRecord, stopped bool) ([]fact, error) {
	var facts []fact

	switch {
	case rec.Status == port.CallAwaitingApproval && stopped:
		decided, err := r.denyCard(ctx, tx, rec.Approval, port.DecidedByStop)
		if err != nil {
			return nil, err
		}

		facts = append(facts, decided...)
		rec.Status = port.CallDenied
	case rec.Status == port.CallAwaitingApproval:
		decided, err := r.denyCard(ctx, tx, rec.Approval, port.DecidedOnAbandon)
		if err != nil {
			return nil, err
		}

		facts = append(facts, decided...)
		rec.Status = port.CallFailed
	case rec.Status == port.CallRunning:
		rec.Status = port.CallFailed
	default:
		return nil, nil
	}

	if err := tx.UpdateToolCall(ctx, rec); err != nil {
		return nil, err
	}

	finished := port.ToolFinished{Task: rec.Task, Call: rec.ID, Status: rec.Status}

	return append(facts, fact{botStream(r.bot), finished}), nil
}

// unanswered returns the calls of the transcript's last message when it is
// an assistant message whose results are not stored.
func unanswered(transcript []port.Message) []port.ToolCall {
	if len(transcript) == 0 || transcript[len(transcript)-1].Role != port.MessageAssistant {
		return nil
	}

	var calls []port.ToolCall
	for _, p := range transcript[len(transcript)-1].Parts {
		if c, ok := p.(port.ToolCallPart); ok {
			calls = append(calls, c.Call)
		}
	}

	return calls
}

// answer is one finished answer of a model.
type answer struct {
	parts []port.Part
	calls []port.ToolCall
	usage port.TokenUsage
	stop  port.StopReason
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
