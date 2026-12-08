package port

import (
	"errors"
	"time"
)

// ComputerOptions are the computer settings the composition root gives the
// app. A zero field takes its default.
type ComputerOptions struct {
	// IdleTimeout is how long a Ready computer goes unused before it
	// hibernates.
	IdleTimeout time.Duration
	// LeaseTimeout is how long a screen lease lasts past its last heartbeat.
	LeaseTimeout time.Duration
}

const (
	defaultIdleTimeout = 30 * time.Minute
	// A client beats every few seconds, so a lease rides out a short network
	// stall, yet a vanished holder blocks the agent no longer than this.
	defaultLeaseTimeout = 15 * time.Second
)

// Resolve fills in the defaults and reports every negative timeout.
func (o ComputerOptions) Resolve() (ComputerOptions, error) {
	if o.IdleTimeout == 0 {
		o.IdleTimeout = defaultIdleTimeout
	}

	if o.LeaseTimeout == 0 {
		o.LeaseTimeout = defaultLeaseTimeout
	}

	if err := errors.Join(positive("idle_timeout", o.IdleTimeout), positive("lease_timeout", o.LeaseTimeout)); err != nil {
		return ComputerOptions{}, err
	}

	return o, nil
}

func positive(field string, d time.Duration) error {
	if d <= 0 {
		return &InvalidError{Field: field, Reason: "must be positive"}
	}

	return nil
}
