package port_test

import (
	"errors"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	taskIdle     = port.TaskIdle
	taskThinking = port.TaskThinking
	taskWorking  = port.TaskWorking
	taskWaiting  = port.TaskWaiting
	taskBlocked  = port.TaskBlocked
	taskDone     = port.TaskDone
	taskFailed   = port.TaskFailed
)

// taskStatusIn returns a well-formed status in state s: a problem exactly
// when s is Blocked or Failed.
func taskStatusIn(s port.TaskState) port.TaskStatus {
	st := port.TaskStatus{State: s}
	if s == taskBlocked || s == taskFailed {
		st.Problem = port.ProblemModel
	}

	return st
}

// TestCheckTaskTransition_allowsExactlyTheLoop: the agent loop moves a task
// only through CheckTaskTransition. A move missing here strands a task, and
// an extra one lets it skip a step, such as running tools while it waits
// for an approval or coming back to life after it ended. Stop must reach
// Done from every state a task has not ended in.
func TestCheckTaskTransition_allowsExactlyTheLoop(t *testing.T) {
	type move struct{ from, to port.TaskState }

	allowed := map[move]string{
		{taskIdle, taskThinking}:    "the loop picks the task up",
		{taskThinking, taskWorking}: "the answer holds tool calls",
		{taskThinking, taskBlocked}: "the provider cannot be reached",
		{taskThinking, taskDone}:    "the model answered",
		{taskWorking, taskThinking}: "the tool results are ready",
		{taskWorking, taskWaiting}:  "a gated call waits for its card, or a person holds the screen",
		{taskWorking, taskBlocked}:  "the computer is not ready",
		{taskWaiting, taskWorking}:  "the card is decided, or the screen is back",
		{taskBlocked, taskThinking}: "the provider is back",
		{taskBlocked, taskWorking}:  "the computer is back",
		{taskWaiting, taskDone}:     "stop",
		{taskWorking, taskDone}:     "stop",
		{taskBlocked, taskDone}:     "stop",
		{taskIdle, taskDone}:        "stop",
		{taskIdle, taskFailed}:      "the task cannot start",
		{taskThinking, taskFailed}:  "the model refused",
		{taskWorking, taskFailed}:   "a step failed for good",
		{taskWaiting, taskFailed}:   "a step failed for good",
		{taskBlocked, taskFailed}:   "the problem did not clear",
	}

	states := []port.TaskState{taskIdle, taskThinking, taskWorking, taskWaiting, taskBlocked, taskDone, taskFailed, "paused"}

	for _, from := range states {
		for _, to := range states {
			checkTaskMove(t, from, to, allowed[move{from, to}])
		}
	}
}

// checkTaskMove fails t unless CheckTaskTransition allows from -> to when
// why names the reason for the move, and refuses it as a conflict when why
// is empty.
func checkTaskMove(t *testing.T, from, to port.TaskState, why string) {
	t.Helper()

	err := port.CheckTaskTransition(from, taskStatusIn(to))

	if why != "" {
		if err != nil {
			t.Errorf("%s -> %s (%s): %v, want it allowed", from, to, why, err)
		}

		return
	}

	te, ok := errors.AsType[*port.TaskTransitionError](err)
	if code, _ := port.Classify(err); !ok || te.From != from || te.To != to || code != port.CodeConflict || !errors.Is(err, port.ErrConflict) {
		t.Errorf("%s -> %s = %v, want a *TaskTransitionError from %s to %s that is ErrConflict", from, to, err, from, to)
	}
}

// TestCheckTaskTransition_statusMatchesState: a client shows why a task is
// blocked or failed and whether it was stopped, so a status must carry a
// problem exactly when it needs one, a Blocked task only one that can
// clear, and Stopped only when Done. A malformed status is the app's bug,
// so it classifies as internal.
func TestCheckTaskTransition_statusMatchesState(t *testing.T) {
	cases := []struct {
		name string
		from port.TaskState
		to   port.TaskStatus
		ok   bool
	}{
		{"blocked by the model", taskThinking, port.TaskStatus{State: taskBlocked, Problem: port.ProblemModel}, true},
		{"blocked by the computer", taskWorking, port.TaskStatus{State: taskBlocked, Problem: port.ProblemComputer}, true},
		{"blocked without a problem", taskThinking, port.TaskStatus{State: taskBlocked}, false},
		{"blocked by the step limit", taskThinking, port.TaskStatus{State: taskBlocked, Problem: port.ProblemStepLimit}, false},
		{"failed at the step limit", taskThinking, port.TaskStatus{State: taskFailed, Problem: port.ProblemStepLimit}, true},
		{"failed at the budget", taskThinking, port.TaskStatus{State: taskFailed, Problem: port.ProblemBudget}, true},
		{"blocked by the budget", taskThinking, port.TaskStatus{State: taskBlocked, Problem: port.ProblemBudget}, false},
		{"failed without a problem", taskThinking, port.TaskStatus{State: taskFailed}, false},
		{"failed with an unknown problem", taskThinking, port.TaskStatus{State: taskFailed, Problem: "disk"}, false},
		{"working with a problem", taskThinking, port.TaskStatus{State: taskWorking, Problem: port.ProblemModel}, false},
		{"stopped", taskWorking, port.TaskStatus{State: taskDone, Stopped: true}, true},
		{"answered", taskThinking, port.TaskStatus{State: taskDone}, true},
		{"stopped but working", taskThinking, port.TaskStatus{State: taskWorking, Stopped: true}, false},
		{"stopped and failed", taskWorking, port.TaskStatus{State: taskFailed, Problem: port.ProblemInternal, Stopped: true}, false},
	}

	for _, tc := range cases {
		err := port.CheckTaskTransition(tc.from, tc.to)

		switch code, _ := port.Classify(err); {
		case tc.ok && err != nil:
			t.Errorf("%s: %v, want it allowed", tc.name, err)
		case !tc.ok && code != port.CodeInternal:
			t.Errorf("%s: %v (code %q), want an internal error", tc.name, err, code)
		}
	}
}

// TestTaskState_endedIsExactlyDoneAndFailed: storage allows one task that
// has not ended per bot, so a state wrongly counted as ended lets a bot run
// two tasks, and one wrongly counted as live blocks its next task for good.
// The oracle is the set of states with no move out of them.
func TestTaskState_endedIsExactlyDoneAndFailed(t *testing.T) {
	states := []port.TaskState{taskIdle, taskThinking, taskWorking, taskWaiting, taskBlocked, taskDone, taskFailed}

	for _, s := range states {
		leaves := false
		for _, to := range states {
			if port.CheckTaskTransition(s, taskStatusIn(to)) == nil {
				leaves = true
			}
		}

		if s.Ended() == leaves {
			t.Errorf("%s: Ended = %t, but a move out of it allowed = %t", s, s.Ended(), leaves)
		}
	}
}

// TestTaskOrigin_CardExpiry: every card and Secure Form lapses, so no wait
// of a task outlasts the shortest retention period, which a task under way
// would otherwise hold past: a chat request's after 30 days, background
// work's after 30 minutes.
func TestTaskOrigin_CardExpiry(t *testing.T) {
	raised := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	shortestRetention := time.Duration(port.MinRetentionDays) * 24 * time.Hour

	for _, tc := range []struct {
		origin port.TaskOrigin
		want   time.Duration
	}{
		{port.OriginChat, 30 * 24 * time.Hour},
		{port.OriginBackground, 30 * time.Minute},
	} {
		got := tc.origin.CardExpiry(raised)
		if want := raised.Add(tc.want); !got.Equal(want) {
			t.Errorf("%s: CardExpiry = %v, want %v", tc.origin, got, want)
		}

		if limit := raised.Add(shortestRetention); got.IsZero() || got.After(limit) {
			t.Errorf("%s: CardExpiry = %v, want a time no later than %v, the shortest retention period", tc.origin, got, limit)
		}
	}
}
