package port_test

import (
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestComputerOptions_resolveFillsOnlyUnset: an operator who sets nothing
// gets the 30-minute idle hibernation the plan promises and a working lease
// timeout, and one who sets a value keeps it.
func TestComputerOptions_resolveFillsOnlyUnset(t *testing.T) {
	defaults, err := port.ComputerOptions{}.Resolve()
	if err != nil || defaults.IdleTimeout != 30*time.Minute || defaults.LeaseTimeout <= 0 {
		t.Errorf("zero options resolve to %+v, %v; want a 30m idle timeout and a positive lease timeout", defaults, err)
	}

	set := port.ComputerOptions{IdleTimeout: 2 * time.Hour, LeaseTimeout: time.Minute}

	got, err := set.Resolve()
	if err != nil || got != set {
		t.Errorf("%+v resolves to %+v, %v; want it unchanged", set, got, err)
	}
}
