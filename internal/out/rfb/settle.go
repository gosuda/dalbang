package rfb

import (
	"context"
	"image"
	"math"
	"time"
)

// Settle returns the frame as it looks once the screen has stopped changing.
// It asks the server for the whole desktop, waits for the first update that
// follows, then waits until no update has arrived, and none is being read, for
// quiet. limit bounds the whole call: when it passes, Settle returns the frame
// as it is, so a screen that never rests (a video, a blinking cursor repainted
// as pixels) still yields a picture. It fails only when ctx ends or the Client
// stopped.
//
// A server that has not answered within quiet would otherwise be mistaken for
// a screen that has settled, which is why the quiet period starts at the first
// update and not at the call. For the same reason an update that takes longer
// than quiet to arrive and decode does not end the wait before it is painted.
func (c *Client) Settle(ctx context.Context, quiet, limit time.Duration) (*image.RGBA, error) {
	_, seen := c.activity()

	if err := c.send(appendUpdateRequest(nil, false, c.fb.bounds())); err != nil {
		return nil, err
	}

	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	if err := c.awaitQuiet(bounded, seen, quiet); err != nil {
		return nil, err
	}

	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}

	return c.Snapshot(), nil
}

// awaitQuiet returns nil once quiet has passed since the last activity after
// seen, or when ctx ends; it returns the Client's error if the Client stops.
func (c *Client) awaitQuiet(ctx context.Context, seen uint64, quiet time.Duration) error {
	idle := time.NewTimer(math.MaxInt64) // armed by the first activity
	defer idle.Stop()

	for {
		tick, gen := c.activity()
		if gen != seen {
			seen = gen

			idle.Reset(quiet)
		}

		if over, err := c.wake(ctx, tick, idle); over {
			return err
		}
	}
}

// wake waits for the next thing that matters to Settle and says whether the
// wait is over: another activity, the quiet period (which ends the wait
// unless an update is still being read), ctx, or the Client stopping.
func (c *Client) wake(ctx context.Context, tick <-chan struct{}, idle *time.Timer) (over bool, err error) {
	select {
	case <-tick:
		return false, nil
	case <-idle.C:
		return !c.reading(), nil
	case <-ctx.Done():
		return true, nil
	case <-c.done:
		return true, c.Err()
	}
}

// touch records server activity, updating says whether it starts a
// FramebufferUpdate (true) or ends one (false), and wakes every Settle that
// waits for it.
func (c *Client) touch(updating bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.gen++
	c.updating = updating

	close(c.tick)
	c.tick = make(chan struct{})
}

// reading says whether a FramebufferUpdate is being read right now.
func (c *Client) reading() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.updating
}

// activity returns the count of activities so far and a channel that closes
// at the next one.
func (c *Client) activity() (<-chan struct{}, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.tick, c.gen
}
