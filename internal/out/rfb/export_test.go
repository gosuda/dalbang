package rfb

import (
	"bytes"
	"image"
)

// DecodeZRLE runs the ZRLE tile decoder on data, so the external tests and
// the fuzz target can reach it without going through a connection.
func DecodeZRLE(data []byte, dst *image.RGBA, r image.Rectangle) error {
	return decodeZRLE(bytes.NewReader(data), dst, r)
}
