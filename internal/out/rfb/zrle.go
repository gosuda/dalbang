package rfb

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"image"
	"io"
)

const (
	tileSize = 64
	// inflateSlack is how much compressed input may stay unread after a
	// rectangle: the empty block that ends a zlib sync flush.
	inflateSlack = 1 << 10
)

// zrleStream is the one zlib stream a connection keeps for all its ZRLE
// rectangles. The server flushes at the end of each rectangle, so each
// payload ends where the decoder has everything it needs.
type zrleStream struct {
	in  bytes.Buffer
	zr  io.ReadCloser
	out *bufio.Reader
}

// open appends the payload of the next rectangle to the stream and returns
// the reader of the decompressed bytes.
func (z *zrleStream) open(payload []byte) (*bufio.Reader, error) {
	z.in.Write(payload)

	if z.zr == nil {
		zr, err := zlib.NewReader(&z.in)
		if err != nil {
			return nil, fmt.Errorf("%w: ZRLE zlib header: %w", ErrProtocol, err)
		}

		z.zr = zr
		z.out = bufio.NewReaderSize(zr, readBuffer)
	}

	return z.out, nil
}

// finish checks that the rectangle used everything the server sent for it;
// left-over bytes would be read as the start of the next rectangle.
func (z *zrleStream) finish() error {
	if left := z.out.Buffered(); left > 0 {
		return fmt.Errorf("%w: %d decompressed ZRLE bytes unused", ErrProtocol, left)
	}

	if left := z.in.Len(); left > inflateSlack {
		return fmt.Errorf("%w: %d compressed ZRLE bytes unused", ErrProtocol, left)
	}

	return nil
}

// byteReader is what the tile decoder reads: tile data a byte or a run at a time.
type byteReader interface {
	io.Reader
	io.ByteReader
}

// tileDecoder paints the tiles of one ZRLE rectangle. A CPIXEL is 3 bytes, R,
// G, B, because the client's pixel format has 24 significant bits in the low
// bytes (RFC 6143 section 7.7.6).
type tileDecoder struct {
	in      byteReader
	dst     *image.RGBA
	palette [128][3]byte
	buf     [tileSize * tileSize * 3]byte
}

// decodeZRLE reads the tiles of rectangle r from in and paints them into dst.
// It writes only inside r, and every pixel it writes is opaque. Malformed or
// short data is an ErrProtocol error.
func decodeZRLE(in byteReader, dst *image.RGBA, r image.Rectangle) error {
	if !r.In(dst.Rect) {
		return fmt.Errorf("%w: ZRLE rectangle %v outside %v", ErrProtocol, r, dst.Rect)
	}

	t := &tileDecoder{in: in, dst: dst}

	err := t.tiles(r)
	if err == nil || errors.Is(err, ErrProtocol) {
		return err
	}

	// The payload is complete in memory, so running out of it means the data
	// is cut short, not that the network failed.
	return fmt.Errorf("%w: ZRLE data: %w", ErrProtocol, noEOF(err))
}

func noEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}

	return err
}

func (t *tileDecoder) tiles(r image.Rectangle) error {
	for y := r.Min.Y; y < r.Max.Y; y += tileSize {
		for x := r.Min.X; x < r.Max.X; x += tileSize {
			tile := image.Rect(x, y, min(x+tileSize, r.Max.X), min(y+tileSize, r.Max.Y))
			if err := t.tile(tile); err != nil {
				return err
			}
		}
	}

	return nil
}

// tile reads the subencoding byte: bit 7 says run-length coded, the low bits
// are the palette size, and 0 and 1 stand for raw and solid.
func (t *tileDecoder) tile(r image.Rectangle) error {
	kind, err := t.in.ReadByte()
	if err != nil {
		return err
	}

	switch {
	case kind == 0:
		return t.raw(r)
	case kind == 1:
		return t.solid(r)
	case kind <= 16:
		return t.packed(r, int(kind))
	case kind == 128:
		return t.plainRLE(r)
	case kind >= 130:
		return t.paletteRLE(r, int(kind-128))
	default:
		return fmt.Errorf("%w: ZRLE subencoding %d", ErrProtocol, kind)
	}
}

func (t *tileDecoder) set(x, y int, c [3]byte) {
	p := t.dst.Pix[t.dst.PixOffset(x, y):][:4]
	p[0], p[1], p[2], p[3] = c[0], c[1], c[2], 0xff
}

func (t *tileDecoder) readColour() ([3]byte, error) {
	var c [3]byte
	_, err := io.ReadFull(t.in, c[:])

	return c, err
}

func (t *tileDecoder) readPalette(size int) error {
	if _, err := io.ReadFull(t.in, t.buf[:size*3]); err != nil {
		return err
	}

	for i := range size {
		copy(t.palette[i][:], t.buf[i*3:])
	}

	return nil
}

func (t *tileDecoder) solid(r image.Rectangle) error {
	c, err := t.readColour()
	if err != nil {
		return err
	}

	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			t.set(x, y, c)
		}
	}

	return nil
}

func (t *tileDecoder) raw(r image.Rectangle) error {
	data := t.buf[:r.Dx()*r.Dy()*3]
	if _, err := io.ReadFull(t.in, data); err != nil {
		return err
	}

	for i := range r.Dx() * r.Dy() {
		t.set(r.Min.X+i%r.Dx(), r.Min.Y+i/r.Dx(), [3]byte(data[i*3:]))
	}

	return nil
}

// packed reads a palette of size colours and then one palette index per
// pixel, packed 1, 2 or 4 bits wide with every row padded to a whole byte.
func (t *tileDecoder) packed(r image.Rectangle, size int) error {
	if err := t.readPalette(size); err != nil {
		return err
	}

	width := 4
	if size == 2 {
		width = 1
	} else if size <= 4 {
		width = 2
	}

	stride := (r.Dx()*width + 7) / 8

	data := t.buf[:stride*r.Dy()]
	if _, err := io.ReadFull(t.in, data); err != nil {
		return err
	}

	for y := range r.Dy() {
		for x := range r.Dx() {
			shift := 8 - width - x*width%8
			index := int(data[y*stride+x*width/8]>>shift) & (1<<width - 1)

			if index >= size {
				return fmt.Errorf("%w: ZRLE palette index %d of %d", ErrProtocol, index, size)
			}

			t.set(r.Min.X+x, r.Min.Y+y, t.palette[index])
		}
	}

	return nil
}

// fillRun paints count pixels in reading order, starting at the pixel with
// the given index inside r.
func (t *tileDecoder) fillRun(r image.Rectangle, start, count int, c [3]byte) {
	for i := start; i < start+count; i++ {
		t.set(r.Min.X+i%r.Dx(), r.Min.Y+i/r.Dx(), c)
	}
}

// runLength reads a run length: 1 plus the sum of bytes up to the first one
// below 255. A run past the room left in the tile is an error.
func (t *tileDecoder) runLength(room int) (int, error) {
	n := 1

	for {
		b, err := t.in.ReadByte()
		if err != nil {
			return 0, err
		}

		n += int(b)
		if n > room {
			return 0, fmt.Errorf("%w: ZRLE run of %d past the tile", ErrProtocol, n)
		}

		if b != 255 {
			return n, nil
		}
	}
}

func (t *tileDecoder) plainRLE(r image.Rectangle) error {
	total := r.Dx() * r.Dy()

	for at := 0; at < total; {
		c, err := t.readColour()
		if err != nil {
			return err
		}

		run, err := t.runLength(total - at)
		if err != nil {
			return err
		}

		t.fillRun(r, at, run, c)
		at += run
	}

	return nil
}

func (t *tileDecoder) paletteRLE(r image.Rectangle, size int) error {
	if err := t.readPalette(size); err != nil {
		return err
	}

	total := r.Dx() * r.Dy()

	for at := 0; at < total; {
		b, err := t.in.ReadByte()
		if err != nil {
			return err
		}

		index, run := int(b&0x7f), 1
		if index >= size {
			return fmt.Errorf("%w: ZRLE palette index %d of %d", ErrProtocol, index, size)
		}

		if b&0x80 != 0 {
			if run, err = t.runLength(total - at); err != nil {
				return err
			}
		}

		t.fillRun(r, at, run, t.palette[index])
		at += run
	}

	return nil
}
