package rfb_test

import (
	"context"
	"errors"
	"image"
	"io"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/rfbserver"
	"gosuda.org/dalbang/internal/out/rfb"
)

// TestConnect_contextCancelUnblocksHandshake: the transport has no deadlines,
// so cancelling the context is the only way out of a read that waits for a
// server that never speaks.
func TestConnect_contextCancelUnblocksHandshake(t *testing.T) {
	cases := []struct {
		name   string
		cancel func(context.CancelFunc)
	}{
		{"cancelled while waiting", func(cancel context.CancelFunc) { time.AfterFunc(50*time.Millisecond, cancel) }},
		{"cancelled before the call", func(cancel context.CancelFunc) { cancel() }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			tc.cancel(cancel)

			var (
				wg   sync.WaitGroup
				err  error
				done = make(chan struct{})
				end  = scripted(t)
			)

			wg.Go(func() {
				_, err = rfb.Connect(ctx, end, rfb.Config{})

				close(done)
			})

			// If Connect never returns, closing the pipe frees the goroutine.
			t.Cleanup(func() {
				_ = end.Close()

				wg.Wait()
			})

			wait(t, done, "Connect to return after the cancellation")

			if !errors.Is(err, context.Canceled) {
				t.Errorf("Connect error = %v, want context.Canceled", err)
			}
		})
	}
}

// TestClient_contextCancelStopsReader: after the handshake the same context
// still ends the Client: the reader's blocked read returns and Err says why.
func TestClient_contextCancelStopsReader(t *testing.T) {
	end, _, done := serve(t.Context(), t, rfbserver.Config{Image: testImage(8, 8)})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	c, err := rfb.Connect(ctx, end, rfb.Config{})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	cancel()
	wait(t, c.Done(), "the reader to stop")

	if err := c.Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("Err() = %v, want context.Canceled", err)
	}

	if err := done(); err != nil {
		t.Errorf("fake server: %v", err)
	}
}

func TestClient_closeStopsReader(t *testing.T) {
	c, _ := pair(t, rfbserver.Config{Image: testImage(8, 8)}, rfb.Config{})

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	wait(t, c.Done(), "the reader to stop")

	if err := c.Err(); !errors.Is(err, rfb.ErrClosed) {
		t.Errorf("Err() = %v, want ErrClosed", err)
	}

	if err := c.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

// TestClient_serverHangUp: when the server goes away while the Client waits
// for it, the Client stops with the end of the stream, io.EOF, and sending
// fails instead of hanging.
func TestClient_serverHangUp(t *testing.T) {
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()

	end, _, _ := serve(ctx, t, rfbserver.Config{Image: testImage(8, 8)})
	events := newEvents()

	c, err := connect(t, end, rfb.Config{OnEvent: events.on})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	// The Client reports an update once it has sent its request for the next
	// one, so from here on it only reads.
	await(t, events, func(rfb.Update) bool { return true })

	hangUp()
	wait(t, c.Done(), "the reader to stop")

	if err := c.Err(); !errors.Is(err, io.EOF) {
		t.Errorf("Err() = %v, want io.EOF", err)
	}

	if err := c.Key(rfb.KeyReturn, true); err == nil {
		t.Error("Key after the server hung up returned no error")
	}
}

// TestClient_serverGoneBeforeTheNextRequest: a server that hangs up before it
// takes the request for the next update ends the stream at the Client's
// write, so the Client stops with that write's error and sending fails
// instead of hanging.
func TestClient_serverGoneBeforeTheNextRequest(t *testing.T) {
	end := scripted(t, flow(noneHandshake(), []step{
		say(fbUpdate(rawRect(rect{0, 0, 1, 1}, [3]byte{1, 2, 3}))),
		leave(),
	})...)

	c, err := connect(t, end, rfb.Config{})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	wait(t, c.Done(), "the reader to stop")

	if err := c.Err(); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("Err() = %v, want io.ErrClosedPipe, the pipe's error for a write after its far end closed", err)
	}

	if err := c.Key(rfb.KeyReturn, true); err == nil {
		t.Error("Key after the server hung up returned no error")
	}
}

// TestClient_serverStopsReading: a message the server does not take, because
// it stopped reading but keeps the connection open, stops the Client with
// ErrStalled instead of blocking its sender for good.
func TestClient_serverStopsReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, err := rfb.Connect(t.Context(), scripted(t, noneHandshake()...), rfb.Config{})
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		defer func() { _ = c.Close() }()

		if err := c.Key(rfb.KeyReturn, true); !errors.Is(err, rfb.ErrStalled) {
			t.Errorf("Key to a server that stopped reading = %v, want ErrStalled", err)
		}

		wait(t, c.Done(), "the client to stop")
	})
}

// TestClient_closeWaitsForOnEvent: Close returns only after the OnEvent that
// is running has returned, so a handler can rely on nothing running after Close.
func TestClient_closeWaitsForOnEvent(t *testing.T) {
	var (
		wg      sync.WaitGroup
		once    sync.Once
		entered = make(chan struct{})
		release = make(chan struct{})
		closed  = make(chan struct{})
	)

	onEvent := func(rfb.Event) {
		once.Do(func() { close(entered) })

		select {
		case <-release:
		case <-t.Context().Done():
		}
	}

	c, _ := pair(t, rfbserver.Config{Image: testImage(8, 8)}, rfb.Config{OnEvent: onEvent})
	wait(t, entered, "the first event to reach OnEvent")

	wg.Go(func() {
		_ = c.Close()

		close(closed)
	})

	select {
	case <-closed:
		t.Error("Close returned while OnEvent was still running")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	wait(t, closed, "Close to return once OnEvent returned")
	wg.Wait()
}

// TestClient_concurrentUse has several goroutines use one Client while the
// server keeps changing the picture; the race detector is the oracle.
func TestClient_concurrentUse(t *testing.T) {
	c, srv := pair(t, rfbserver.Config{Image: noiseImage(48, 48, 0)}, rfb.Config{})
	settle(t, c)

	ctx, stop := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer stop()

	var wg sync.WaitGroup

	wg.Go(func() {
		for seed := uint64(1); ctx.Err() == nil; seed++ {
			_ = srv.SetImage(noiseImage(48, 48, seed))

			time.Sleep(2 * time.Millisecond)
		}
	})
	wg.Go(func() {
		for ctx.Err() == nil {
			_ = c.Snapshot()
			_ = c.Cursor()
		}
	})
	wg.Go(func() {
		for ctx.Err() == nil {
			_ = c.Key('a', true)
			_ = c.Pointer(rfb.ButtonLeft, 1, 2)
		}
	})
	wg.Go(func() {
		for ctx.Err() == nil {
			_, _ = c.Settle(ctx, 5*time.Millisecond, 50*time.Millisecond)
		}
	})

	wg.Wait()

	if got := c.Snapshot().Rect; got != image.Rect(0, 0, 48, 48) {
		t.Errorf("frame is %v after the run", got)
	}
}
