package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

// routineInputTool names the call that hands a run what its trigger read.
// The server writes the call and its result into the transcript; the model
// is never offered it as a tool.
const routineInputTool port.ToolName = "routine_input"

var (
	// errBudgetReached refuses a Test once the owner's tokens this month
	// reached the budget.
	errBudgetReached = fmt.Errorf("this month's token budget is used up: %w", port.ErrConflict)
	// errBotBusy refuses a Test while the bot has a task that has not ended.
	errBotBusy = fmt.Errorf("the bot has a task that has not ended: %w", port.ErrConflict)
)

func routineStream(id port.RoutineID) string { return "routine/" + string(id) }

func (a *agent) TestRoutine(ctx context.Context, p port.Principal, id port.RoutineID) (port.RoutineRun, error) {
	var (
		run port.RoutineRun
		bot port.BotID
	)

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		r, b, err := ownedRoutine(ctx, tx, p, id)
		if err != nil {
			return err
		}

		bot = b.ID
		run, err = a.fire(ctx, tx, firing{routine: r, bot: b, at: time.Now(), actor: sessionStream(p.SessionID)})

		return err
	})
	if err != nil {
		return port.RoutineRun{}, fmt.Errorf("test routine: %w", err)
	}

	if err := a.startRun(ctx, bot, run); err != nil {
		return port.RoutineRun{}, fmt.Errorf("test routine: %w", err)
	}

	return run, nil
}

func (a *agent) RoutineHistory(ctx context.Context, p port.Principal, id port.RoutineID, limit int) ([]port.RoutineRun, error) {
	var runs []port.RoutineRun

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, _, err := ownedRoutine(ctx, tx, p, id); err != nil {
			return err
		}

		var err error

		runs, err = tx.RoutineRuns(ctx, id, limit)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("routine history: %w", err)
	}

	return runs, nil
}

// FireWebhook finds the trigger by the hash of key, so the lookup's time
// says nothing of the key, and then requires that trigger to be id and its
// stored hash to equal the key's, compared in constant time.
func (a *agent) FireWebhook(ctx context.Context, id port.TriggerID, key string, body []byte) (port.RoutineRun, error) {
	hash := hashToken(key)

	var (
		run port.RoutineRun
		bot port.BotID
	)

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		r, found, err := tx.RoutineByWebhookKey(ctx, hash)
		if err != nil {
			return unauthenticatedIfMissing(err)
		}

		if !webhookKeyed(r, id, hash) || found != id {
			return port.ErrUnauthenticated
		}

		b, err := tx.Bot(ctx, r.Bot)
		if err != nil {
			return err
		}

		bot = b.ID
		run, err = a.fire(ctx, tx, firing{routine: r, bot: b, at: time.Now(), trigger: id, input: webhookInput(body), actor: routineStream(r.ID)})

		return err
	})
	if err != nil {
		return port.RoutineRun{}, fmt.Errorf("fire webhook: %w", err)
	}

	if err := a.startRun(ctx, bot, run); err != nil {
		return port.RoutineRun{}, fmt.Errorf("fire webhook: %w", err)
	}

	return run, nil
}

// webhookKeyed reports whether trigger id of r is a webhook whose key hash
// is hash.
func webhookKeyed(r port.Routine, id port.TriggerID, hash port.TokenHash) bool {
	for _, t := range r.Triggers {
		if w, ok := t.Spec.(port.WebhookTrigger); ok && t.ID == id {
			return sameHash(w.KeyHash, hash)
		}
	}

	return false
}

func webhookInput(body []byte) string {
	switch {
	case len(body) == 0:
		return "The webhook request had no body."
	case utf8.Valid(body):
		return "The webhook request's body:\n\n" + string(body)
	default:
		return fmt.Sprintf("The webhook request's body is %d bytes that are not UTF-8 text, here in base64:\n\n%s",
			len(body), base64.StdEncoding.EncodeToString(body))
	}
}

// firing is one firing of routine, of bot, at at: of trigger, or a Test
// when trigger is empty.
type firing struct {
	routine port.Routine
	bot     port.Bot
	at      time.Time
	trigger port.TriggerID
	// input is the outside content the trigger read, which the run gets as
	// untrusted; empty for none.
	input string
	// failure fails the run before a task: the trigger's source could not
	// be read.
	failure *port.RunFailure
	// actor is whose doing the run is, for the events.
	actor string
}

func (f firing) test() bool { return f.trigger == "" }

// fire stores the run of f, in tx, with its events, and creates its task,
// which the caller starts once tx commits. A trigger that the limits, a
// pause or a busy bot keep from starting a task stores a skipped run, unless
// recentSkip finds one it stored for the same reason, and a limit pauses or
// resumes the routine as the limits stand. A Test runs
// paused or not and changes no pause; the limits refuse it with their error,
// storing nothing. Nothing fires for an archived bot, which fails with
// errArchived.
func (a *agent) fire(ctx context.Context, tx port.RepoTx, f firing) (port.RoutineRun, error) {
	run := port.RoutineRun{ID: port.RoutineRunID(rand.Text()), Routine: f.routine.ID, Trigger: f.trigger, Test: f.test(), StartedAt: f.at}

	switch {
	case f.bot.Status == port.BotArchived:
		return port.RoutineRun{}, errArchived
	case f.failure != nil:
		run.Outcome, run.Failure, run.EndedAt = port.RunFailed, f.failure, f.at

		return run, a.storeEnded(ctx, tx, f, run)
	}

	skip, err := a.startOrSkip(ctx, tx, f, &run)

	switch {
	case err != nil:
		return port.RoutineRun{}, err
	case skip != "":
		run.Outcome, run.Skip, run.EndedAt = port.RunSkipped, skip, f.at

		if prior, ok, err := recentSkip(ctx, tx, f, skip); err != nil || ok {
			return prior, err
		}

		return run, a.storeEnded(ctx, tx, f, run)
	}

	run.Outcome = port.RunRunning
	if err := tx.CreateRoutineRun(ctx, run); err != nil {
		return port.RoutineRun{}, err
	}

	started := port.RoutineRunStarted{Routine: run.Routine, Run: run.ID, Trigger: run.Trigger, Test: run.Test, Task: run.Task}

	return run, appendEvents(ctx, tx, f.actor, posted(f.bot.ID, run.Task, port.MessageUser, f.routine.Instructions), fact{botStream(f.bot.ID), started})
}

// recentSkip returns the last run of f's trigger when it was skipped for
// skip less than MinRunGap before f, so a trigger fired again and again, as
// by a leaked webhook key or a sender that retries in a loop, stores and
// logs at most one skipped run per reason in each gap: the limits bound what
// it starts, and this bounds what it stores.
func recentSkip(ctx context.Context, tx port.RepoTx, f firing, skip port.RunSkip) (port.RoutineRun, bool, error) {
	runs, err := tx.RoutineRuns(ctx, f.routine.ID, port.MaxTriggersPerRoutine)
	if err != nil {
		return port.RoutineRun{}, false, err
	}

	i := slices.IndexFunc(runs, func(r port.RoutineRun) bool { return r.Trigger == f.trigger })
	if i < 0 {
		return port.RoutineRun{}, false, nil
	}

	last, since := runs[i], f.at.Sub(runs[i].StartedAt)

	return last, last.Outcome == port.RunSkipped && last.Skip == skip && since >= 0 && since < port.MinRunGap, nil
}

// startOrSkip admits the run of f, gives its routine the pause the limits
// call for, and creates the run's task into run, or returns why the run is
// skipped.
func (a *agent) startOrSkip(ctx context.Context, tx port.RepoTx, f firing, run *port.RoutineRun) (port.RunSkip, error) {
	skip, paused, err := a.admit(ctx, tx, f)
	if err != nil {
		return "", err
	}

	if !f.test() {
		if err := a.repause(ctx, tx, f, paused); err != nil {
			return "", err
		}
	}

	if skip != "" {
		return skip, nil
	}

	run.Task, err = a.createRunTask(ctx, tx, f, *run)
	if errors.Is(err, errBotBusy) && !f.test() {
		return port.SkippedForBusyBot, nil
	}

	return "", err
}

// repause gives f's routine the pause paused, and logs the change, when it
// has another.
func (a *agent) repause(ctx context.Context, tx port.RepoTx, f firing, paused port.PauseCause) error {
	r := f.routine
	if paused == r.Paused {
		return nil
	}

	r.Paused, r.UpdatedAt = paused, f.at
	if err := tx.UpdateRoutine(ctx, r); err != nil {
		return err
	}

	raised, err := a.raisePaused(ctx, tx, r)
	if err != nil {
		return err
	}

	return appendEvents(ctx, tx, f.actor, append([]fact{pauseChanged(r)}, raised...)...)
}

// admit weighs the run of f against an owner's pause, the owner's budget
// and AdmitRun, and returns why it is skipped, empty when it may start, and
// the pause its routine is to have. An owner's pause skips every run but a
// Test. A reached budget pauses the routine for the budget; the hour's run
// limit pauses it for that limit; a run that passes both resumes it. A Test
// fails with the refusal instead.
func (a *agent) admit(ctx context.Context, tx port.RepoTx, f firing) (port.RunSkip, port.PauseCause, error) {
	if f.routine.Paused == port.PausedByOwner && !f.test() {
		return port.SkippedWhilePaused, f.routine.Paused, nil
	}

	month, err := a.monthUsage(ctx, tx, f.bot.Owner, f.at)

	switch {
	case err != nil:
		return "", "", err
	case month.Reached && f.test():
		return "", "", errBudgetReached
	case month.Reached:
		return port.SkippedForBudget, port.PausedByBudget, nil
	}

	ledger, err := tx.RunLedger(ctx, f.routine.ID, f.at)
	if err != nil {
		return "", "", err
	}

	return admitLedger(f, port.AdmitRun(ledger, f.at))
}

// admitLedger turns refused, what AdmitRun said of the run of f, into
// admit's answer.
func admitLedger(f firing, refused error) (port.RunSkip, port.PauseCause, error) {
	limit, ok := errors.AsType[*port.RoutineLimitError](refused)

	switch {
	case refused == nil:
		return "", "", nil
	case !ok || f.test():
		return "", "", refused
	case limit.Limit == port.LimitRunsPerHour:
		return limit.Skip(), port.PausedByRunLimit, nil
	case f.routine.Paused == port.PausedByBudget:
		return limit.Skip(), "", nil
	default:
		return limit.Skip(), f.routine.Paused, nil
	}
}

// createRunTask creates the background task of run, which starts with the
// routine's instructions and, when the trigger read any, the server's call
// of routine_input with that content as its untrusted result. A bot with a
// task that has not ended fails with errBotBusy.
func (a *agent) createRunTask(ctx context.Context, tx port.RepoTx, f firing, run port.RoutineRun) (port.TaskID, error) {
	task := port.TaskID(rand.Text())
	rec := port.TaskRecord{ID: task, Bot: f.bot.ID, Status: port.TaskStatus{State: port.TaskIdle}, Origin: port.OriginBackground, CreatedAt: f.at}

	err := tx.CreateTask(ctx, rec)
	if errors.Is(err, port.ErrConflict) {
		return "", errBotBusy
	}

	if err != nil {
		return "", err
	}

	msgs := []port.Message{userMessage(f.routine.Instructions)}

	if f.input != "" {
		input, err := a.inputMessages(ctx, tx, f, run)
		if err != nil {
			return "", err
		}

		msgs = append(msgs, input...)
	}

	for _, m := range msgs {
		if err := tx.HoldMessage(ctx, f.bot.ID, m); err != nil {
			return "", err
		}
	}

	return task, nil
}

// inputMessages are the server's call of routine_input for run and its
// result, f's input as outside content, every vault value of the owner
// masked and cut as a page's text is. Reading it taints the run's turns
// (Invariant 5).
func (a *agent) inputMessages(ctx context.Context, tx port.RepoTx, f firing, run port.RoutineRun) ([]port.Message, error) {
	s, err := a.keys.ownerScrubber(ctx, tx, f.bot.Owner)
	if err != nil {
		return nil, err
	}

	text, shown := s.scrub([]byte(f.input), maxPageText)
	if shown < len(f.input) {
		text = append(text, "\n[the rest was cut]"...)
	}

	call := port.ToolCall{ID: routineInputCall(run.ID), Name: routineInputTool, Args: json.RawMessage("{}")}
	result := port.ToolResultPart{CallID: call.ID, Parts: []port.Part{port.TextPart{Text: string(text)}}, Untrusted: true}

	return []port.Message{
		{Role: port.MessageAssistant, Parts: []port.Part{port.ToolCallPart{Call: call}}},
		{Role: port.MessageTool, Parts: []port.Part{result}},
	}, nil
}

// routineInputCall is the ID of the server's routine_input call of run,
// which no ToolCallRecord holds since the model never made it.
func routineInputCall(run port.RoutineRunID) port.ToolCallID {
	return port.ToolCallID("routine_input_" + string(run))
}

// storeEnded stores run of f, which ended as it started, and logs its end.
func (a *agent) storeEnded(ctx context.Context, tx port.RepoTx, f firing, run port.RoutineRun) error {
	if err := tx.CreateRoutineRun(ctx, run); err != nil {
		return err
	}

	facts, err := a.routineEnded(ctx, tx, f.bot.ID, run)
	if err != nil {
		return err
	}

	return appendEvents(ctx, tx, f.actor, facts...)
}

func runFinished(bot port.BotID, run port.RoutineRun) fact {
	return fact{botStream(bot), port.RoutineRunFinished{Routine: run.Routine, Run: run.ID, Outcome: run.Outcome, Failure: run.Failure, Skip: run.Skip}}
}

// endRun ends the run that started the runner's task, if one did, as the
// task ended with status, and logs it on the bot's stream.
func (r *runner) endRun(ctx context.Context, tx port.RepoTx, status port.TaskStatus) error {
	run, err := tx.RoutineRunByTask(ctx, r.task)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return nil
	case err != nil:
		return err
	}

	end := port.RunEnd{At: time.Now(), Outcome: port.RunSucceeded}

	switch {
	case status.Stopped:
		end.Outcome = port.RunStopped
	case status.State == port.TaskFailed:
		cause := port.RunFailureCause(status.Problem)
		end.Outcome, end.Failure = port.RunFailed, &port.RunFailure{Cause: cause, Fix: taskFixes[cause]}
	}

	if err := tx.FinishRoutineRun(ctx, run.ID, end); err != nil {
		return err
	}

	run.Outcome, run.Failure, run.EndedAt = end.Outcome, end.Failure, end.At

	facts, err := r.a.routineEnded(ctx, tx, r.bot, run)
	if err != nil {
		return err
	}

	return appendEvents(ctx, tx, botStream(r.bot), facts...)
}

// taskFixes tells a routine's owner what to do about each problem that
// fails a run's task.
var taskFixes = map[port.RunFailureCause]string{
	port.RunFailedModel:     "Check that the bot's model is still offered and its provider answers, then run the routine's Test.",
	port.RunFailedComputer:  "Wake or recover your computer, then run the routine's Test.",
	port.RunFailedStepLimit: "Split the routine's instructions into smaller steps: one task makes at most 50 model calls.",
	port.RunFailedBudget:    "This month's token budget is used up. Ask the operator to raise it, or wait for the month to turn in UTC.",
	port.RunFailedInternal:  "The server failed; its log says why. Run the routine's Test to try again.",
}

// startRun starts the task of run, if it has one, once the transaction
// that created it has committed. A task that does not start now goes on
// at the server's next start, as every open task does.
func (a *agent) startRun(ctx context.Context, bot port.BotID, run port.RoutineRun) error {
	if run.Task == "" {
		return nil
	}

	return a.start(ctx, bot, run.Task)
}
