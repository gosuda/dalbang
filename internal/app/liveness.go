package app

import (
	"context"
	"fmt"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// errSessionEnded is why every use bound to a session stops: the session was
// revoked, or its refresh expiry passed, so only a new sign-in gets back in.
var errSessionEnded = fmt.Errorf("the session has ended: %w", port.ErrUnauthenticated)

// liveness tracks which sessions may act in this process. A principal comes
// only from Authenticate, which binds its session here, so a session with no
// live entry acts for no one: it was revoked, its refresh expiry passed, or
// this process never authenticated it.
//
// An entry outlives its session's end until the latest refresh expiry the
// session had, so an Authenticate that read the session before a revocation
// and binds it after finds the ended entry and cannot revive it; a bind
// whose expiry has passed adds nothing.
type liveness struct {
	// ended has ended, for a use of a session that is gone.
	ended context.Context

	mu sync.Mutex
	// +checklocks:mu
	sessions map[port.SessionID]*sessionLife
}

// sessionLife is one session in this process. ctx ends, with
// errSessionEnded as its cause, when the session ends.
type sessionLife struct {
	ctx   context.Context
	end   context.CancelCauseFunc
	until time.Time
	timer *time.Timer
}

func newLiveness() *liveness {
	ended, end := context.WithCancel(context.Background())
	end()

	return &liveness{sessions: map[port.SessionID]*sessionLife{}, ended: ended}
}

// bind records that session id may act until its refresh expiry until, or
// moves that expiry later. It never revives an ended session.
func (l *liveness) bind(id port.SessionID, until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()

	life, ok := l.sessions[id]

	switch {
	case !ok && now.Before(until):
		ctx, end := context.WithCancelCause(context.Background())
		life = &sessionLife{ctx: ctx, end: end, until: until}
		life.timer = time.AfterFunc(until.Sub(now), func() { l.expire(id, life) })
		l.sessions[id] = life
	case ok && until.After(life.until):
		life.until = until
		life.timer.Reset(until.Sub(now))
	}
}

// end ends session id and every use bound to it. The ended entry stays
// until the latest refresh expiry an in-flight refresh could supply,
// refreshLifetime from now, so a bind racing the revocation stays ended,
// whether or not this process had bound the session before.
func (l *liveness) end(id port.SessionID) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if life, ok := l.sessions[id]; ok {
		life.end(errSessionEnded)

		now := time.Now()
		if until := now.Add(refreshLifetime); until.After(life.until) {
			life.until = until
			life.timer.Reset(until.Sub(now))
		}

		return
	}

	ctx, end := context.WithCancelCause(context.Background())
	end(errSessionEnded)

	life := &sessionLife{ctx: ctx, end: end, until: time.Now().Add(refreshLifetime)}
	life.timer = time.AfterFunc(refreshLifetime, func() { l.expire(id, life) })
	l.sessions[id] = life
}

// expire ends life once its refresh expiry has passed and forgets it. A
// timer that ran before the expiry, because a bind moved it later or the
// wall clock stepped back, runs again at the expiry.
func (l *liveness) expire(id port.SessionID, life *sessionLife) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.sessions[id] != life {
		return
	}

	if left := time.Until(life.until); left > 0 {
		life.timer.Reset(left)

		return
	}

	life.end(errSessionEnded)
	delete(l.sessions, id)
}

// check fails with errSessionEnded when p's session cannot act.
func (l *liveness) check(p port.Principal) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if life, ok := l.sessions[p.SessionID]; !ok || life.ctx.Err() != nil {
		return errSessionEnded
	}

	return nil
}

// onEnd runs f in a goroutine of its own when p's session ends, at once
// when it has ended already, unless stop runs first. A use calls check
// before it starts and onEnd once it is in place, so a session that ends
// between the two still ends the use.
func (l *liveness) onEnd(p port.Principal, f func()) (stop func() bool) {
	l.mu.Lock()
	life, ok := l.sessions[p.SessionID]
	l.mu.Unlock()

	if !ok {
		return context.AfterFunc(l.ended, f)
	}

	return context.AfterFunc(life.ctx, f)
}
