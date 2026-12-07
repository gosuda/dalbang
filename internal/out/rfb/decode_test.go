package rfb_test

import (
	"image"
	"image/draw"
	"testing"

	"gosuda.org/dalbang/internal/fake/rfbserver"
	"gosuda.org/dalbang/internal/out/rfb"
)

func TestClient_decodesFrame(t *testing.T) {
	for _, encodings := range [][]rfb.Encoding{
		{rfb.EncRaw},
		{rfb.EncZRLE, rfb.EncRaw},
		nil,
	} {
		t.Run(describe(encodings), func(t *testing.T) {
			want := testImage(150, 100)
			c, _ := pair(t, rfbserver.Config{Image: want}, rfb.Config{Encodings: encodings})

			samePixels(t, settle(t, c), want)
		})
	}
}

// TestClient_zrleStreamAcrossRects sends several ZRLE rectangles of more than
// 64 KiB each through the connection's one zlib stream: the stream state and
// the reader on top of it must carry over from one rectangle to the next.
func TestClient_zrleStreamAcrossRects(t *testing.T) {
	first, second := noiseImage(192, 128, 1), noiseImage(192, 128, 2)
	third := painted(second, image.Rect(10, 10, 40, 30), [3]byte{255, 0, 255})

	c, srv := pair(t, rfbserver.Config{Image: first}, rfb.Config{Encodings: []rfb.Encoding{rfb.EncZRLE, rfb.EncRaw}})
	samePixels(t, settle(t, c), first)

	for _, next := range []*image.RGBA{second, third} {
		if err := srv.SetImage(next); err != nil {
			t.Fatalf("SetImage: %v", err)
		}

		samePixels(t, settle(t, c), next)
	}
}

type move struct {
	name string
	src  image.Rectangle
	dst  image.Point
}

// moves cover every direction in which source and destination can overlap, the
// cases a naive row-by-row copy gets wrong.
func moves() []move {
	return []move{
		{"down, overlapping", image.Rect(10, 10, 110, 60), image.Pt(10, 30)},
		{"up, overlapping", image.Rect(10, 30, 110, 80), image.Pt(10, 10)},
		{"right, overlapping", image.Rect(10, 10, 100, 60), image.Pt(30, 10)},
		{"left, overlapping", image.Rect(30, 10, 120, 60), image.Pt(10, 10)},
		{"down and right, overlapping", image.Rect(5, 5, 95, 75), image.Pt(25, 15)},
		{"up and left, overlapping", image.Rect(25, 15, 115, 85), image.Pt(5, 5)},
		{"disjoint", image.Rect(0, 0, 40, 40), image.Pt(100, 50)},
	}
}

func TestClient_copyRect(t *testing.T) {
	for _, m := range moves() {
		t.Run(m.name, func(t *testing.T) {
			before := testImage(150, 100)
			events := newEvents()
			c, srv := pair(t, rfbserver.Config{Image: before}, rfb.Config{OnEvent: events.on})
			settle(t, c)
			events.drain()

			to := image.Rectangle{Min: m.dst, Max: m.dst.Add(m.src.Size())}
			if err := srv.CopyRect(m.src, m.dst); err != nil {
				t.Fatalf("CopyRect: %v", err)
			}

			// No Settle here: it would refresh the whole frame and hide a bad copy.
			await(t, events, updateOf(to))

			// The oracle copies from the untouched picture onto a clean one, so row
			// order cannot matter to it.
			want := painted(before, image.Rectangle{}, [3]byte{})
			draw.Draw(want, to, before, m.src.Min, draw.Src)

			samePixels(t, c.Snapshot(), want)
		})
	}
}

func TestClient_resize(t *testing.T) {
	for _, announce := range []rfb.Encoding{rfb.EncDesktopSize, rfb.EncExtendedDesktopSize} {
		t.Run(describe([]rfb.Encoding{announce}), func(t *testing.T) {
			events := newEvents()
			first := testImage(100, 80)
			c, srv := pair(t, rfbserver.Config{Image: first},
				rfb.Config{Encodings: []rfb.Encoding{rfb.EncZRLE, rfb.EncRaw, announce}, OnEvent: events.on})
			samePixels(t, settle(t, c), first)

			for _, size := range []image.Point{{X: 140, Y: 90}, {X: 60, Y: 50}} {
				next := testImage(size.X, size.Y)
				if err := srv.SetImage(next); err != nil {
					t.Fatalf("SetImage: %v", err)
				}

				await(t, events, func(r rfb.Resize) bool { return r.Width == size.X && r.Height == size.Y })
				samePixels(t, settle(t, c), next)
			}
		})
	}
}

// TestClient_reportsDirtyRects: the Update event names the rectangles the
// server sent, and nothing else, so a viewer can repaint just those.
func TestClient_reportsDirtyRects(t *testing.T) {
	base := testImage(150, 100)
	events := newEvents()
	c, srv := pair(t, rfbserver.Config{Image: base}, rfb.Config{OnEvent: events.on})
	settle(t, c)
	events.drain()

	dirty := image.Rect(20, 10, 45, 35)
	if err := srv.SetImage(painted(base, dirty, [3]byte{255, 0, 255})); err != nil {
		t.Fatalf("SetImage: %v", err)
	}

	await(t, events, updateOf(dirty))
}
