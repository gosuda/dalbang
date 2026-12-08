package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeComputer is a port.ComputerLifecycle whose answers each test sets.
// Every use case records its call.
type fakeComputer struct {
	status port.ComputerStatus
	// err fails every use case.
	err error
	// changeTakes is how long each use case runs. ctx bounds only the wait,
	// as the port says: a caller whose ctx ends first gets its cause.
	changeTakes time.Duration

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

// computerCall is one call of the use case it names.
type computerCall struct {
	useCase string
	p       port.Principal
}

func newFakeComputer() *fakeComputer {
	return &fakeComputer{
		status: port.ComputerStatus{
			State:  port.StateReady,
			Since:  time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
			Detail: port.DetailColdBootFallback,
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
