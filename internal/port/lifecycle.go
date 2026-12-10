package port

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// ComputerState is where a computer is in its life. Its moves are the ones
// CheckTransition allows: a computer is provisioned and booted once, then
// sleeps and wakes between Ready and Hibernated, and a reset or a failure
// sends it back through Booting. A destroyed computer is provisioned anew,
// with empty volumes, when its owner wakes it.
type ComputerState string

const (
	// StateAbsent: the account has no computer yet.
	StateAbsent ComputerState = "absent"
	// StateProvisioning: its volumes and the desktop image are being made
	// ready.
	StateProvisioning ComputerState = "provisioning"
	// StateBooting: it is starting, from its checkpoint or cold from its
	// volumes.
	StateBooting ComputerState = "booting"
	// StateReady: it runs, and its screen and guest can be used.
	StateReady ComputerState = "ready"
	// StateHibernated: it is saved and stopped, and wakes on use.
	StateHibernated ComputerState = "hibernated"
	// StateResetting: it is being stopped and its checkpoint dropped, to boot
	// cold from the volumes.
	StateResetting ComputerState = "resetting"
	// StateFailed: a step failed or it ended by itself; ComputerStatus.Failure
	// says which and what the operator does about it.
	StateFailed ComputerState = "failed"
	// StateDestroyed: it and its volumes are gone for good; a wake
	// provisions a new one.
	StateDestroyed ComputerState = "destroyed"
)

// CheckTransition reports whether a computer in state from may take on
// status to. A move its state does not allow fails with a *TransitionError;
// a status whose Failure does not match its state, set with a known cause and
// a fix exactly when the state is Failed, fails with an internal error.
func CheckTransition(from ComputerState, to ComputerStatus) error {
	if !slices.Contains(from.next(), to.State) {
		return &TransitionError{From: from, To: to.State}
	}

	return to.checkFailure()
}

// next lists the states s may move to. A wake from Hibernated passes through
// Booting, since a restore can fall back to a cold boot. Recovering a Failed
// computer redoes the step that failed: provisioning, or booting when the
// volumes exist.
func (s ComputerState) next() []ComputerState {
	switch s {
	case StateAbsent:
		return []ComputerState{StateProvisioning}
	case StateProvisioning:
		return []ComputerState{StateBooting, StateFailed}
	case StateBooting:
		return []ComputerState{StateReady, StateFailed}
	case StateReady:
		return []ComputerState{StateHibernated, StateResetting, StateFailed, StateDestroyed}
	case StateHibernated:
		return []ComputerState{StateBooting, StateResetting, StateDestroyed}
	case StateResetting:
		return []ComputerState{StateBooting, StateFailed}
	case StateFailed:
		return []ComputerState{StateProvisioning, StateBooting, StateDestroyed}
	case StateDestroyed:
		return []ComputerState{StateProvisioning}
	default:
		return nil
	}
}

func (s ComputerStatus) checkFailure() error {
	switch {
	case s.State != StateFailed && s.Failure != nil:
		return fmt.Errorf("a %s computer carries a failure", s.State)
	case s.State != StateFailed:
		return nil
	case s.Failure == nil:
		return errors.New("a failed computer carries no failure")
	case !s.Failure.Cause.known() || s.Failure.Fix == "":
		return fmt.Errorf("a failed computer needs a known cause and a fix, not %+v", *s.Failure)
	default:
		return nil
	}
}

// TransitionError refuses a move the computer's state does not allow, such
// as a reset while it boots. Its code is conflict, and its text, which a
// client may see, names both states.
type TransitionError struct {
	From, To ComputerState
}

func (e *TransitionError) Error() string {
	return fmt.Sprintf("the computer is %s and cannot become %s", e.From, e.To)
}

func (*TransitionError) errorCode() Code { return CodeConflict }

// Unwrap makes errors.Is(err, ErrConflict) hold for a refused move.
func (*TransitionError) Unwrap() error { return ErrConflict }

// ComputerStatus is what clients see of a computer.
type ComputerStatus struct {
	State ComputerState
	// Since is when the computer entered State; zero while Absent.
	Since  time.Time
	Detail StatusDetail
	// Failure is set exactly when State is StateFailed.
	Failure *ComputerFailure
}

// StatusDetail qualifies a state with something a client shows; empty means
// there is nothing to add.
type StatusDetail string

// DetailColdBootFallback: the computer woke from Hibernated but booted cold
// from its volumes, because its checkpoint was missing or would not restore.
// Its files are intact; the windows and programs open before it slept are
// gone.
const DetailColdBootFallback StatusDetail = "cold_boot_fallback"

// ComputerFailure says why a computer is Failed. Both fields are written by
// the app for clients and the operator; an adapter's error text, which can
// name host paths and sockets, goes to the server log instead.
type ComputerFailure struct {
	Cause FailureCause `json:"cause"`
	// Fix tells the operator what to do before recovering the computer.
	Fix string `json:"fix"`
}

// FailureCause names the step that failed.
type FailureCause string

const (
	// FailedProvisioning: the volumes or the desktop image could not be made
	// ready.
	FailedProvisioning FailureCause = "provisioning"
	// FailedBooting: neither a restore nor a cold boot started the computer.
	FailedBooting FailureCause = "booting"
	// FailedResetting: the computer could not be stopped or its checkpoint
	// dropped.
	FailedResetting FailureCause = "resetting"
	// FailedRunning: the computer ended by itself while Ready.
	FailedRunning FailureCause = "running"
)

func (c FailureCause) known() bool {
	switch c {
	case FailedProvisioning, FailedBooting, FailedResetting, FailedRunning:
		return true
	default:
		return false
	}
}

// StateChangeCause says what moved a computer to its new state.
type StateChangeCause string

const (
	// CauseRequested: the owner asked to wake, hibernate, reset or recover.
	CauseRequested StateChangeCause = "requested"
	// CauseIdle: the computer went unused for the idle timeout.
	CauseIdle StateChangeCause = "idle"
	// CauseShutdown: the server shut down and hibernated it.
	CauseShutdown StateChangeCause = "shutdown"
	// CauseFinished: the step it was in, provisioning, booting or resetting,
	// is done.
	CauseFinished StateChangeCause = "finished"
	// CauseFailed: the step it was in failed, or it ended by itself.
	CauseFailed StateChangeCause = "failed"
	// CauseRetention: the retention policy of its owner's team destroyed
	// it, unused for the policy's period.
	CauseRetention StateChangeCause = "retention"
)
