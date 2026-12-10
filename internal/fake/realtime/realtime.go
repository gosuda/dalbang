// Package realtime is an in-process port.Realtime for tests. The test
// plays the model: each session hands what it is sent to the react function
// its Realtime was made with and returns what that function answers, and
// Push adds outputs of the test's own. Each session keeps what it was sent,
// so a test can scan what went to the provider.
package realtime

import (
	"context"
	"errors"
	"slices"
	"sync"

	"gosuda.org/dalbang/internal/port"
)

// ErrClosed is why Recv and Send fail once the session is closed.
var ErrClosed = errors.New("fake realtime: the session is closed")

// React answers one input the session was sent with the outputs the model
// makes of it, which Recv returns in order. A nil React answers nothing.
type React func(s *Session, in port.RealtimeInput) []port.RealtimeOutput

// Realtime dials sessions of one model.
type Realtime struct {
	model port.ModelRef
	react React

	mu sync.Mutex
	// +checklocks:mu
	sessions []*Session
	// +checklocks:mu
	err error
	// +checklocks:mu
	dialed chan struct{}
}

var _ port.Realtime = (*Realtime)(nil)

// New returns a Realtime of model whose sessions answer with react.
func New(model port.ModelRef, react React) *Realtime {
	return &Realtime{model: model, react: react, dialed: make(chan struct{})}
}

func (r *Realtime) Model() port.ModelRef { return r.model }

// Fail makes every later Dial fail with err.
func (r *Realtime) Fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.err = err
}

// Dialed returns a channel that is closed at the next Dial.
func (r *Realtime) Dialed() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.dialed
}

// Sessions returns every session dialed, in order.
func (r *Realtime) Sessions() []*Session {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.sessions)
}

func (r *Realtime) Dial(ctx context.Context, setup port.RealtimeSetup) (port.RealtimeSession, error) {
	s := &Session{Setup: setup, react: r.react, ready: make(chan struct{}, 1), closed: make(chan struct{})}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.err != nil {
		return nil, r.err
	}

	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}

	r.sessions = append(r.sessions, s)
	close(r.dialed)
	r.dialed = make(chan struct{})

	return s, nil
}

// Session is one conversation with the fake model.
type Session struct {
	// Setup is what the session was dialed with.
	Setup port.RealtimeSetup
	react React
	// ready holds a value while outputs wait.
	ready     chan struct{}
	closed    chan struct{}
	closeOnce sync.Once

	mu sync.Mutex
	// +checklocks:mu
	sent []port.RealtimeInput
	// +checklocks:mu
	queued []port.RealtimeOutput
}

// Sent returns every input the session was sent, in order.
func (s *Session) Sent() []port.RealtimeInput {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.sent)
}

// Push queues outputs for Recv, as the model makes them unasked.
func (s *Session) Push(outs ...port.RealtimeOutput) {
	s.mu.Lock()
	s.queued = append(s.queued, outs...)
	s.mu.Unlock()

	select {
	case s.ready <- struct{}{}:
	default:
	}
}

func (s *Session) Send(ctx context.Context, in port.RealtimeInput) error {
	select {
	case <-s.closed:
		return ErrClosed
	default:
	}

	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	s.mu.Lock()
	s.sent = append(s.sent, in)
	s.mu.Unlock()

	if s.react != nil {
		s.Push(s.react(s, in)...)
	}

	return nil
}

func (s *Session) Recv(ctx context.Context) (port.RealtimeOutput, error) {
	for {
		s.mu.Lock()
		if len(s.queued) > 0 {
			out := s.queued[0]
			s.queued = s.queued[1:]
			s.mu.Unlock()

			return out, nil
		}
		s.mu.Unlock()

		select {
		case <-s.ready:
		case <-s.closed:
			return nil, ErrClosed
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

func (s *Session) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })

	return nil
}
