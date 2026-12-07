package rfb_test

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"slices"
	"testing"

	"gosuda.org/dalbang/internal/out/rfb"
)

func cpixels(colours ...[3]byte) []byte {
	var b []byte
	for _, c := range colours {
		b = append(b, c[:]...)
	}

	return b
}

// tile is one ZRLE rectangle written out by hand from RFC 6143 section
// 7.7.6, with the colour that every pixel must end up with.
type tile struct {
	name string
	w, h int
	data []byte
	want func(x, y int) [3]byte
}

func tiles() []tile {
	a, b, c, d, e := [3]byte{1, 2, 3}, [3]byte{10, 20, 30}, [3]byte{100, 110, 120}, [3]byte{200, 210, 220}, [3]byte{7, 8, 9}
	palette5 := [][3]byte{a, b, c, d, e}
	steps255 := func(n int) []byte { return bytes.Repeat(lit(255), n) }
	firstTwoThenRest := func(x, y int) [3]byte {
		if y*2+x < 2 {
			return a
		}

		return b
	}
	firstThreeThenRest := func(x, y int) [3]byte {
		if y*2+x < 3 {
			return a
		}

		return b
	}

	return []tile{
		{"solid", 4, 3, slices.Concat(lit(1), b[:]), func(int, int) [3]byte { return b }},
		{"raw", 3, 2, slices.Concat(lit(0), cpixels(a, b, c, d, e, a)), func(x, y int) [3]byte {
			return [][3]byte{a, b, c, d, e, a}[y*3+x]
		}},
		{
			"packed palette of 2, 1 bit, rows padded", 10, 2,
			slices.Concat(lit(2), cpixels(a, b), lit(0xaa, 0x80, 0x55, 0x40)),
			func(x, y int) [3]byte { return [][3]byte{a, b}[(x+y+1)%2] },
		},
		{
			"packed palette of 3, 2 bits", 5, 2,
			slices.Concat(lit(3), cpixels(a, b, c), lit(0x19, 0x00, 0xa4, 0x80)),
			func(x, y int) [3]byte { return [][3]byte{a, b, c}[[][]int{{0, 1, 2, 1, 0}, {2, 2, 1, 0, 2}}[y][x]] },
		},
		{
			"packed palette of 5, 4 bits", 3, 2,
			slices.Concat(lit(5), cpixels(palette5...), lit(0x43, 0x20, 0x01, 0x20)),
			func(x, y int) [3]byte { return palette5[[][]int{{4, 3, 2}, {0, 1, 2}}[y][x]] },
		},
		{"plain rle", 2, 3, slices.Concat(lit(128), a[:], lit(1), b[:], lit(3)), firstTwoThenRest},
		{
			"plain rle, run of 4096 in 255-steps", 64, 64,
			slices.Concat(lit(128), a[:], steps255(16), lit(15)), func(int, int) [3]byte { return a },
		},
		{"palette rle", 2, 2, slices.Concat(lit(130), cpixels(a, b), lit(0x80, 2, 1)), firstThreeThenRest},
		{
			"palette rle, run of 1024 in 255-steps", 32, 32,
			slices.Concat(lit(130), cpixels(a, b), lit(0x81), steps255(4), lit(3)), func(int, int) [3]byte { return b },
		},
		{
			"four tiles, left to right then down", 70, 70,
			slices.Concat(lit(1), a[:], lit(1), b[:], lit(1), c[:], lit(1), d[:]),
			func(x, y int) [3]byte { return [][3]byte{a, b, c, d}[y/64*2+x/64] },
		},
	}
}

// TestDecode_zrleTile decodes each subencoding from hand-written bytes.
func TestDecode_zrleTile(t *testing.T) {
	for _, tc := range tiles() {
		t.Run(tc.name, func(t *testing.T) {
			dst := image.NewRGBA(image.Rect(0, 0, tc.w, tc.h))
			if err := rfb.DecodeZRLE(tc.data, dst, dst.Rect); err != nil {
				t.Fatalf("DecodeZRLE: %v", err)
			}

			for y := range tc.h {
				for x := range tc.w {
					rgb := tc.want(x, y)
					if got, want := dst.RGBAAt(x, y), (color.RGBA{R: rgb[0], G: rgb[1], B: rgb[2], A: 0xff}); got != want {
						t.Fatalf("pixel (%d, %d) is %v, want %v", x, y, got, want)
					}
				}
			}
		})
	}
}

// TestDecode_zrleTileErrors: data that RFC 6143 forbids, or that stops short,
// is an ErrProtocol error and not a panic or a silent misread.
func TestDecode_zrleTileErrors(t *testing.T) {
	a, b, c := [3]byte{1, 2, 3}, [3]byte{10, 20, 30}, [3]byte{100, 110, 120}
	cases := []struct {
		name string
		w, h int
		data []byte
	}{
		{"subencoding 17 is unused", 2, 2, lit(17)},
		{"subencoding 127 is unused", 2, 2, lit(127)},
		{"subencoding 129 is unused", 2, 2, lit(129)},
		{"packed index past the palette", 2, 1, slices.Concat(lit(3), cpixels(a, b, c), lit(0xc0))},
		{"palette rle index past the palette", 2, 1, slices.Concat(lit(130), cpixels(a, b), lit(2))},
		{"plain rle run past the tile", 2, 1, slices.Concat(lit(128), a[:], lit(2))},
		{"palette rle run past the tile", 2, 1, slices.Concat(lit(130), cpixels(a, b), lit(0x80, 5))},
		{"run length that never ends", 2, 1, slices.Concat(lit(128), a[:], bytes.Repeat(lit(255), 40))},
		{"raw tile cut short", 2, 1, slices.Concat(lit(0), a[:])},
		{"no data at all", 2, 2, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dst := image.NewRGBA(image.Rect(0, 0, tc.w, tc.h))
			if err := rfb.DecodeZRLE(tc.data, dst, dst.Rect); !errors.Is(err, rfb.ErrProtocol) {
				t.Errorf("error = %v, want ErrProtocol", err)
			}
		})
	}
}

func TestDecode_zrleRectOutsideImage(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 4, 4))

	err := rfb.DecodeZRLE(slices.Concat(lit(1), lit(1, 2, 3)), dst, image.Rect(0, 0, 5, 5))
	if !errors.Is(err, rfb.ErrProtocol) {
		t.Errorf("error = %v, want ErrProtocol", err)
	}
}

// sentinel marks the pixels around a rectangle that the decoder must not touch.
func sentinel() color.RGBA { return color.RGBA{R: 9, G: 8, B: 7, A: 6} }

// bordered returns an image with room for a 3-pixel border around r, filled
// with the sentinel.
func bordered(r image.Rectangle) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, r.Max.X+3, r.Max.Y+3))
	for y := range dst.Rect.Dy() {
		for x := range dst.Rect.Dx() {
			dst.SetRGBA(x, y, sentinel())
		}
	}

	return dst
}

// checkContained fails unless the decoder left the border alone and, if it
// succeeded, made every pixel of r opaque.
func checkContained(t *testing.T, dst *image.RGBA, r image.Rectangle, succeeded bool) {
	t.Helper()

	for y := range dst.Rect.Dy() {
		for x := range dst.Rect.Dx() {
			got := dst.RGBAAt(x, y)

			switch {
			case !image.Pt(x, y).In(r) && got != sentinel():
				t.Fatalf("pixel (%d, %d) outside %v changed to %v", x, y, r, got)
			case succeeded && image.Pt(x, y).In(r) && got.A != 0xff:
				t.Fatalf("pixel (%d, %d) inside %v is not opaque: %v", x, y, r, got)
			}
		}
	}
}

func TestDecode_zrleStaysInsideRect(t *testing.T) {
	r := image.Rect(3, 3, 73, 73)
	dst := bordered(r)

	data := slices.Concat(lit(1, 1, 2, 3), lit(1, 4, 5, 6), lit(1, 7, 8, 9), lit(1, 10, 11, 12))
	if err := rfb.DecodeZRLE(data, dst, r); err != nil {
		t.Fatalf("DecodeZRLE: %v", err)
	}

	checkContained(t, dst, r, true)
}

// FuzzDecode_zrleTile feeds arbitrary bytes to the tile decoder. Whatever the
// data, it must not panic, must not write outside the rectangle, must make
// every pixel it paints opaque, and must fail only with ErrProtocol. The first
// two bytes choose the rectangle size.
func FuzzDecode_zrleTile(f *testing.F) {
	for _, tc := range tiles() {
		f.Add(slices.Concat(lit(byte(tc.w-1), byte(tc.h-1)), tc.data))
	}

	f.Add(lit(0, 0))
	f.Add(lit(139, 139, 128, 1, 2, 3, 255, 255, 255))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 2 {
			return
		}

		r := image.Rect(3, 3, 3+1+int(data[0])%140, 3+1+int(data[1])%140)
		dst := bordered(r)

		err := rfb.DecodeZRLE(data[2:], dst, r)
		if err != nil && !errors.Is(err, rfb.ErrProtocol) {
			t.Fatalf("error %v is not ErrProtocol", err)
		}

		checkContained(t, dst, r, err == nil)
	})
}
