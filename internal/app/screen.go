package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"gosuda.org/dalbang/internal/port"
)

const (
	// maxDirtyRects bounds what a slow watcher has waiting: past it, the
	// waiting rectangles merge into the one that bounds them all.
	maxDirtyRects = 64
	// screenDialTimeout bounds a dial of the screen, handshake included: a
	// screen server that accepts the connection and never greets, as a
	// frozen Xvnc does, must not hold up whoever dials.
	screenDialTimeout = 10 * time.Second
)

// running is a Ready computer with its one screen connection, which the
// watchers and the lease holder share. connect dials the screen with the
// password the computer started with. life ends when the computer leaves
// Ready.
type running struct {
	comp port.Computer
	// policy is the team policy comp started under, which binds it until
	// it ends.
	policy port.TeamPolicy
	life   context.Context
	leave  context.CancelFunc

	// uses counts the guest commands of Files and MCP servers under way,
	// which end with life; leaving Ready waits for them, as a checkpoint
	// fails while a command runs. It rises only while m.run is r, under m.mu.
	uses sync.WaitGroup

	// input is held by the one goroutine that writes to the screen or ends
	// the lease; see takeInput.
	input *semaphore.Weighted

	dial sync.Mutex
	// +checklocks:dial
	connect func(ctx context.Context, onChange func(port.ScreenChange)) (port.Screen, error)
	// +checklocks:dial
	screen port.Screen
	// +checklocks:dial
	endScreen context.CancelFunc

	fan sync.Mutex
	// +checklocks:fan
	watchers map[*watcher]struct{}
}

// screenFor returns the screen connection, dialling it when there is none
// or the last one ended. The dial ends with ctx, with the computer's life or
// after screenDialTimeout, whichever comes first; the connection lasts until
// closeScreen, which leaving Ready calls. When the dial fails because ctx
// ended with the caller's session, screenFor reports the session's end, not
// an unavailable screen.
func (r *running) screenFor(ctx context.Context) (port.Screen, error) {
	r.dial.Lock()
	defer r.dial.Unlock()

	if r.screen != nil && !screenEnded(r.screen) {
		return r.screen, nil
	}

	if r.life.Err() != nil {
		return nil, errNotReady
	}

	dialing, cancel := context.WithTimeout(ctx, screenDialTimeout)
	defer cancel()

	defer r.onLeave(cancel)()

	lifetime, end := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(dialing, end)

	screen, err := r.connect(lifetime, r.onChange)
	if !stop() && err == nil {
		_ = screen.Close()
		err = context.Cause(dialing)
	}

	if err != nil {
		end()

		return nil, r.dialFailure(ctx, err)
	}

	r.screen, r.endScreen = screen, end

	return screen, nil
}

// onLeave runs fn once the computer leaves Ready, unless the stop it
// returns runs first.
func (r *running) onLeave(fn func()) (stop func() bool) {
	return context.AfterFunc(r.life, fn)
}

// dialFailure maps a failed screen dial to what its caller acts on: leaving
// Ready ends every use as a conflict, then the end of the caller's session
// ends its use as unauthenticated, and anything else is a screen that does
// not answer.
func (r *running) dialFailure(ctx context.Context, err error) error {
	if r.life.Err() != nil {
		return errNotReady
	}

	if cause := context.Cause(ctx); errors.Is(cause, errSessionEnded) {
		return cause
	}

	return fmt.Errorf("the computer's screen does not answer: %w: %w", port.ErrUnavailable, err)
}

func screenEnded(s port.Screen) bool {
	select {
	case <-s.Done():
		return true
	default:
		return false
	}
}

// closeScreen ends the screen connection and waits until onChange no
// longer runs.
func (r *running) closeScreen() {
	r.dial.Lock()
	defer r.dial.Unlock()

	if r.screen != nil {
		_ = r.screen.Close()
		r.endScreen()
		r.screen = nil
	}
}

// onChange runs on the connection's reader goroutine, so it only hands the
// change to each watcher.
func (r *running) onChange(change port.ScreenChange) {
	r.fan.Lock()
	defer r.fan.Unlock()

	for w := range r.watchers {
		w.add(change)
	}
}

// subscribe adds a watcher that starts with a resize, so its first flush
// sends the size and the whole screen.
func (r *running) subscribe() *watcher {
	w := &watcher{wake: make(chan struct{}, 1), resized: true}

	r.fan.Lock()
	defer r.fan.Unlock()

	r.watchers[w] = struct{}{}

	return w
}

func (r *running) unsubscribe(w *watcher) {
	r.fan.Lock()
	defer r.fan.Unlock()

	delete(r.watchers, w)
}

func (c *computers) WatchScreen(ctx context.Context, p port.Principal, send func(port.ScreenView) error) error {
	if err := c.backend(); err != nil {
		return fmt.Errorf("watch the screen: %w", err)
	}

	if err := c.lives.check(p); err != nil {
		return fmt.Errorf("watch the screen: %w", err)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	defer c.lives.onEnd(p, func() { cancel(errSessionEnded) })()

	m := c.machine(p.Account.ID)

	r, err := m.watch()
	if err != nil {
		return fmt.Errorf("watch the screen: %w", err)
	}
	defer m.unwatch()

	screen, err := r.screenFor(ctx)
	if err != nil {
		return fmt.Errorf("watch the screen: %w", err)
	}

	w := r.subscribe()
	defer r.unsubscribe(w)

	for {
		if err := w.flush(screen.Snapshot, send); err != nil {
			return err
		}

		if err := w.next(ctx, r, screen); err != nil {
			return err
		}
	}
}

// next waits until w has something to send, and fails when the watch
// ends first.
func (w *watcher) next(ctx context.Context, r *running, screen port.Screen) error {
	select {
	case <-w.wake:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-r.life.Done():
		return fmt.Errorf("watch the screen: %w", errNotReady)
	case <-screen.Done():
		// Leaving Ready ends r.life before it closes the screen, so a
		// screen that ended with its computer reads as the computer's
		// leaving, whichever case the select picked.
		if r.life.Err() != nil {
			return fmt.Errorf("watch the screen: %w", errNotReady)
		}

		return fmt.Errorf("watch the screen: the screen connection ended: %w: %w", port.ErrUnavailable, screen.Err())
	}
}

func (m *machine) watch() (*running, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.run == nil {
		return nil, errNotReady
	}

	m.watchers++
	m.touch()

	return m.run, nil
}

func (m *machine) unwatch() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.watchers--
	m.touch()
}

// watcher is what one WatchScreen has yet to send.
type watcher struct {
	wake chan struct{}

	mu sync.Mutex
	// +checklocks:mu
	resized bool
	// +checklocks:mu
	dirty []image.Rectangle
}

func (w *watcher) add(change port.ScreenChange) {
	w.mu.Lock()

	switch change := change.(type) {
	case port.ScreenResize:
		w.resized, w.dirty = true, nil
	case port.ScreenDirty:
		if !w.resized {
			w.dirty = append(w.dirty, change.Rects...)
		}

		if len(w.dirty) > maxDirtyRects {
			w.dirty = []image.Rectangle{bounding(w.dirty)}
		}
	}

	w.mu.Unlock()

	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func bounding(rects []image.Rectangle) image.Rectangle {
	var b image.Rectangle
	for _, r := range rects {
		b = b.Union(r)
	}

	return b
}

// flush sends what changed since the last flush: after a resize the new
// size and a tile of the whole screen, otherwise a tile of each dirty
// rectangle. It takes a snapshot only when there is something to send.
func (w *watcher) flush(snapshot func() *image.RGBA, send func(port.ScreenView) error) error {
	w.mu.Lock()
	resized, dirty := w.resized, w.dirty
	w.resized, w.dirty = false, nil
	w.mu.Unlock()

	if !resized && len(dirty) == 0 {
		return nil
	}

	img := snapshot()
	if resized {
		size := img.Rect.Size()
		if err := send(port.ScreenResize{Width: size.X, Height: size.Y}); err != nil {
			return err
		}

		dirty = []image.Rectangle{img.Rect}
	}

	for _, r := range dirty {
		r = r.Intersect(img.Rect)
		if r.Empty() {
			continue
		}

		tile, err := encodeTile(img, r)
		if err != nil {
			return err
		}

		if err := send(tile); err != nil {
			return err
		}
	}

	return nil
}

// encodeTile crops r out of img as a PNG: lossless, so text on the screen
// stays sharp, and at the fastest compression, since a tile is sent once and
// the delay of a viewer's screen matters more than its bytes.
func encodeTile(img *image.RGBA, r image.Rectangle) (port.Tile, error) {
	var buf bytes.Buffer

	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img.SubImage(r)); err != nil {
		return port.Tile{}, fmt.Errorf("encode the tile at %v: %w", r, err)
	}

	return port.Tile{Rect: r, Codec: port.TilePNG, Data: buf.Bytes()}, nil
}
