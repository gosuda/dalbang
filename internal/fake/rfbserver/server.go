// Package rfbserver is an in-process RFB 3.8 server for tests. It serves an
// image over any io.ReadWriteCloser, answers update requests the way a real
// server does (only when asked, and only with what changed), records the input
// it receives, and can be told to change what it shows.
//
// It honors the client's SetPixelFormat and SetEncodings, and sends the
// Raw, CopyRect and ZRLE encodings, DesktopSize and ExtendedDesktopSize. It
// is written from RFC 6143, not from the client it tests, so that the two can
// disagree.
package rfbserver

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"slices"
	"sync"
	"sync/atomic"

	"gosuda.org/dalbang/internal/out/rfb/vncauth"
)

// Config says what a Server serves.
type Config struct {
	// Image is the desktop. The server keeps an opaque copy of it.
	Image *image.RGBA
	// Password selects VNC Authentication with that password; empty selects
	// security type None.
	Password string
	// Name is the desktop name of ServerInit; "fake" when empty.
	Name string
}

// Server serves one client connection, through one call to Serve. Its
// session state (the client's pixel format and encodings, the zlib stream, what
// is queued to send) belongs to that connection, so the next connection needs a
// new Server.
type Server struct {
	name     string
	password string
	out      *outbox
	in       *inputLog
	served   atomic.Bool

	mu sync.Mutex
	// +checklocks:mu
	img *image.RGBA
	// +checklocks:mu
	sess session
}

// New returns a Server that shows cfg.Image.
func New(cfg Config) *Server {
	name := cfg.Name
	if name == "" {
		name = "fake"
	}

	return &Server{
		name:     name,
		password: cfg.Password,
		out:      newOutbox(),
		in:       newInputLog(),
		img:      opaqueCopy(cfg.Image),
		sess:     session{format: pixelFormat{shift: [3]uint8{16, 8, 0}}, zrle: newZRLEEncoder()},
	}
}

// Serve talks to the client on rwc until the client closes the stream or ctx
// ends, then closes rwc. It returns nil for either of those and an error when
// the client breaks the protocol, fails to authenticate or cannot be served.
// A second call returns an error at once.
func (s *Server) Serve(ctx context.Context, rwc io.ReadWriteCloser) error {
	if !s.served.CompareAndSwap(false, true) {
		_ = rwc.Close()

		return errors.New("rfbserver: a Server serves one connection; make a new Server for the next")
	}

	stop := context.AfterFunc(ctx, func() { _ = rwc.Close() })
	defer stop()

	br := bufio.NewReader(rwc)
	if err := s.handshake(br, rwc); err != nil {
		_ = rwc.Close()

		return endOf(ctx, err)
	}

	return endOf(ctx, s.converse(ctx, br, rwc))
}

// converse runs the writer goroutine beside the read loop.
func (s *Server) converse(ctx context.Context, br *bufio.Reader, rwc io.ReadWriteCloser) error {
	writing, stopWriting := context.WithCancel(ctx)
	defer stopWriting()

	var wg sync.WaitGroup

	wg.Go(func() { s.out.run(writing, rwc) })

	err := s.loop(br)

	// A writer blocked in Write on an unbuffered stream only wakes on Close.
	_ = rwc.Close()

	stopWriting()
	wg.Wait()

	return err
}

// endOf maps the ordinary ways a session ends to nil.
func endOf(ctx context.Context, err error) error {
	if ordinaryEnd(ctx, err) {
		return nil
	}

	return err
}

// ordinaryEnd says whether err only reports that the stream ended: the client
// closed it, or this side did because ctx ended.
func ordinaryEnd(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe)
}

// Inputs waits until at least n input messages (KeyEvent, PointerEvent,
// ClientCutText) have arrived, or ctx ends, and returns all received so far.
// Each message is the whole wire message, type byte first, so tests compare
// it with the bytes RFC 6143 section 7.5 prescribes.
func (s *Server) Inputs(ctx context.Context, n int) ([][]byte, error) {
	return s.in.wait(ctx, n)
}

// Encodings returns the list of the client's latest SetEncodings.
func (s *Server) Encodings() []int32 {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.sess.encodings)
}

// Inject sends msg to the client verbatim, in order with everything else the
// server sends. It is how a test makes the server misbehave or send what the
// Server has no method for, such as a cursor or a run-length ZRLE rectangle.
func (s *Server) Inject(msg []byte) {
	s.out.put(slices.Clone(msg))
}

func (s *Server) handshake(br *bufio.Reader, w io.Writer) error {
	if err := s.negotiate(br, w); err != nil {
		return err
	}

	if err := s.authenticate(br, w); err != nil {
		return err
	}

	return s.initialize(br, w)
}

func (s *Server) negotiate(br *bufio.Reader, w io.Writer) error {
	const version = "RFB 003.008\n"

	if _, err := io.WriteString(w, version); err != nil {
		return err
	}

	var b [12]byte
	if _, err := io.ReadFull(br, b[:]); err != nil {
		return err
	}

	if string(b[:]) != version {
		return fmt.Errorf("rfbserver: client answered %q, want %q", b[:], version)
	}

	return nil
}

// authenticate offers exactly one security type, None or VNC Authentication.
func (s *Server) authenticate(br *bufio.Reader, w io.Writer) error {
	kind := byte(1)
	if s.password != "" {
		kind = 2
	}

	if _, err := w.Write([]byte{1, kind}); err != nil {
		return err
	}

	chosen, err := br.ReadByte()
	if err != nil {
		return err
	}

	if chosen != kind {
		return fmt.Errorf("rfbserver: client chose security type %d, offered %d", chosen, kind)
	}

	if kind == 1 {
		return s.securityResult(w, true)
	}

	return s.checkPassword(br, w)
}

func (s *Server) checkPassword(br *bufio.Reader, w io.Writer) error {
	var challenge, response [16]byte

	// rand.Read does not fail: it crashes the program if the system has no randomness.
	_, _ = rand.Read(challenge[:])

	if _, err := w.Write(challenge[:]); err != nil {
		return err
	}

	if _, err := io.ReadFull(br, response[:]); err != nil {
		return err
	}

	return s.securityResult(w, response == vncauth.Response(s.password, challenge))
}

func (s *Server) securityResult(w io.Writer, ok bool) error {
	if ok {
		_, err := w.Write([]byte{0, 0, 0, 0})

		return err
	}

	const reason = "authentication failed"

	msg := binary.BigEndian.AppendUint32([]byte{0, 0, 0, 1}, uint32(len(reason)))
	if _, err := w.Write(append(msg, reason...)); err != nil {
		return err
	}

	return errors.New("rfbserver: client failed to authenticate")
}

// initialize reads ClientInit and answers with ServerInit.
func (s *Server) initialize(br *bufio.Reader, w io.Writer) error {
	if _, err := br.ReadByte(); err != nil {
		return err
	}

	s.mu.Lock()
	size := s.img.Rect.Size()
	s.mu.Unlock()

	msg := binary.BigEndian.AppendUint16(nil, u16(size.X))
	msg = binary.BigEndian.AppendUint16(msg, u16(size.Y))
	msg = append(msg, serverFormat()...)
	msg = binary.BigEndian.AppendUint32(msg, u32(len(s.name)))

	_, err := w.Write(append(msg, s.name...))

	return err
}
