package port_test

import (
	"errors"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

const (
	absent       = port.StateAbsent
	provisioning = port.StateProvisioning
	booting      = port.StateBooting
	ready        = port.StateReady
	hibernated   = port.StateHibernated
	resetting    = port.StateResetting
	failed       = port.StateFailed
	destroyed    = port.StateDestroyed
)

// statusIn returns a status in state s that is well formed: a failure with a
// cause and a fix exactly when s is Failed.
func statusIn(s port.ComputerState) port.ComputerStatus {
	st := port.ComputerStatus{State: s}
	if s == failed {
		st.Failure = &port.ComputerFailure{Cause: port.FailedBooting, Fix: "check the server log, then recover the computer"}
	}

	return st
}

// TestCheckTransition_allowsExactlyTheLifecycle: Invariant 4 of the plan.
// Every use case and the idle and shutdown hibernations move a computer only
// through CheckTransition, so a move missing here strands a computer, and an
// extra one lets it skip a step, such as a first wake that skips
// provisioning or a reset of a computer that is still booting. That a wake
// leaves a Failed computer to its recovery is a rule of the use case, since
// both move it to Booting.
func TestCheckTransition_allowsExactlyTheLifecycle(t *testing.T) {
	type move struct{ from, to port.ComputerState }

	allowed := map[move]string{
		{absent, provisioning}:    "first wake",
		{provisioning, booting}:   "volumes and image ready",
		{provisioning, failed}:    "provisioning fails",
		{booting, ready}:          "boot or restore done",
		{booting, failed}:         "restore and cold boot both fail",
		{ready, hibernated}:       "hibernate",
		{ready, resetting}:        "reset a running computer",
		{ready, failed}:           "the computer ends by itself",
		{ready, destroyed}:        "destroy a running computer",
		{hibernated, booting}:     "wake",
		{hibernated, resetting}:   "reset a hibernated computer",
		{hibernated, destroyed}:   "destroy a hibernated computer",
		{resetting, booting}:      "reset done, boot cold",
		{resetting, failed}:       "reset fails",
		{failed, provisioning}:    "recover a failed provisioning",
		{failed, booting}:         "recover a failed boot",
		{failed, destroyed}:       "destroy a failed computer",
		{destroyed, provisioning}: "wake a destroyed computer: a new one",
	}

	states := []port.ComputerState{absent, provisioning, booting, ready, hibernated, resetting, failed, destroyed, "sleeping"}

	for _, from := range states {
		for _, to := range states {
			checkMove(t, from, to, allowed[move{from, to}])
		}
	}
}

// checkMove fails t unless CheckTransition allows from -> to when why names
// the reason for the move, and refuses it as a conflict when why is empty.
func checkMove(t *testing.T, from, to port.ComputerState, why string) {
	t.Helper()

	err := port.CheckTransition(from, statusIn(to))

	if why != "" {
		if err != nil {
			t.Errorf("%s -> %s (%s): %v, want it allowed", from, to, why, err)
		}

		return
	}

	te, ok := errors.AsType[*port.TransitionError](err)
	if code, _ := port.Classify(err); !ok || te.From != from || te.To != to || code != port.CodeConflict || !errors.Is(err, port.ErrConflict) {
		t.Errorf("%s -> %s = %v, want a *TransitionError from %s to %s that is ErrConflict", from, to, err, from, to)
	}
}

// TestCheckTransition_failureMatchesState: a client shows the cause and the
// operator's fix of a Failed computer, so a failure must come with both, and
// a status that is not Failed must not carry a stale one. Such a status is
// the app's bug, not the client's conflict, so it classifies as internal.
func TestCheckTransition_failureMatchesState(t *testing.T) {
	const fix = "free disk space under data_dir, then recover the computer"

	cases := []struct {
		name string
		to   port.ComputerStatus
		ok   bool
	}{
		{"failed with cause and fix", port.ComputerStatus{State: failed, Failure: &port.ComputerFailure{Cause: port.FailedBooting, Fix: fix}}, true},
		{"failed without failure", port.ComputerStatus{State: failed}, false},
		{"failed with an unknown cause", port.ComputerStatus{State: failed, Failure: &port.ComputerFailure{Cause: "disk", Fix: fix}}, false},
		{"failed without fix", port.ComputerStatus{State: failed, Failure: &port.ComputerFailure{Cause: port.FailedBooting}}, false},
		{"ready with a failure", port.ComputerStatus{State: ready, Failure: &port.ComputerFailure{Cause: port.FailedBooting, Fix: fix}}, false},
		{"ready without failure", port.ComputerStatus{State: ready}, true},
	}

	for _, tc := range cases {
		err := port.CheckTransition(booting, tc.to)

		switch code, _ := port.Classify(err); {
		case tc.ok && err != nil:
			t.Errorf("%s: %v, want it allowed", tc.name, err)
		case !tc.ok && code != port.CodeInternal:
			t.Errorf("%s: %v (code %q), want an internal error", tc.name, err, code)
		}
	}
}
