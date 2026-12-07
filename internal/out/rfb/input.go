package rfb

import (
	"encoding/binary"
	"fmt"
	"math"
)

const maxCutText = 1 << 20

// Key presses (down) or releases the key with the X11 keysym.
func (c *Client) Key(keysym uint32, down bool) error {
	b := []byte{clientKeyEvent, 0, 0, 0}
	if down {
		b[1] = 1
	}

	return c.send(binary.BigEndian.AppendUint32(b, keysym))
}

// Pointer moves the pointer to (x, y) in desktop pixels with the buttons in
// the mask held, a bit set of the Button constants. Coordinates outside
// 0..65535 cannot be sent and are an error; the server clips the rest to its
// screen.
func (c *Client) Pointer(buttons uint8, x, y int) error {
	if x < 0 || y < 0 || x > math.MaxUint16 || y > math.MaxUint16 {
		return fmt.Errorf("rfb: pointer position (%d, %d) outside 0..%d", x, y, math.MaxUint16)
	}

	b := []byte{clientPointerEvent, buttons}
	b = binary.BigEndian.AppendUint16(b, u16(x))

	return c.send(binary.BigEndian.AppendUint16(b, u16(y)))
}

// ClientCutText gives the remote desktop's clipboard this text. The protocol
// carries ISO 8859-1 only, so a rune above U+00FF makes it fail with
// ErrNotLatin1 instead of arriving as something else.
func (c *Client) ClientCutText(text string) error {
	data := make([]byte, 0, len(text))

	for _, r := range text {
		if r > 0xff {
			return fmt.Errorf("%w: %q", ErrNotLatin1, r)
		}

		data = append(data, byte(r&0xff))
	}

	n := len(data)
	if n > maxCutText {
		return fmt.Errorf("rfb: cut text of %d bytes, limit %d", n, maxCutText)
	}

	b := binary.BigEndian.AppendUint32([]byte{clientCutText, 0, 0, 0}, uint32(n))

	return c.send(append(b, data...))
}
