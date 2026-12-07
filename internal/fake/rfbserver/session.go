package rfbserver

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"math"
)

const maxCutText = 1 << 20

// session is the per-connection state the client sets up and the server
// keeps while it waits for changes to send.
type session struct {
	format    pixelFormat
	encodings []int32
	wanted    bool // an incremental request is waiting for a change
	pending   []change
	zrle      *zrleEncoder
}

func (s *Server) loop(br *bufio.Reader) error {
	for {
		kind, err := br.ReadByte()
		if err != nil {
			return err
		}

		if err := s.message(br, kind); err != nil {
			return err
		}
	}
}

func (s *Server) message(br *bufio.Reader, kind byte) error {
	switch kind {
	case 0:
		return s.setPixelFormat(br)
	case 2:
		return s.setEncodings(br)
	case 3:
		return s.updateRequest(br)
	case 4:
		return s.record(br, kind, 7)
	case 5:
		return s.record(br, kind, 5)
	case 6:
		return s.cutText(br)
	default:
		return fmt.Errorf("rfbserver: client message type %d", kind)
	}
}

func (s *Server) setPixelFormat(br *bufio.Reader) error {
	var b [19]byte
	if _, err := io.ReadFull(br, b[:]); err != nil {
		return err
	}

	pf, err := parsePixelFormat(b[3:])
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.sess.format = pf
	s.mu.Unlock()

	return nil
}

func (s *Server) setEncodings(br *bufio.Reader) error {
	var b [3]byte
	if _, err := io.ReadFull(br, b[:]); err != nil {
		return err
	}

	encodings := make([]int32, binary.BigEndian.Uint16(b[1:]))
	if err := binary.Read(br, binary.BigEndian, encodings); err != nil {
		return err
	}

	s.mu.Lock()
	s.sess.encodings = encodings
	s.mu.Unlock()

	return nil
}

// record keeps an input message of kind whose body is n more bytes.
func (s *Server) record(br *bufio.Reader, kind byte, n int) error {
	msg := make([]byte, 1+n)
	msg[0] = kind

	if _, err := io.ReadFull(br, msg[1:]); err != nil {
		return err
	}

	s.in.add(msg)

	return nil
}

func (s *Server) cutText(br *bufio.Reader) error {
	var head [7]byte
	if _, err := io.ReadFull(br, head[:]); err != nil {
		return err
	}

	n := binary.BigEndian.Uint32(head[3:])
	if n > maxCutText {
		return fmt.Errorf("rfbserver: client cut text of %d bytes", n)
	}

	msg := append([]byte{6}, head[:]...)
	msg = append(msg, make([]byte, n)...)

	if _, err := io.ReadFull(br, msg[8:]); err != nil {
		return err
	}

	s.in.add(msg)

	return nil
}

// updateRequest answers FramebufferUpdateRequest: a non-incremental one gets
// the whole area at once; an incremental one gets what changed, now if
// something is pending and otherwise as soon as something is.
func (s *Server) updateRequest(br *bufio.Reader) error {
	var b [9]byte
	if _, err := io.ReadFull(br, b[:]); err != nil {
		return err
	}

	x, y := int(binary.BigEndian.Uint16(b[1:])), int(binary.BigEndian.Uint16(b[3:]))
	w, h := int(binary.BigEndian.Uint16(b[5:])), int(binary.BigEndian.Uint16(b[7:]))

	s.mu.Lock()
	defer s.mu.Unlock()

	if b[0] == 0 {
		return s.sendFull(image.Rect(x, y, x+w, y+h).Intersect(s.img.Rect))
	}

	if len(s.sess.pending) == 0 {
		s.sess.wanted = true

		return nil
	}

	return s.sendPending()
}

func u16(n int) uint16 {
	return uint16(min(max(n, 0), math.MaxUint16))
}

func u32(n int) uint32 {
	return uint32(min(max(n, 0), math.MaxUint32))
}
