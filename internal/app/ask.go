package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	// retryFirst and retryMax bound the wait before each new try of a
	// provider that cannot be reached; it doubles from the first to the
	// last.
	retryFirst = 2 * time.Second
	retryMax   = 2 * time.Minute
)

// ask sends req from Thinking and returns the model's answer, stored with
// its usage. While the provider cannot be reached, the task is Blocked on
// the model and tries again after a backoff with jitter, until the provider
// answers or the task is stopped.
func (r *runner) ask(ctx context.Context, req port.ModelRequest) (answer, error) {
	r.tainted = r.tainted || req.Search.Web || req.Search.X

	for attempt := 0; ; attempt++ {
		ans, unavailable, err := r.spend(ctx, req)
		if !unavailable {
			return ans, err
		}

		if err := r.blockOnModel(ctx, attempt); err != nil {
			return answer{}, err
		}
	}
}

// spend makes one model call within the task's limits, as reserve bounds
// it, and stores the answer with its usage before it gives the owner's slot
// back. It reports whether the provider could not be reached, so the call
// can be tried again; the slot is free while the task waits.
func (r *runner) spend(ctx context.Context, req port.ModelRequest) (answer, bool, error) {
	release, err := r.reserve(ctx)
	if err != nil {
		return answer{}, false, err
	}
	defer release()

	if err := r.toThinking(ctx); err != nil {
		return answer{}, false, err
	}

	ans, err := r.generate(ctx, req)
	if err != nil {
		return answer{}, ctx.Err() == nil && errors.Is(err, port.ErrUnavailable), errors.Join(err, context.Cause(ctx))
	}

	return ans, false, r.keepAnswer(ctx, ans)
}

// blockOnModel moves the task to Blocked on the model and waits out the
// backoff before try attempt+1.
func (r *runner) blockOnModel(ctx context.Context, attempt int) error {
	blocked := port.TaskStatus{State: port.TaskBlocked, Problem: port.ProblemModel}
	if err := r.move(ctx, blocked, botStream(r.bot)); err != nil {
		return err
	}

	t := time.NewTimer(backoff(attempt))
	defer t.Stop()

	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// backoff is the wait before try attempt+1: half of a doubling delay, plus
// a random part of the other half, so tasks that failed together do not try
// again together.
func backoff(attempt int) time.Duration {
	d := min(retryMax, retryFirst<<min(attempt, 16))

	jitter, err := rand.Int(rand.Reader, big.NewInt(int64(d/2)+1))
	if err != nil {
		return d
	}

	return d/2 + time.Duration(jitter.Int64())
}

// generate ranges over the model's answer to req. Parts yielded before a
// failure belong to no answer, so a failure returns none.
func (r *runner) generate(ctx context.Context, req port.ModelRequest) (answer, error) {
	ans := answer{searched: req.Search.Web || req.Search.X}

	for e, err := range r.a.model.Generate(ctx, req) {
		if err != nil {
			return answer{}, err
		}

		ans.add(e)
	}

	if ans.stop == "" {
		return answer{}, fmt.Errorf("the answer of %v ended without a stop reason", req.Model)
	}

	return ans, nil
}

// add takes in one event of the answer.
func (ans *answer) add(e port.ModelEvent) {
	switch e := e.(type) {
	case port.TextPart:
		ans.parts = append(ans.parts, e)
	case port.Continuation:
		ans.parts = append(ans.parts, e)
	case port.ToolCallPart:
		ans.parts = append(ans.parts, e)
		ans.calls = append(ans.calls, e.Call)
	case port.TokenUsage:
		ans.usage = e
	case port.StopReason:
		ans.stop = e
	case port.TextDelta:
	}
}
