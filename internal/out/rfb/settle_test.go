package rfb_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"slices"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/fake/rfbserver"
	"gosuda.org/dalbang/internal/out/rfb"
)

// timedSettle calls Settle and says how long it took.
func timedSettle(t *testing.T, c *rfb.Client, quiet, limit time.Duration) (*image.RGBA, time.Duration) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	start := time.Now()

	img, err := c.Settle(ctx, quiet, limit)
	if err != nil {
		t.Fatalf("Settle: %v", err)
	}

	return img, time.Since(start)
}

// TestClient_settleWaitsForQuiet: updates 40 ms apart keep the screen busy, so
// Settle must return the last picture and not the first it hears of.
func TestClient_settleWaitsForQuiet(t *testing.T) {
	frames := []*image.RGBA{noiseImage(64, 64, 10), noiseImage(64, 64, 11), noiseImage(64, 64, 12), noiseImage(64, 64, 13)}
	c, srv := pair(t, rfbserver.Config{Image: frames[0]}, rfb.Config{})
	settle(t, c)

	var (
		wg      sync.WaitGroup
		pushErr error
	)

	wg.Go(func() {
		for _, f := range frames[1:] {
			pushErr = errors.Join(pushErr, srv.SetImage(f))

			time.Sleep(40 * time.Millisecond)
		}
	})

	got, elapsed := timedSettle(t, c, 250*time.Millisecond, 5*time.Second)
	wg.Wait()

	if pushErr != nil {
		t.Fatalf("SetImage: %v", pushErr)
	}

	samePixels(t, got, frames[3])

	if elapsed < 250*time.Millisecond {
		t.Errorf("Settle took %v, less than the quiet period", elapsed)
	}
}

// TestClient_settleStopsAtLimit: a screen that never rests still yields a
// picture once the limit passes.
func TestClient_settleStopsAtLimit(t *testing.T) {
	c, srv := pair(t, rfbserver.Config{Image: noiseImage(64, 64, 0)}, rfb.Config{})
	settle(t, c)

	ctx, stop := context.WithCancel(t.Context())

	var wg sync.WaitGroup

	wg.Go(func() {
		for seed := uint64(1); ctx.Err() == nil; seed++ {
			_ = srv.SetImage(noiseImage(64, 64, seed))

			time.Sleep(10 * time.Millisecond)
		}
	})

	got, elapsed := timedSettle(t, c, 200*time.Millisecond, 600*time.Millisecond)

	stop()
	wg.Wait()

	if elapsed < 500*time.Millisecond || elapsed > 4*time.Second {
		t.Errorf("Settle took %v, want about the 600ms limit", elapsed)
	}

	if got.Rect != image.Rect(0, 0, 64, 64) {
		t.Errorf("frame is %v, want 64x64", got.Rect)
	}
}

// TestClient_settleAsksForWholeFrame: on a static screen nothing changes, so
// only a non-incremental request makes the server send the picture again.
func TestClient_settleAsksForWholeFrame(t *testing.T) {
	events := newEvents()
	c, _ := pair(t, rfbserver.Config{Image: testImage(40, 30)}, rfb.Config{OnEvent: events.on})
	settle(t, c)
	events.drain()

	_, elapsed := timedSettle(t, c, 30*time.Millisecond, 3*time.Second)
	await(t, events, updateOf(image.Rect(0, 0, 40, 30)))

	if elapsed > 2*time.Second {
		t.Errorf("Settle took %v on a static screen, want it to end soon after the quiet period", elapsed)
	}
}

// slowDesktop scripts a server whose desktop is 8x6 and black until it sends
// red: the steps run after the handshake, which the Settle in the test
// follows.
func slowDesktop(after ...step) []step {
	return flow(noneHandshake(), []step{hear(firstRequest(8, 6))}, after)
}

func redPixels(w, h int) []byte {
	var b []byte
	for range w * h {
		b = append(b, 255, 0, 0, 0)
	}

	return b
}

// checkFrame settles the client and fails unless the picture is want and the
// call took at least wantAtLeast, which the slow server forces.
func checkFrame(t *testing.T, c *rfb.Client, want *image.RGBA, wantAtLeast time.Duration) {
	t.Helper()

	got, elapsed := timedSettle(t, c, 100*time.Millisecond, 5*time.Second)
	if elapsed < wantAtLeast {
		t.Errorf("Settle took %v, want at least %v: it must outlast the slow server", elapsed, wantAtLeast)
	}

	samePixels(t, got, want)
}

// redDesktop is the 8x6 desktop of slowDesktop with its top rows painted red.
func redDesktop(rows int) *image.RGBA {
	black := image.NewRGBA(image.Rect(0, 0, 8, 6))
	for i := 3; i < len(black.Pix); i += 4 {
		black.Pix[i] = 0xff
	}

	return painted(black, image.Rect(0, 0, 8, rows), [3]byte{255, 0, 0})
}

// TestClient_settleWaitsForSlowReply: a server that answers later than the
// quiet period must not be mistaken for a screen that has settled.
func TestClient_settleWaitsForSlowReply(t *testing.T) {
	steps := slowDesktop(pause(400*time.Millisecond), say(fbUpdate(rectData(rect{0, 0, 8, 6}, wireRaw, redPixels(8, 6)))))
	c, err := connect(t, scripted(t, steps...), rfb.Config{})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	checkFrame(t, c, redDesktop(6), 400*time.Millisecond)
}

// TestClient_settleWaitsForSlowUpdate: an update that starts arriving and then
// stalls for longer than the quiet period is still in progress, not over. It
// matters most after another update, when the quiet timer is already running.
func TestClient_settleWaitsForSlowUpdate(t *testing.T) {
	stalled := []step{
		// The update header and the header of its one rectangle; the pixels follow.
		say(fbUpdate(rectHead(rect{0, 0, 8, 3}, wireRaw))),
		pause(400 * time.Millisecond),
		say(redPixels(8, 3)),
	}
	quick := []step{
		say(fbUpdate(rectData(rect{0, 3, 8, 3}, wireRaw, bytes.Repeat(lit(0, 0, 255, 0), 8*3)))),
		hear(lit(3, 1, 0, 0, 0, 0, 0, 8, 0, 6)),
	}

	blueBelow := painted(redDesktop(3), image.Rect(0, 3, 8, 6), [3]byte{0, 0, 255})

	cases := []struct {
		name  string
		steps []step
		want  *image.RGBA
	}{
		{"the first update stalls", stalled, redDesktop(3)},
		{"an update stalls after a quick one", slices.Concat(quick, stalled), blueBelow},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := connect(t, scripted(t, slowDesktop(tc.steps...)...), rfb.Config{})
			if err != nil {
				t.Fatalf("Connect: %v", err)
			}

			checkFrame(t, c, tc.want, 400*time.Millisecond)
		})
	}
}

func TestClient_settleCancelled(t *testing.T) {
	c, _ := pair(t, rfbserver.Config{Image: testImage(40, 30)}, rfb.Config{})

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)

	if _, err := c.Settle(ctx, time.Hour, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("Settle error = %v, want context.Canceled", err)
	}
}

func TestClient_settleAfterClose(t *testing.T) {
	c, _ := pair(t, rfbserver.Config{Image: testImage(40, 30)}, rfb.Config{})

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	if _, err := c.Settle(ctx, 10*time.Millisecond, time.Second); err == nil {
		t.Error("Settle on a closed Client returned no error")
	}
}
