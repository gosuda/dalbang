package rfb_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"image"
	"slices"
	"testing"

	"gosuda.org/dalbang/internal/out/rfb"
)

// rect is the position and size in a rectangle header. For a pseudo-encoding
// x and y mean something else, such as a cursor's hotspot.
type rect struct{ x, y, w, h int }

func rectHead(r rect, enc uint32) []byte {
	return slices.Concat(be16(r.x), be16(r.y), be16(r.w), be16(r.h), be32(enc))
}

// rectData is one whole rectangle: its header, then the body in as many parts
// as is convenient.
func rectData(r rect, enc uint32, body ...[]byte) []byte {
	return slices.Concat(rectHead(r, enc), slices.Concat(body...))
}

// fbUpdate is a FramebufferUpdate of these whole rectangles. A test that sends
// a rectangle in pieces passes the header alone: the count still says one.
func fbUpdate(rects ...[]byte) []byte {
	return slices.Concat(lit(0, 0), be16(len(rects)), slices.Concat(rects...))
}

// rawRect is a Raw rectangle of one colour, four bytes a pixel: R, G, B and
// an unused byte that the client must not mistake for alpha.
func rawRect(r rect, c [3]byte) []byte {
	return slices.Concat(rectHead(r, wireRaw), bytes.Repeat(lit(c[0], c[1], c[2], 0), r.w*r.h))
}

// zstream compresses ZRLE tiles the way a server does: one zlib stream for
// the whole connection, flushed at the end of every rectangle.
type zstream struct {
	buf bytes.Buffer
	w   *zlib.Writer
}

func newZStream() *zstream {
	z := &zstream{}
	z.w = zlib.NewWriter(&z.buf)

	return z
}

// payload returns the length and the compressed bytes of one ZRLE rectangle.
func (z *zstream) payload(t *testing.T, tiles []byte) []byte {
	t.Helper()

	z.buf.Reset()

	if _, err := z.w.Write(tiles); err != nil {
		t.Fatalf("compress: %v", err)
	}

	if err := z.w.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	return slices.Concat(be32n(z.buf.Len()), z.buf.Bytes())
}

// events collects what a Client reports to OnEvent.
type events struct {
	ch chan rfb.Event
}

func newEvents() *events { return &events{ch: make(chan rfb.Event, 1024)} }

// on is the OnEvent callback. It never blocks the Client; a test that lets
// more than a thousand events pile up loses the newest.
func (e *events) on(ev rfb.Event) {
	select {
	case e.ch <- ev:
	default:
	}
}

// drain forgets everything reported so far.
func (e *events) drain() {
	for {
		select {
		case <-e.ch:
		default:
			return
		}
	}
}

// awaitAll returns every event from now on up to and including the first one
// of type T that match accepts.
func awaitAll[T rfb.Event](t *testing.T, e *events, match func(T) bool) []rfb.Event {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	var seen []rfb.Event

	for {
		select {
		case ev := <-e.ch:
			seen = append(seen, ev)

			if typed, ok := ev.(T); ok && match(typed) {
				return seen
			}
		case <-ctx.Done():
			var zero T

			t.Fatalf("timed out waiting for a matching %T", zero)

			return nil
		}
	}
}

// await returns the first event of type T, from now on, that match accepts.
func await[T rfb.Event](t *testing.T, e *events, match func(T) bool) T {
	t.Helper()

	seen := awaitAll(t, e, match)
	last, _ := seen[len(seen)-1].(T)

	return last
}

func isBell(rfb.Bell) bool { return true }

// updateOf matches an Update that painted exactly these rectangles.
func updateOf(rects ...image.Rectangle) func(rfb.Update) bool {
	return func(u rfb.Update) bool { return slices.Equal(u.Rects, rects) }
}

// noiseImage gives every pixel its own colour, so a ZRLE encoder can only
// send it as raw tiles: 12 KiB a tile.
func noiseImage(w, h int, seed uint64) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))

	for y := range h {
		for x := range w {
			c := colour(mix(seed) + uint64(x)<<20 + uint64(y))
			copy(img.Pix[img.PixOffset(x, y):], []byte{c[0], c[1], c[2], 0xff})
		}
	}

	return img
}

// painted returns a copy of img with r filled with colour c.
func painted(img *image.RGBA, r image.Rectangle, c [3]byte) *image.RGBA {
	out := image.NewRGBA(img.Rect)
	copy(out.Pix, img.Pix)

	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			copy(out.Pix[out.PixOffset(x, y):], []byte{c[0], c[1], c[2], 0xff})
		}
	}

	return out
}
