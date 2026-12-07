package rfb_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"image"
	"net"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/fake/rfbserver"
	"gosuda.org/dalbang/internal/out/rfb"
)

// testTimeout bounds every wait in these tests; a healthy run needs a small
// fraction of it.
const testTimeout = 10 * time.Second

// mix is a fixed-seed hash, so the test pictures are the same on every run.
func mix(v uint64) uint64 {
	v ^= v >> 30
	v *= 0xbf58476d1ce4e5b9
	v ^= v >> 27
	v *= 0x94d049bb133111eb

	return v ^ v>>31
}

// colour returns a stable colour for the given seed.
func colour(seed uint64) [3]byte {
	v := mix(seed)

	return [3]byte{byte(v), byte(v >> 8), byte(v >> 16)}
}

// testImage paints a picture whose 64x64 tiles cycle through the five kinds a
// ZRLE encoder chooses between: solid, two colours, three, twelve, and noise.
func testImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	cols := (w + 63) / 64

	for y := range h {
		for x := range w {
			tile := (y/64)*cols + x/64
			c := tileColour(tile, x, y)
			copy(img.Pix[img.PixOffset(x, y):], []byte{c[0], c[1], c[2], 0xff})
		}
	}

	return img
}

func tileColour(tile, x, y int) [3]byte {
	seed := uint64(tile)

	switch tile % 5 {
	case 0:
		return colour(seed)
	case 1:
		return colour(seed + uint64((x/3+y/5)%2))
	case 2:
		return colour(seed + uint64((x+y)%3))
	case 3:
		return colour(seed + uint64((x/2*7+y/2*3)%12))
	default:
		return colour(mix(seed) + uint64(x)<<20 + uint64(y))
	}
}

// serve runs a fake server on one end of a pipe and returns the other end.
// Cancelling ctx makes the server hang up. done closes the pipe, waits for the
// server to finish and returns what Serve returned; the test's cleanup calls
// it too.
func serve(ctx context.Context, t *testing.T, cfg rfbserver.Config) (net.Conn, *rfbserver.Server, func() error) {
	t.Helper()

	server := rfbserver.New(cfg)
	clientEnd, serverEnd := net.Pipe()

	var (
		wg       sync.WaitGroup
		serveErr error
	)

	wg.Go(func() { serveErr = server.Serve(ctx, serverEnd) })

	done := sync.OnceValue(func() error {
		_ = clientEnd.Close()
		_ = serverEnd.Close()

		wg.Wait()

		return serveErr
	})
	t.Cleanup(func() { _ = done() })

	return clientEnd, server, done
}

// pair connects a Client to a fake server and fails the test if either
// misbehaves.
func pair(t *testing.T, srv rfbserver.Config, cli rfb.Config) (*rfb.Client, *rfbserver.Server) {
	t.Helper()

	end, server, done := serve(t.Context(), t, srv)
	t.Cleanup(func() {
		if err := done(); err != nil {
			t.Errorf("fake server: %v", err)
		}
	})

	client, err := connect(t, end, cli)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	return client, server
}

// settle returns the frame once the screen is quiet.
func settle(t *testing.T, c *rfb.Client) *image.RGBA {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	img, err := c.Settle(ctx, 30*time.Millisecond, 5*time.Second)
	if err != nil {
		t.Fatalf("Settle: %v", err)
	}

	return img
}

// samePixels fails the test at the first pixel where got differs from want.
func samePixels(t *testing.T, got, want *image.RGBA) {
	t.Helper()

	if got.Rect != want.Rect {
		t.Fatalf("frame is %v, want %v", got.Rect, want.Rect)
	}

	for y := want.Rect.Min.Y; y < want.Rect.Max.Y; y++ {
		for x := want.Rect.Min.X; x < want.Rect.Max.X; x++ {
			if g, w := got.RGBAAt(x, y), want.RGBAAt(x, y); g != w {
				t.Fatalf("pixel (%d, %d) is %v, want %v", x, y, g, w)
			}
		}
	}
}

// describe names an encoding list for a subtest.
func describe(encodings []rfb.Encoding) string {
	return fmt.Sprint(encodings)
}

// randomPassword returns a throwaway password of eight characters, new on
// every run.
func randomPassword(t *testing.T) string {
	t.Helper()

	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("rand: %v", err)
	}

	return hex.EncodeToString(b)
}
