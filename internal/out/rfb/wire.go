package rfb

import (
	"encoding/binary"
	"image"
	"math"
)

// Message types of RFC 6143: what the client sends (section 7.5) and what the
// server sends (section 7.6).
const (
	clientSetPixelFormat byte = 0
	clientSetEncodings   byte = 2
	clientUpdateRequest  byte = 3
	clientKeyEvent       byte = 4
	clientPointerEvent   byte = 5
	clientCutText        byte = 6

	serverFramebufferUpdate   byte = 0
	serverSetColourMapEntries byte = 1
	serverBell                byte = 2
	serverCutText             byte = 3
)

const maxEncodings = 1 << 8

// pixelFormatMessage is SetPixelFormat for 32 bits per pixel, depth 24,
// little-endian true colour with 8-bit channels and red lowest, so a Raw pixel
// arrives as R, G, B, unused: the byte order of image.RGBA.
func pixelFormatMessage() []byte {
	return []byte{
		clientSetPixelFormat, 0, 0, 0, // message type, padding
		32, 24, 0, 1, // bits per pixel, depth, big-endian, true colour
		0, 255, 0, 255, 0, 255, // red, green, blue maximum
		0, 8, 16, // red, green, blue shift
		0, 0, 0, // padding
	}
}

func appendEncodings(b []byte, encodings []Encoding) []byte {
	b = append(b, clientSetEncodings, 0)
	b = binary.BigEndian.AppendUint16(b, u16(len(encodings)))

	for _, e := range encodings {
		b = binary.BigEndian.AppendUint32(b, e.wire())
	}

	return b
}

// appendUpdateRequest adds a FramebufferUpdateRequest for r.
func appendUpdateRequest(b []byte, incremental bool, r image.Rectangle) []byte {
	flag := byte(0)
	if incremental {
		flag = 1
	}

	b = append(b, clientUpdateRequest, flag)
	b = binary.BigEndian.AppendUint16(b, u16(r.Min.X))
	b = binary.BigEndian.AppendUint16(b, u16(r.Min.Y))
	b = binary.BigEndian.AppendUint16(b, u16(r.Dx()))

	return binary.BigEndian.AppendUint16(b, u16(r.Dy()))
}

// wire is the two's complement the encoding travels as.
func (e Encoding) wire() uint32 {
	return uint32(int64(e) & math.MaxUint32)
}

// u16 clamps n into the range of a protocol coordinate.
func u16(n int) uint16 {
	return uint16(min(max(n, 0), math.MaxUint16))
}
