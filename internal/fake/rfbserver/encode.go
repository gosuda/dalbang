package rfbserver

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"image"
	"slices"
)

const tileSize = 64

// rawRect is the Raw encoding of r: every pixel in the client's format.
func rawRect(pf pixelFormat, img *image.RGBA, r image.Rectangle) []byte {
	out := make([]byte, 0, r.Dx()*r.Dy()*4)

	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			p := pf.pixel(rgbAt(img, x, y))
			out = append(out, p[:]...)
		}
	}

	return out
}

// zrleEncoder keeps the one zlib stream of a connection. Each rectangle ends
// with a sync flush, so the client can decode it before the next arrives.
type zrleEncoder struct {
	out bytes.Buffer
	zw  *zlib.Writer
}

func newZRLEEncoder() *zrleEncoder {
	z := &zrleEncoder{}
	z.zw = zlib.NewWriter(&z.out)

	return z
}

// rect returns the ZRLE payload of r: a length, then the compressed tiles.
// The fake uses only the raw, solid and packed-palette subencodings; the
// run-length ones are for the client's tests to inject.
func (z *zrleEncoder) rect(pf pixelFormat, img *image.RGBA, r image.Rectangle) ([]byte, error) {
	var tiles []byte

	for y := r.Min.Y; y < r.Max.Y; y += tileSize {
		for x := r.Min.X; x < r.Max.X; x += tileSize {
			tile := image.Rect(x, y, min(x+tileSize, r.Max.X), min(y+tileSize, r.Max.Y))
			tiles = append(tiles, encodeTile(pf, img, tile)...)
		}
	}

	z.out.Reset()

	if _, err := z.zw.Write(tiles); err != nil {
		return nil, err
	}

	if err := z.zw.Flush(); err != nil {
		return nil, err
	}

	// A picture of at most 1<<25 pixels compresses to far below the 4 GiB
	// that a length field holds, so the clamp never bites.
	n := z.out.Len()
	payload := binary.BigEndian.AppendUint32(make([]byte, 0, 4+n), u32(n))

	return append(payload, z.out.Bytes()...), nil
}

// encodeTile picks the smallest of solid, packed palette and raw for a tile.
func encodeTile(pf pixelFormat, img *image.RGBA, t image.Rectangle) []byte {
	palette := paletteOf(img, t)

	switch {
	case len(palette) == 1:
		return append([]byte{1}, pf.cpixel(palette[0][0], palette[0][1], palette[0][2])...)
	case len(palette) <= 16:
		return packedTile(pf, img, t, palette)
	default:
		return rawTile(pf, img, t)
	}
}

// paletteOf lists the distinct colours of t in order of appearance, giving up
// past 17, which no palette subencoding can hold.
func paletteOf(img *image.RGBA, t image.Rectangle) [][3]byte {
	var palette [][3]byte

	for y := t.Min.Y; y < t.Max.Y; y++ {
		for x := t.Min.X; x < t.Max.X; x++ {
			r, g, b := rgbAt(img, x, y)
			if c := [3]byte{r, g, b}; !slices.Contains(palette, c) {
				palette = append(palette, c)
			}

			if len(palette) > 16 {
				return palette
			}
		}
	}

	return palette
}

func rawTile(pf pixelFormat, img *image.RGBA, t image.Rectangle) []byte {
	out := []byte{0}

	for y := t.Min.Y; y < t.Max.Y; y++ {
		for x := t.Min.X; x < t.Max.X; x++ {
			out = append(out, pf.cpixel(rgbAt(img, x, y))...)
		}
	}

	return out
}

// packedTile writes the palette, then the index of every pixel in 1, 2 or 4
// bits, most significant first, each row padded to a byte.
func packedTile(pf pixelFormat, img *image.RGBA, t image.Rectangle, palette [][3]byte) []byte {
	out := []byte{byte(len(palette) & 0xff)}
	for _, c := range palette {
		out = append(out, pf.cpixel(c[0], c[1], c[2])...)
	}

	width := 4
	if len(palette) == 2 {
		width = 1
	} else if len(palette) <= 4 {
		width = 2
	}

	for y := t.Min.Y; y < t.Max.Y; y++ {
		var row []byte

		for x := t.Min.X; x < t.Max.X; x++ {
			r, g, b := rgbAt(img, x, y)
			row = appendBits(row, (x-t.Min.X)*width, slices.Index(palette, [3]byte{r, g, b}), width)
		}

		out = append(out, row...)
	}

	return out
}

// appendBits stores value in width bits at bit offset at of a row, growing
// the row by a byte when the offset starts one.
func appendBits(row []byte, at, value, width int) []byte {
	if at%8 == 0 {
		row = append(row, 0)
	}

	row[at/8] |= byte(value << (8 - width - at%8) & 0xff)

	return row
}
