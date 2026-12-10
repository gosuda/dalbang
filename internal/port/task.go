package port

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// TaskID identifies a task; like every ID here it is opaque.
type TaskID string

// TaskState is where a task is. A task is the agent's work in a bot's
// conversation, from the message that starts it to its end. A message
// posted while the bot has a task that has not ended joins that task, and
// the agent reads it at its next model call; a message posted when the
// bot's last task has ended starts a new one. A task moves only as
// CheckTaskTransition allows, and stopping it ends it as Done from any state
// it has not ended in.
type TaskState string

const (
	// TaskIdle: posted, and not yet picked up by the agent loop.
	TaskIdle TaskState = "idle"
	// TaskThinking: waiting for the model's answer.
	TaskThinking TaskState = "thinking"
	// TaskWorking: running the tool calls of the model's answer.
	TaskWorking TaskState = "working"
	// TaskWaiting: waiting for a person: a decision on an approval card, or
	// the screen back from the person who holds it.
	TaskWaiting TaskState = "waiting"
	// TaskBlocked: waiting for the problem TaskStatus.Problem names to clear,
	// such as an unreachable provider; the task goes on when it does.
	TaskBlocked TaskState = "blocked"
	// TaskDone: ended with an answer, or stopped (TaskStatus.Stopped).
	TaskDone TaskState = "done"
	// TaskFailed: ended by the problem TaskStatus.Problem names.
	TaskFailed TaskState = "failed"
)

// TaskProblem names what blocks or failed a task.
type TaskProblem string

const (
	// ProblemModel: the model's provider cannot be reached or is overloaded
	// (Blocked), or the model refused or kept cutting its answers short
	// (Failed).
	ProblemModel TaskProblem = "model"
	// ProblemComputer: the account's computer is not Ready (Blocked), or the
	// task could not go on without it (Failed).
	ProblemComputer TaskProblem = "computer"
	// ProblemStepLimit: the task used up the model calls one task may make
	// (Failed).
	ProblemStepLimit TaskProblem = "step_limit"
	// ProblemBudget: the tokens of the bot's owner this month reached the
	// deployment's TokenBudget (Failed). Waiting would hold the task until
	// the month ends, so it fails and its owner sees why; a new task runs
	// once the next month starts or the budget grows.
	ProblemBudget TaskProblem = "budget"
	// ProblemInternal: anything else (Failed); the server log says what.
	ProblemInternal TaskProblem = "internal"
)

// TaskStatus is what clients see of a task.
type TaskStatus struct {
	State TaskState
	// Problem is set exactly when State is Blocked or Failed. A Blocked task
	// waits only for a model or a computer.
	Problem TaskProblem
	// Stopped marks a Done task that its owner stopped rather than one that
	// answered.
	Stopped bool
}

// CheckTaskTransition reports whether a task in state from may take on
// status to. A move its state does not allow fails with a
// *TaskTransitionError; a status whose Problem or Stopped does not match its
// state fails with an internal error.
func CheckTaskTransition(from TaskState, to TaskStatus) error {
	if !slices.Contains(from.next(), to.State) {
		return &TaskTransitionError{From: from, To: to.State}
	}

	return to.check()
}

// Ended reports whether s is Done or Failed, the states no task leaves. A
// bot has at most one task that has not ended, which storage enforces.
func (s TaskState) Ended() bool {
	return s == TaskDone || s == TaskFailed
}

// next lists the states s may move to. Every state a task has not ended in
// may end as Done, when the task is stopped, and as Failed.
func (s TaskState) next() []TaskState {
	switch s {
	case TaskIdle:
		return []TaskState{TaskThinking, TaskDone, TaskFailed}
	case TaskThinking:
		return []TaskState{TaskWorking, TaskBlocked, TaskDone, TaskFailed}
	case TaskWorking:
		return []TaskState{TaskThinking, TaskWaiting, TaskBlocked, TaskDone, TaskFailed}
	case TaskWaiting:
		return []TaskState{TaskWorking, TaskDone, TaskFailed}
	case TaskBlocked:
		return []TaskState{TaskThinking, TaskWorking, TaskDone, TaskFailed}
	default:
		return nil
	}
}

func (s TaskStatus) check() error {
	switch {
	case s.Stopped && s.State != TaskDone:
		return fmt.Errorf("a %s task is marked stopped", s.State)
	case !s.State.takes(s.Problem):
		return fmt.Errorf("a %s task cannot carry the problem %q", s.State, s.Problem)
	default:
		return nil
	}
}

// takes reports whether a task in state s may carry problem p. A Blocked
// task waits only for a model or a computer, a Failed one needs a known
// problem, and no other state carries one.
func (s TaskState) takes(p TaskProblem) bool {
	switch s {
	case TaskBlocked:
		return p == ProblemModel || p == ProblemComputer
	case TaskFailed:
		return p.known()
	default:
		return p == ""
	}
}

func (p TaskProblem) known() bool {
	switch p {
	case ProblemModel, ProblemComputer, ProblemStepLimit, ProblemBudget, ProblemInternal:
		return true
	default:
		return false
	}
}

// TaskTransitionError refuses a move the task's state does not allow, such
// as a Done task that would start working again. Its code is conflict, and
// its text, which a client may see, names both states.
type TaskTransitionError struct {
	From, To TaskState
}

func (e *TaskTransitionError) Error() string {
	return fmt.Sprintf("the task is %s and cannot become %s", e.From, e.To)
}

func (*TaskTransitionError) errorCode() Code { return CodeConflict }

// Unwrap makes errors.Is(err, ErrConflict) hold for a refused move.
func (*TaskTransitionError) Unwrap() error { return ErrConflict }

// TaskOrigin is what started a task: a person in the bot's chat, or work
// that runs while nobody watches. It decides how long the task's cards and
// Secure Forms wait for a person; every wait ends.
type TaskOrigin string

const (
	// OriginChat: a person's message in the bot's chat. That person is
	// there to answer, so a card waits MaxChatCardAge, or until it is decided
	// or the task stops.
	OriginChat TaskOrigin = "chat"
	// OriginBackground: work that starts without a person, such as a
	// routine or an incoming message. Nobody may see its card in time, so
	// the card lapses after BackgroundCardLifetime and denies its call.
	OriginBackground TaskOrigin = "background"
)

// Validate accepts the two origins.
func (o TaskOrigin) Validate() error {
	if o != OriginChat && o != OriginBackground {
		return fmt.Errorf("unknown task origin %q", o)
	}

	return nil
}

// CardExpiry returns when a card or a Secure Form a task of origin o raises
// at raised lapses: BackgroundCardLifetime later for background work, and
// MaxChatCardAge later for a chat request.
func (o TaskOrigin) CardExpiry(raised time.Time) time.Time {
	if o == OriginChat {
		return raised.Add(MaxChatCardAge)
	}

	return raised.Add(BackgroundCardLifetime)
}

// ChatMessage is what a person posts to a bot.
type ChatMessage struct {
	Text string
}

// A pasted page or log fits in one message; the cap bounds one message's
// share of the model's context.
const maxChatRunes = 32768

// Validate accepts UTF-8 text with no control characters but newline and
// tab.
func (m ChatMessage) Validate() error {
	return errors.Join(required("text", m.Text), checkText("text", m.Text, maxChatRunes))
}
