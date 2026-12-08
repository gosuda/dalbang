package rfb_test

import (
	"errors"
	"image"
	"image/color"
	"slices"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/fake/rfbserver"
	"gosuda.org/dalbang/internal/out/rfb"
)

// injected connects a Client to a fake server that shows picture and lets the
// test put hand-built bytes on the wire. The client lists Raw first, so the
// server never starts a ZRLE stream of its own.
func injected(t *testing.T, picture *image.RGBA) (*rfb.Client, *rfbserver.Server, *events) {
	t.Helper()

	ev := newEvents()
	c, srv := pair(t, rfbserver.Config{Image: picture},
		rfb.Config{Encodings: []rfb.Encoding{rfb.EncRaw, rfb.EncZRLE, rfb.EncCursor, rfb.EncLastRect}, OnEvent: ev.on})
	settle(t, c)
	ev.drain()

	return c, srv, ev
}

// requireRunning fails the test if the client stopped: an injected message
// that was meant to be understood must not have put the stream out of step.
func requireRunning(t *testing.T, c *rfb.Client) {
	t.Helper()

	if err := c.Err(); err != nil {
		t.Errorf("client stopped: %v", err)
	}
}

// TestClient_lastRect: an update that announces 0xFFFF rectangles ends at the
// LastRect pseudo-rectangle, and the message after it parses.
func TestClient_lastRect(t *testing.T) {
	c, srv, ev := injected(t, testImage(8, 8))
	green := [3]byte{0, 255, 0}

	srv.Inject(slices.Concat(lit(0, 0, 0xff, 0xff), rawRect(rect{2, 3, 1, 1}, green), rectHead(rect{0, 0, 0, 0}, wireLastRect), lit(2)))

	await(t, ev, updateOf(image.Rect(2, 3, 3, 4)))
	await(t, ev, isBell)

	if got, want := c.Snapshot().RGBAAt(2, 3), (color.RGBA{G: 255, A: 255}); got != want {
		t.Errorf("pixel (2, 3) is %v, want %v: the unused byte of a Raw pixel must not become alpha", got, want)
	}

	requireRunning(t, c)
}

// TestClient_zrleRunLengths sends the run-length subencodings, which the fake
// server never produces but a real one sends all the time, through the real
// path: length prefix, one zlib stream over two rectangles, then the tiles.
func TestClient_zrleRunLengths(t *testing.T) {
	base := testImage(100, 20)
	c, srv, ev := injected(t, base)
	red, blue, white := [3]byte{255, 0, 0}, [3]byte{0, 0, 255}, [3]byte{255, 255, 255}
	z := newZStream()

	// 70x4: a 64x4 plain-RLE tile, one run of 256, then a 6x4 palette-RLE tile
	// with 10 red, 13 blue and 1 red pixel.
	first := slices.Concat(lit(128), red[:], lit(255, 0), lit(130), cpixels(red, blue), lit(0x80, 9, 0x81, 12, 0))
	// 64x2: one plain-RLE run of 128.
	second := slices.Concat(lit(128), white[:], lit(127))

	srv.Inject(fbUpdate(rectData(rect{0, 0, 70, 4}, wireZRLE, z.payload(t, first))))
	srv.Inject(fbUpdate(rectData(rect{0, 10, 64, 2}, wireZRLE, z.payload(t, second))))

	await(t, ev, updateOf(image.Rect(0, 0, 70, 4)))
	await(t, ev, updateOf(image.Rect(0, 10, 64, 12)))

	want := painted(painted(base, image.Rect(0, 0, 64, 4), red), image.Rect(0, 10, 64, 12), white)

	for i := range 24 {
		colourOfRun := blue
		if i < 10 || i == 23 {
			colourOfRun = red
		}

		want = painted(want, image.Rect(64+i%6, i/6, 65+i%6, i/6+1), colourOfRun)
	}

	samePixels(t, c.Snapshot(), want)
	requireRunning(t, c)
}

type malformed struct {
	name string
	wire []byte
	text string
}

func malformedUpdates(t *testing.T) []malformed {
	t.Helper()

	red := [3]byte{255, 0, 0}
	solid := slices.Concat(lit(1), red[:])
	cutShort := slices.Concat(lit(0), red[:])

	return []malformed{
		{"unknown encoding", fbUpdate(rectData(rect{0, 0, 1, 1}, wireUnknown, lit(1, 2, 3, 4))), "unknown encoding 99"},
		{"raw rectangle outside the desktop", fbUpdate(rawRect(rect{6, 6, 4, 4}, red)), "outside"},
		{"copy source outside the desktop", fbUpdate(rectData(rect{0, 0, 4, 4}, wireCopyRect, be16(6), be16(6))), "CopyRect source"},
		// An empty rectangle off the desktop paints nothing, but its rows
		// still start past the end of the frame.
		{"raw rectangle of no width below the desktop", fbUpdate(rectData(rect{0, 60000, 0, 5}, wireRaw)), "outside"},
		{"raw rectangle of no height right of the desktop", fbUpdate(rectData(rect{60000, 0, 5, 0}, wireRaw)), "outside"},
		{"copy of no width below the desktop", fbUpdate(rectData(rect{0, 60000, 0, 5}, wireCopyRect, be16(0), be16(0))), "outside"},
		{"copy of no width from below the desktop", fbUpdate(rectData(rect{0, 0, 0, 5}, wireCopyRect, be16(0), be16(60000))), "CopyRect source"},
		{"zrle rectangle of no width below the desktop", fbUpdate(rectData(rect{0, 60000, 0, 5}, wireZRLE, be32(0))), "outside"},
		{"zrle payload too large for the rectangle", fbUpdate(rectData(rect{0, 0, 2, 2}, wireZRLE, be32(0xffffffff))), "ZRLE data of"},
		{"zrle with a bad zlib header", fbUpdate(rectData(rect{0, 0, 2, 2}, wireZRLE, be32(4), lit(0, 0, 0, 0))), "zlib header"},
		{"zrle bytes left over", fbUpdate(rectData(rect{0, 0, 2, 2}, wireZRLE, newZStream().payload(t, slices.Concat(solid, lit(7, 7, 7))))), "unused"},
		{"zrle tile cut short", fbUpdate(rectData(rect{0, 0, 2, 2}, wireZRLE, newZStream().payload(t, cutShort))), "ZRLE data"},
		{"cursor larger than the limit", fbUpdate(rectData(rect{0, 0, 2000, 2000}, wireCursor)), "cursor of"},
		{"cut text larger than the limit", slices.Concat(lit(3, 0, 0, 0), be32(0xffffffff)), "cut text"},
		{"unknown server message", lit(99), "message type 99"},
		{"resize to nothing", fbUpdate(rectData(rect{0, 0, 0, 0}, wireDesktopSize)), "desktop of 0x0"},
		{"resize past the limit", fbUpdate(rectData(rect{0, 0, 65535, 65535}, wireDesktopSize)), "desktop of"},
	}
}

// TestClient_malformedUpdates: what RFC 6143 forbids stops the client with
// ErrProtocol and closes the stream; it must not panic or read on.
func TestClient_malformedUpdates(t *testing.T) {
	for _, m := range malformedUpdates(t) {
		t.Run(m.name, func(t *testing.T) {
			c, srv, _ := injected(t, testImage(8, 8))
			srv.Inject(m.wire)
			wait(t, c.Done(), "the client to stop")

			err := c.Err()
			if !errors.Is(err, rfb.ErrProtocol) {
				t.Errorf("Err() = %v, want ErrProtocol", err)
			}

			if !strings.Contains(err.Error(), m.text) {
				t.Errorf("Err() = %q, want it to mention %q", err, m.text)
			}
		})
	}
}

func TestClient_cursor(t *testing.T) {
	base := testImage(8, 8)
	c, srv, ev := injected(t, base)

	// 3x2 pixels with the hotspot at (2, 1); the mask keeps pixels 0, 2 and 4.
	colours := [][3]byte{{1, 2, 3}, {4, 5, 6}, {7, 8, 9}, {10, 11, 12}, {13, 14, 15}, {16, 17, 18}}

	var pixels []byte
	for _, p := range colours {
		pixels = append(pixels, p[0], p[1], p[2], 0)
	}

	srv.Inject(fbUpdate(rectData(rect{2, 1, 3, 2}, wireCursor, pixels, lit(0b10100000, 0b01000000))))

	got := await(t, ev, func(rfb.Cursor) bool { return true })
	want := image.NewRGBA(image.Rect(0, 0, 3, 2))
	want.SetRGBA(0, 0, color.RGBA{R: 1, G: 2, B: 3, A: 255})
	want.SetRGBA(2, 0, color.RGBA{R: 7, G: 8, B: 9, A: 255})
	want.SetRGBA(1, 1, color.RGBA{R: 13, G: 14, B: 15, A: 255})

	if got.Hotspot != image.Pt(2, 1) {
		t.Errorf("hotspot = %v, want (2,1)", got.Hotspot)
	}

	samePixels(t, got.Image, want)

	if now := c.Cursor(); now.Hotspot != got.Hotspot || now.Image != got.Image {
		t.Errorf("Cursor() = %v, want the one reported", now)
	}

	samePixels(t, c.Snapshot(), base) // the cursor is never part of the frame
	requireRunning(t, c)
}

func TestClient_hiddenCursor(t *testing.T) {
	c, srv, ev := injected(t, testImage(8, 8))

	srv.Inject(fbUpdate(rectData(rect{0, 0, 0, 0}, wireCursor)))

	got := await(t, ev, func(rfb.Cursor) bool { return true })
	if !got.Image.Rect.Empty() {
		t.Errorf("hidden cursor has bounds %v, want empty", got.Image.Rect)
	}

	requireRunning(t, c)
}

// TestClient_serverMessages: Bell, ServerCutText and SetColourMapEntries are
// understood, and a Bell after the colour map shows the stream stayed in step.
func TestClient_serverMessages(t *testing.T) {
	c, srv, ev := injected(t, testImage(8, 8))

	srv.Inject(lit(2))
	await(t, ev, isBell)

	srv.Inject(slices.Concat(lit(3, 0, 0, 0), be32(4), []byte("caf\xe9")))

	if got := await(t, ev, func(rfb.ServerCutText) bool { return true }); got.Text != "café" {
		t.Errorf("cut text = %q, want %q (ISO 8859-1 as UTF-8)", got.Text, "café")
	}

	srv.Inject(slices.Concat(lit(1, 0), be16(0), be16(2), make([]byte, 12), lit(2)))
	await(t, ev, isBell)
	requireRunning(t, c)
}

// TestClient_extendedDesktopSizeIgnored: an ExtendedDesktopSize that answers a
// refused request (a status in y), or that repeats the current size, resizes
// nothing.
func TestClient_extendedDesktopSizeIgnored(t *testing.T) {
	base := testImage(8, 8)
	c, srv, ev := injected(t, base)
	layout := slices.Concat(lit(1, 0, 0, 0), make([]byte, 16))

	srv.Inject(slices.Concat(fbUpdate(rectData(rect{1, 3, 500, 400}, wireExtendedDesktopSize, layout)), lit(2)))
	srv.Inject(slices.Concat(fbUpdate(rectData(rect{0, 0, 8, 8}, wireExtendedDesktopSize, layout)), lit(2)))

	seen := awaitAll(t, ev, isBell)
	seen = append(seen, awaitAll(t, ev, isBell)...)

	for _, e := range seen {
		if r, ok := e.(rfb.Resize); ok {
			t.Errorf("the client resized to %dx%d", r.Width, r.Height)
		}
	}

	samePixels(t, c.Snapshot(), base)
	requireRunning(t, c)
}
