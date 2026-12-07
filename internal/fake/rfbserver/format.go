package rfbserver

import (
	"encoding/binary"
	"fmt"
	"image"
)

// pixelFormat is the part of a client's PIXEL_FORMAT the server honors: 32
// bits per pixel, true colour, 8-bit channels, any channel position and byte
// order. Anything else is refused, the way a server that cannot convert would.
type pixelFormat struct {
	big   bool
	shift [3]uint8 // red, green, blue
}

// serverFormat is what the server announces in ServerInit: blue lowest, the
// layout most servers have natively.
func serverFormat() []byte {
	return []byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0}
}

func parsePixelFormat(b []byte) (pixelFormat, error) {
	if len(b) != 16 || b[0] != 32 || b[3] != 1 {
		return pixelFormat{}, fmt.Errorf("rfbserver: unsupported pixel format % x", b)
	}

	for i := 4; i <= 8; i += 2 {
		if binary.BigEndian.Uint16(b[i:]) != 255 {
			return pixelFormat{}, fmt.Errorf("rfbserver: unsupported channel maximum in % x", b)
		}
	}

	pf := pixelFormat{big: b[2] != 0, shift: [3]uint8{b[10], b[11], b[12]}}
	for _, s := range pf.shift {
		if s > 24 {
			return pixelFormat{}, fmt.Errorf("rfbserver: channel shift %d does not fit 32 bits", s)
		}
	}

	return pf, nil
}

// pixel is the 4 bytes of the pixel as they travel.
func (pf pixelFormat) pixel(r, g, b byte) [4]byte {
	v := uint32(r)<<pf.shift[0] | uint32(g)<<pf.shift[1] | uint32(b)<<pf.shift[2]

	var p [4]byte
	if pf.big {
		binary.BigEndian.PutUint32(p[:], v)
	} else {
		binary.LittleEndian.PutUint32(p[:], v)
	}

	return p
}

// cpixel is the compressed pixel of ZRLE (RFC 6143 section 7.7.6): when the
// significant bits fit the low or the high three bytes, the unused byte is
// left out.
func (pf pixelFormat) cpixel(r, g, b byte) []byte {
	p := pf.pixel(r, g, b)
	most := uint32(0xff)<<pf.shift[0] | uint32(0xff)<<pf.shift[1] | uint32(0xff)<<pf.shift[2]
	low, high := most < 1<<24, most&0xff == 0

	switch {
	case low && !pf.big, high && pf.big:
		return p[:3]
	case low && pf.big, high && !pf.big:
		return p[1:]
	default:
		return p[:]
	}
}

// rgbAt is the colour of the pixel at (x, y).
func rgbAt(img *image.RGBA, x, y int) (r, g, b byte) {
	p := img.Pix[img.PixOffset(x, y):][:3]

	return p[0], p[1], p[2]
}
