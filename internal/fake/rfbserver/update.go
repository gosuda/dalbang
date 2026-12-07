package rfbserver

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	"math"
	"slices"
)

// Encoding numbers the server sends.
const (
	encRaw                 int32 = 0
	encCopyRect            int32 = 1
	encZRLE                int32 = 16
	encDesktopSize         int32 = -223
	encLastRect            int32 = -224
	encExtendedDesktopSize int32 = -308
)

type changeKind int

const (
	repaint changeKind = iota // the pixels of a region changed
	copied                    // a region moved
	resized                   // the desktop has a new size
)

// change is something the client has not been told yet.
type change struct {
	kind changeKind
	r    image.Rectangle // the region, its destination for a copy, the whole desktop for a resize
	from image.Point     // where a copy came from
}

// SetImage makes img the desktop. A client that has a request waiting hears
// of the difference at once; otherwise at its next request. A change of size
// is announced with ExtendedDesktopSize if the client asked for it and with
// DesktopSize otherwise, followed by the whole new picture.
func (s *Server) SetImage(img *image.RGBA) error {
	next := opaqueCopy(img)

	s.mu.Lock()
	defer s.mu.Unlock()

	if next.Rect.Size() != s.img.Rect.Size() {
		s.sess.pending = []change{{kind: resized, r: next.Rect}}
	} else if r := diffBounds(s.img, next); !r.Empty() {
		s.sess.pending = append(s.sess.pending, change{kind: repaint, r: r})
	}

	s.img = next

	return s.sendIfWanted()
}

// CopyRect moves the pixels of src to the rectangle of the same size at dst,
// as a window scroll does, and tells a client that asked for CopyRect with a
// CopyRect rectangle. The source and destination may overlap. A copy that
// follows other unsent changes is sent as a repaint of the destination, since
// the client does not yet have the pixels the copy would read.
func (s *Server) CopyRect(src image.Rectangle, dst image.Point) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	to := image.Rectangle{Min: dst, Max: dst.Add(src.Size())}
	if !src.In(s.img.Rect) || !to.In(s.img.Rect) {
		return fmt.Errorf("rfbserver: copy %v to %v leaves the %v desktop", src, to, s.img.Rect)
	}

	// Drawing from the old picture onto a copy of it needs no row order care.
	next := opaqueCopy(s.img)
	draw.Draw(next, to, s.img, src.Min, draw.Src)

	kind := copied
	if len(s.sess.pending) > 0 {
		kind = repaint
	}

	s.sess.pending = append(s.sess.pending, change{kind: kind, r: to, from: src.Min})
	s.img = next

	return s.sendIfWanted()
}

// +checklocks:s.mu
func (s *Server) sendIfWanted() error {
	if !s.sess.wanted || len(s.sess.pending) == 0 {
		return nil
	}

	return s.sendPending()
}

// +checklocks:s.mu
func (s *Server) sendPending() error {
	changes := s.sess.pending
	s.sess.pending, s.sess.wanted = nil, false

	return s.send(changes)
}

// sendFull answers a non-incremental request: the whole area, or the whole
// desktop if a resize is pending, which the client must hear of.
// +checklocks:s.mu
func (s *Server) sendFull(area image.Rectangle) error {
	changes := []change{{kind: repaint, r: area}}

	if i := slices.IndexFunc(s.sess.pending, func(c change) bool { return c.kind == resized }); i >= 0 {
		changes = s.sess.pending[i : i+1]
	}

	s.sess.pending, s.sess.wanted = nil, false

	return s.send(changes)
}

// +checklocks:s.mu
func (s *Server) send(changes []change) error {
	var rects []byte

	count := 0

	for _, ch := range changes {
		b, n, err := s.rects(ch)
		if err != nil {
			return err
		}

		rects = append(rects, b...)
		count += n
	}

	s.out.put(s.frameUpdate(rects, count))

	return nil
}

// frameUpdate wraps rects in a FramebufferUpdate. A client that announced
// LastRect gets the open-ended form, with 0xFFFF rectangles and a LastRect to
// end it, as servers use when they do not know the count in advance.
// +checklocks:s.mu
func (s *Server) frameUpdate(rects []byte, count int) []byte {
	if slices.Contains(s.sess.encodings, encLastRect) {
		msg := append([]byte{0, 0, 0xff, 0xff}, rects...)

		return appendRectHeader(msg, image.Rectangle{}, encLastRect)
	}

	return append(binary.BigEndian.AppendUint16([]byte{0, 0}, u16(count)), rects...)
}

// rects encodes one change as rectangles and says how many it made.
// +checklocks:s.mu
func (s *Server) rects(ch change) ([]byte, int, error) {
	switch ch.kind {
	case copied:
		if slices.Contains(s.sess.encodings, encCopyRect) {
			b := appendRectHeader(nil, ch.r, encCopyRect)
			b = binary.BigEndian.AppendUint16(b, u16(ch.from.X))

			return binary.BigEndian.AppendUint16(b, u16(ch.from.Y)), 1, nil
		}

		pix, err := s.pixelRect(ch.r)

		return pix, 1, err
	case resized:
		pix, err := s.pixelRect(ch.r)

		return append(s.sizeRect(ch.r.Size()), pix...), 2, err
	default:
		pix, err := s.pixelRect(ch.r)

		return pix, 1, err
	}
}

// sizeRect announces a new desktop size: with ExtendedDesktopSize (reason 0,
// status 0, one screen as large as the desktop) if the client asked for it.
// +checklocks:s.mu
func (s *Server) sizeRect(size image.Point) []byte {
	whole := image.Rectangle{Max: size}

	if !slices.Contains(s.sess.encodings, encExtendedDesktopSize) {
		return appendRectHeader(nil, whole, encDesktopSize)
	}

	b := appendRectHeader(nil, whole, encExtendedDesktopSize)
	b = append(b, 1, 0, 0, 0) // one screen, padding
	b = append(b, 0, 0, 0, 0) // screen id
	b = append(b, 0, 0, 0, 0) // x, y
	b = binary.BigEndian.AppendUint16(b, u16(size.X))
	b = binary.BigEndian.AppendUint16(b, u16(size.Y))

	return append(b, 0, 0, 0, 0) // flags
}

// pixelRect encodes the pixels of r in the first of ZRLE and Raw that the
// client listed, Raw if neither.
// +checklocks:s.mu
func (s *Server) pixelRect(r image.Rectangle) ([]byte, error) {
	for _, e := range s.sess.encodings {
		if e == encZRLE {
			body, err := s.sess.zrle.rect(s.sess.format, s.img, r)

			return append(appendRectHeader(nil, r, encZRLE), body...), err
		}

		if e == encRaw {
			break
		}
	}

	return append(appendRectHeader(nil, r, encRaw), rawRect(s.sess.format, s.img, r)...), nil
}

func appendRectHeader(b []byte, r image.Rectangle, enc int32) []byte {
	b = binary.BigEndian.AppendUint16(b, u16(r.Min.X))
	b = binary.BigEndian.AppendUint16(b, u16(r.Min.Y))
	b = binary.BigEndian.AppendUint16(b, u16(r.Dx()))
	b = binary.BigEndian.AppendUint16(b, u16(r.Dy()))

	return binary.BigEndian.AppendUint32(b, uint32(int64(enc)&math.MaxUint32))
}

// opaqueCopy copies img to an image at the origin with every pixel opaque.
func opaqueCopy(img *image.RGBA) *image.RGBA {
	out := image.NewRGBA(image.Rectangle{Max: img.Rect.Size()})
	draw.Draw(out, out.Rect, img, img.Rect.Min, draw.Src)

	for i := 3; i < len(out.Pix); i += 4 {
		out.Pix[i] = 0xff
	}

	return out
}

// diffBounds is the smallest rectangle that holds every pixel in which a and
// b, two pictures of one size, differ; empty if they are equal.
func diffBounds(a, b *image.RGBA) image.Rectangle {
	var bounds image.Rectangle

	for y := range a.Rect.Dy() {
		ra := a.Pix[a.PixOffset(0, y):][:a.Rect.Dx()*4]
		rb := b.Pix[b.PixOffset(0, y):][:b.Rect.Dx()*4]

		if bytes.Equal(ra, rb) {
			continue
		}

		bounds = bounds.Union(image.Rect(firstDiff(ra, rb), y, lastDiff(ra, rb)+1, y+1))
	}

	return bounds
}

// firstDiff is the index of the first pixel in which two rows differ.
func firstDiff(ra, rb []byte) int {
	for x := 0; x*4 < len(ra); x++ {
		if !bytes.Equal(ra[x*4:][:4], rb[x*4:][:4]) {
			return x
		}
	}

	return len(ra) / 4
}

// lastDiff is the index of the last pixel in which two rows differ.
func lastDiff(ra, rb []byte) int {
	for x := len(ra)/4 - 1; x >= 0; x-- {
		if !bytes.Equal(ra[x*4:][:4], rb[x*4:][:4]) {
			return x
		}
	}

	return -1
}
