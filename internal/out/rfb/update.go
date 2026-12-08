package rfb

import (
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"strings"
)

const (
	maxCursor = 1 << 10
	// zrleSlack is what a ZRLE payload may exceed four bytes a pixel by: tile
	// headers, palettes and the zlib framing.
	zrleSlack = 1 << 16
)

// update gathers what one FramebufferUpdate did.
type update struct {
	rects   []image.Rectangle
	resized bool
}

// rectHeader is the header of one rectangle. For a pseudo-encoding x and y
// mean something else than a position.
type rectHeader struct {
	x, y, w, h int
	enc        Encoding
}

func (h rectHeader) rect() image.Rectangle {
	return image.Rect(h.x, h.y, h.x+h.w, h.y+h.h)
}

// readUpdate handles one FramebufferUpdate: it paints every rectangle, then
// asks for the next change (RFB is pull-based, the server only answers
// requests) and reports what changed.
func (c *Client) readUpdate() error {
	var b [3]byte
	if _, err := io.ReadFull(c.br, b[:]); err != nil {
		return err
	}

	c.touch(true)

	var up update

	for range binary.BigEndian.Uint16(b[1:]) {
		last, err := c.readRect(&up)
		if err != nil {
			return err
		}

		if last {
			break
		}
	}

	return c.finishUpdate(up)
}

// finishUpdate requests the next update, incremental unless the desktop was
// resized: a resize discards the picture, so only a full refresh refills it.
func (c *Client) finishUpdate(up update) error {
	if err := c.send(appendUpdateRequest(nil, !up.resized, c.fb.bounds())); err != nil {
		return err
	}

	c.touch(false)

	if len(up.rects) > 0 {
		c.emit(Update{Rects: up.rects})
	}

	return nil
}

func (c *Client) readRect(up *update) (last bool, err error) {
	h, err := c.readRectHeader()
	if err != nil {
		return false, err
	}

	switch h.enc {
	case EncLastRect:
		return true, nil
	case EncDesktopSize:
		err = c.desktopSize(up, h)
	case EncExtendedDesktopSize:
		err = c.extendedDesktopSize(up, h)
	case EncCursor:
		err = c.cursorShape(h)
	default:
		err = c.pixels(up, h)
	}

	return false, err
}

func (c *Client) readRectHeader() (rectHeader, error) {
	var b [12]byte
	if _, err := io.ReadFull(c.br, b[:]); err != nil {
		return rectHeader{}, err
	}

	var enc int32
	if _, err := binary.Decode(b[8:], binary.BigEndian, &enc); err != nil {
		return rectHeader{}, err
	}

	return rectHeader{
		x:   int(binary.BigEndian.Uint16(b[0:])),
		y:   int(binary.BigEndian.Uint16(b[2:])),
		w:   int(binary.BigEndian.Uint16(b[4:])),
		h:   int(binary.BigEndian.Uint16(b[6:])),
		enc: Encoding(enc),
	}, nil
}

// pixels decodes a rectangle that carries picture data.
func (c *Client) pixels(up *update, h rectHeader) error {
	r := h.rect()
	if bounds := c.fb.bounds(); !fits(r, bounds) {
		return fmt.Errorf("%w: rectangle %v outside the %v desktop", ErrProtocol, r, bounds)
	}

	var err error

	switch h.enc {
	case EncRaw:
		err = c.rawRect(r)
	case EncCopyRect:
		err = c.copyRect(r)
	case EncZRLE:
		err = c.zrleRect(r)
	default:
		// The length of its data is unknown, so the stream cannot go on.
		err = fmt.Errorf("%w: unknown encoding %d", ErrProtocol, int32(h.enc))
	}

	if err == nil && !r.Empty() {
		up.rects = append(up.rects, r)
	}

	return err
}

// fits reports whether every corner of r lies inside bounds. It is not
// image.Rectangle.In, which holds for an empty rectangle wherever it sits, so a
// zero-width rectangle far below the desktop would pass and then paint rows
// past the end of the frame.
func fits(r, bounds image.Rectangle) bool {
	return r.Min.X >= bounds.Min.X && r.Min.Y >= bounds.Min.Y && r.Max.X <= bounds.Max.X && r.Max.Y <= bounds.Max.Y
}

func (c *Client) rawRect(r image.Rectangle) error {
	data, err := c.readScratch(r.Dx() * r.Dy() * 4)
	if err != nil {
		return err
	}

	return c.fb.paint(func(img *image.RGBA) error {
		blitRaw(img, r, data)

		return nil
	})
}

func (c *Client) copyRect(r image.Rectangle) error {
	var b [4]byte
	if _, err := io.ReadFull(c.br, b[:]); err != nil {
		return err
	}

	from := image.Pt(int(binary.BigEndian.Uint16(b[0:])), int(binary.BigEndian.Uint16(b[2:])))

	return c.fb.paint(func(img *image.RGBA) error {
		if source := r.Sub(r.Min).Add(from); !fits(source, img.Rect) {
			return fmt.Errorf("%w: CopyRect source %v outside the %v desktop", ErrProtocol, source, img.Rect)
		}

		copyWithin(img, r, from)

		return nil
	})
}

func (c *Client) zrleRect(r image.Rectangle) error {
	n, err := c.readU32()
	if err != nil {
		return err
	}

	if limit := 4*r.Dx()*r.Dy() + zrleSlack; int64(n) > int64(limit) {
		return fmt.Errorf("%w: ZRLE data of %d bytes for a %v rectangle", ErrProtocol, n, r)
	}

	payload, err := c.readScratch(int(n))
	if err != nil {
		return err
	}

	tiles, err := c.zrle.open(payload)
	if err != nil {
		return err
	}

	err = c.fb.paint(func(img *image.RGBA) error { return decodeZRLE(tiles, img, r) })
	if err != nil {
		return err
	}

	return c.zrle.finish()
}

func (c *Client) desktopSize(up *update, h rectHeader) error {
	if err := c.fb.reset(h.w, h.h); err != nil {
		return err
	}

	up.resized = true

	c.emit(Resize{Width: h.w, Height: h.h})

	return nil
}

// extendedDesktopSize reads the screen layout that follows the header, which
// this client has no use for, and resizes unless the size did not change or
// the status in y says the server refused a request.
func (c *Client) extendedDesktopSize(up *update, h rectHeader) error {
	var b [4]byte
	if _, err := io.ReadFull(c.br, b[:]); err != nil {
		return err
	}

	if _, err := c.br.Discard(16 * int(b[0])); err != nil {
		return err
	}

	if h.y != 0 || c.fb.bounds().Size() == image.Pt(h.w, h.h) {
		return nil
	}

	return c.desktopSize(up, h)
}

// cursorShape reads a Cursor pseudo-rectangle: the pixels in the client's
// format, then a bitmask of the opaque ones; the hotspot sits in x and y.
func (c *Client) cursorShape(h rectHeader) error {
	if h.w > maxCursor || h.h > maxCursor {
		return fmt.Errorf("%w: cursor of %dx%d", ErrProtocol, h.w, h.h)
	}

	img := image.NewRGBA(image.Rect(0, 0, h.w, h.h))
	if _, err := io.ReadFull(c.br, img.Pix); err != nil {
		return err
	}

	mask, err := c.readScratch((h.w + 7) / 8 * h.h)
	if err != nil {
		return err
	}

	applyMask(img, mask)

	cur := Cursor{Image: img, Hotspot: image.Pt(h.x, h.y)}

	c.mu.Lock()
	c.cursor = cur
	c.mu.Unlock()

	c.emit(cur)

	return nil
}

// applyMask makes the pixels whose mask bit is set opaque and the rest fully
// transparent; premultiplied alpha makes that all zero bytes.
func applyMask(img *image.RGBA, mask []byte) {
	w := img.Rect.Dx()
	stride := (w + 7) / 8

	for y := range img.Rect.Dy() {
		for x := range w {
			i := img.PixOffset(x, y)
			if mask[y*stride+x/8]&(0x80>>(x%8)) != 0 {
				img.Pix[i+3] = 0xff
			} else {
				clear(img.Pix[i : i+4])
			}
		}
	}
}

func (c *Client) skipColourMap() error {
	var b [5]byte
	if _, err := io.ReadFull(c.br, b[:]); err != nil {
		return err
	}

	_, err := c.br.Discard(6 * int(binary.BigEndian.Uint16(b[3:])))

	return err
}

func (c *Client) readCutText() error {
	var pad [3]byte
	if _, err := io.ReadFull(c.br, pad[:]); err != nil {
		return err
	}

	n, err := c.readU32()
	if err != nil {
		return err
	}

	if int64(n) > maxCutText {
		return fmt.Errorf("%w: cut text of %d bytes, limit %d", ErrProtocol, n, maxCutText)
	}

	data, err := c.readScratch(int(n))
	if err != nil {
		return err
	}

	c.emit(ServerCutText{Text: latin1(data)})

	return nil
}

// latin1 converts ISO 8859-1 bytes to a string; its code points are the first
// 256 of Unicode.
func latin1(b []byte) string {
	var sb strings.Builder

	sb.Grow(len(b))

	for _, c := range b {
		sb.WriteRune(rune(c))
	}

	return sb.String()
}

// readScratch reads n bytes into a buffer that the next call reuses.
func (c *Client) readScratch(n int) ([]byte, error) {
	if cap(c.scratch) < n {
		c.scratch = make([]byte, n)
	}

	buf := c.scratch[:n]
	_, err := io.ReadFull(c.br, buf)

	return buf, err
}
