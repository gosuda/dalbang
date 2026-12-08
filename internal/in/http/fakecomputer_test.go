package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeComputer is a port.ComputerLifecycle and port.LiveView whose answers
// each test sets. Every use case records its call.
type fakeComputer struct {
	status port.ComputerStatus
	// err fails every lifecycle use case.
	err error
	// changeTakes is how long each lifecycle use case runs. ctx bounds only
	// the wait, as the port says: a caller whose ctx ends first gets its
	// cause.
	changeTakes time.Duration

	// WatchScreen sends views, then returns what watchEnd gives it, or the
	// cause of ctx.
	views    []port.ScreenView
	watchEnd chan error
	lease    port.ScreenLease
	// leaseErr fails every live view use case but WatchScreen.
	leaseErr error
	// releaseErr, when set, fails ReleaseScreen in place of leaseErr.
	releaseErr error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

// computerCall is one call of the use case it names.
type computerCall struct {
	useCase string
	p       port.Principal
}

type (
	watchCall   struct{ p port.Principal }
	acquireCall struct{ p port.Principal }
	renewCall   struct {
		p     port.Principal
		lease port.LeaseID
	}
	releaseCall struct {
		p     port.Principal
		lease port.LeaseID
	}
	inputCall struct {
		p     port.Principal
		lease port.LeaseID
		in    port.ScreenInput
	}
)

func newFakeComputer() *fakeComputer {
	return &fakeComputer{
		status: port.ComputerStatus{
			State:  port.StateReady,
			Since:  time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
			Detail: port.DetailColdBootFallback,
		},
		watchEnd: make(chan error),
		lease: port.ScreenLease{
			ID:        "lease-1",
			ExpiresAt: time.Date(2026, 12, 1, 10, 0, 15, 0, time.UTC),
		},
	}
}

func (f *fakeComputer) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeComputer) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeComputer) answer(ctx context.Context, useCase string, p port.Principal) (port.ComputerStatus, error) {
	f.record(computerCall{useCase: useCase, p: p})

	select {
	case <-time.After(f.changeTakes):
		return f.status, f.err
	case <-ctx.Done():
		return port.ComputerStatus{}, context.Cause(ctx)
	}
}

func (f *fakeComputer) ComputerStatus(ctx context.Context, p port.Principal) (port.ComputerStatus, error) {
	return f.answer(ctx, "status", p)
}

func (f *fakeComputer) WakeComputer(ctx context.Context, p port.Principal) (port.ComputerStatus, error) {
	return f.answer(ctx, "wake", p)
}

func (f *fakeComputer) HibernateComputer(ctx context.Context, p port.Principal) (port.ComputerStatus, error) {
	return f.answer(ctx, "hibernate", p)
}

func (f *fakeComputer) ResetComputer(ctx context.Context, p port.Principal) (port.ComputerStatus, error) {
	return f.answer(ctx, "reset", p)
}

func (f *fakeComputer) RecoverComputer(ctx context.Context, p port.Principal) (port.ComputerStatus, error) {
	return f.answer(ctx, "recover", p)
}

func (f *fakeComputer) WatchScreen(ctx context.Context, p port.Principal, send func(port.ScreenView) error) error {
	f.record(watchCall{p: p})

	for _, view := range f.views {
		if err := send(view); err != nil {
			return err
		}
	}

	select {
	case err := <-f.watchEnd:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (f *fakeComputer) AcquireScreen(_ context.Context, p port.Principal) (port.ScreenLease, error) {
	f.record(acquireCall{p: p})

	return f.lease, f.leaseErr
}

func (f *fakeComputer) RenewScreen(_ context.Context, p port.Principal, lease port.LeaseID) (port.ScreenLease, error) {
	f.record(renewCall{p: p, lease: lease})

	return f.lease, f.leaseErr
}

func (f *fakeComputer) ReleaseScreen(_ context.Context, p port.Principal, lease port.LeaseID) error {
	f.record(releaseCall{p: p, lease: lease})

	if f.releaseErr != nil {
		return f.releaseErr
	}

	return f.leaseErr
}

func (f *fakeComputer) SendScreenInput(_ context.Context, p port.Principal, lease port.LeaseID, in port.ScreenInput) error {
	f.record(inputCall{p: p, lease: lease, in: in})

	return f.leaseErr
}
