package rfbserver_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	"encoding/hex"
	"image"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/fake/rfbserver"
	"gosuda.org/dalbang/internal/out/rfb/vncauth"
)

const timeout = 10 * time.Second

// peer is a hand-written client: it speaks RFC 6143 in literal bytes, so these
// tests judge the server without the help of the client it exists to test.
type peer struct {
	t    *testing.T
	conn net.Conn
}

// start serves cfg on one end of a pipe and returns the other end as a peer.
// serveErr returns what Serve returned, once the pipe is closed.
func start(t *testing.T, cfg rfbserver.Config) (*rfbserver.Server, peer, func() error) {
	t.Helper()

	server := rfbserver.New(cfg)
	clientEnd, serverEnd := net.Pipe()

	if err := clientEnd.SetDeadline(time.Now().Add(timeout)); err != nil {
		t.Fatalf("SetDeadline: %v", err)
	}

	var (
		wg  sync.WaitGroup
		err error
	)

	wg.Go(func() { err = server.Serve(t.Context(), serverEnd) })

	serveErr := sync.OnceValue(func() error {
		_ = clientEnd.Close()
		wg.Wait()

		return err
	})
	t.Cleanup(func() { _ = serveErr() })

	return server, peer{t: t, conn: clientEnd}, serveErr
}

func (p peer) read(n int) []byte {
	p.t.Helper()

	b := make([]byte, n)
	if _, err := io.ReadFull(p.conn, b); err != nil {
		p.t.Fatalf("read %d bytes: %v", n, err)
	}

	return b
}

func (p peer) write(parts ...[]byte) {
	p.t.Helper()

	if _, err := p.conn.Write(bytes.Join(parts, nil)); err != nil {
		p.t.Fatalf("write: %v", err)
	}
}

func (p peer) expect(want ...[]byte) {
	p.t.Helper()

	wantBytes := bytes.Join(want, nil)
	if got := p.read(len(wantBytes)); !bytes.Equal(got, wantBytes) {
		p.t.Fatalf("server sent % x, want % x", got, wantBytes)
	}
}

func lit(b ...byte) []byte { return b }

// version is the only protocol version the server speaks.
func version() []byte { return []byte("RFB 003.008\n") }

// greet runs the handshake for security type None up to ServerInit and checks
// ServerInit for a w x h desktop named name.
func (p peer) greet(w, h int, name string) {
	p.t.Helper()

	p.expect(version())
	p.write(version())
	p.expect(lit(1, 1))
	p.write(lit(1))
	p.expect(lit(0, 0, 0, 0))
	p.write(lit(1))
	p.expect(lit(byte(w>>8), byte(w), byte(h>>8), byte(h)), lit(32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0),
		lit(0, 0, 0, byte(len(name))), []byte(name))
}

// solidImage is a w x h picture of the colour (1, 2, 3).
func solidImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		copy(img.Pix[i:], lit(1, 2, 3, 0xff))
	}

	return img
}

func TestServe_greetsWithNone(t *testing.T) {
	_, p, _ := start(t, rfbserver.Config{Image: solidImage(7, 5), Name: "desk"})
	p.greet(7, 5, "desk")
}

// TestServe_checksVNCAuthentication: the server accepts the response of RFC
// 6143 section 7.2.2 and refuses any other, with a reason.
func TestServe_checksVNCAuthentication(t *testing.T) {
	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("rand: %v", err)
	}

	password := hex.EncodeToString(raw)

	for _, right := range []bool{true, false} {
		_, p, serveErr := start(t, rfbserver.Config{Image: solidImage(2, 2), Password: password})
		p.expect(version())
		p.write(version())
		p.expect(lit(1, 2))
		p.write(lit(2))

		var challenge [16]byte
		copy(challenge[:], p.read(16))

		sent := password
		if !right {
			sent = "z" + password
		}

		response := vncauth.Response(sent, challenge)
		p.write(response[:])

		if right {
			p.expect(lit(0, 0, 0, 0))

			continue
		}

		p.expect(lit(0, 0, 0, 1, 0, 0, 0, 21), []byte("authentication failed"))

		if err := serveErr(); err == nil {
			t.Error("Serve returned nil after a failed authentication")
		}
	}
}

// pixelFormat builds SetPixelFormat for 32 bits per pixel true colour.
func pixelFormat(big byte, red, green, blue byte) []byte {
	return lit(0, 0, 0, 0, 32, 24, big, 1, 0, 255, 0, 255, 0, 255, red, green, blue, 0, 0, 0)
}

// setEncodings builds SetEncodings for encoding numbers between 0 and 255.
func setEncodings(encodings ...byte) []byte {
	msg := lit(2, 0, 0, byte(len(encodings)))
	for _, e := range encodings {
		msg = append(msg, 0, 0, 0, e)
	}

	return msg
}

func fullRequest(w, h int) []byte {
	return lit(3, 0, 0, 0, 0, 0, byte(w>>8), byte(w), byte(h>>8), byte(h))
}

// TestServe_rawPixelsFollowTheClientsFormat: the same colour (1, 2, 3) as the
// bytes each pixel format puts on the wire.
func TestServe_rawPixelsFollowTheClientsFormat(t *testing.T) {
	cases := []struct {
		name   string
		format []byte
		pixel  []byte
	}{
		{"red lowest, little endian", pixelFormat(0, 0, 8, 16), lit(1, 2, 3, 0)},
		{"blue lowest, little endian", pixelFormat(0, 16, 8, 0), lit(3, 2, 1, 0)},
		{"blue lowest, big endian", pixelFormat(1, 16, 8, 0), lit(0, 1, 2, 3)},
		{"red highest, big endian", pixelFormat(1, 24, 16, 8), lit(1, 2, 3, 0)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, p, _ := start(t, rfbserver.Config{Image: solidImage(1, 1)})
			p.greet(1, 1, "fake")
			p.write(tc.format, setEncodings(0), fullRequest(1, 1))
			p.expect(lit(0, 0, 0, 1, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 0), tc.pixel)
		})
	}
}

// TestServe_refusesFormatsItCannotServe: like a real server that cannot
// convert, it ends the session.
func TestServe_refusesFormatsItCannotServe(t *testing.T) {
	_, p, serveErr := start(t, rfbserver.Config{Image: solidImage(1, 1)})
	p.greet(1, 1, "fake")
	p.write(lit(0, 0, 0, 0, 16, 16, 0, 1, 0, 31, 0, 63, 0, 31, 11, 5, 0, 0, 0, 0))

	if err := serveErr(); err == nil {
		t.Error("Serve returned nil for a 16-bit pixel format")
	}
}

// zrleTiles reads one ZRLE rectangle of the update the server sends for a
// w x h picture and returns the decompressed tile bytes (want of them).
func (p peer) zrleTiles(w, h, want int) []byte {
	p.t.Helper()

	p.expect(lit(0, 0, 0, 1, 0, 0, 0, 0, byte(w>>8), byte(w), byte(h>>8), byte(h), 0, 0, 0, 16))

	length := p.read(4)
	compressed := p.read(int(length[0])<<24 | int(length[1])<<16 | int(length[2])<<8 | int(length[3]))

	zr, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		p.t.Fatalf("zlib header: %v", err)
	}

	tiles := make([]byte, want)
	if _, err := io.ReadFull(zr, tiles); err != nil {
		p.t.Fatalf("decompress: %v", err)
	}

	return tiles
}

// TestServe_zrleTiles: the server picks solid, packed palette and raw tiles
// and writes each as RFC 6143 section 7.7.6 lays it out.
func TestServe_zrleTiles(t *testing.T) {
	checker := image.NewRGBA(image.Rect(0, 0, 2, 2))
	a, b := lit(10, 20, 30, 0xff), lit(40, 50, 60, 0xff)

	for i, c := range [][]byte{a, b, b, a} {
		copy(checker.Pix[i*4:], c)
	}

	cases := []struct {
		name  string
		image *image.RGBA
		want  []byte
	}{
		{"solid", solidImage(2, 2), lit(1, 1, 2, 3)},
		{"packed palette of two", checker, lit(2, 10, 20, 30, 40, 50, 60, 0x40, 0x80)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, p, _ := start(t, rfbserver.Config{Image: tc.image})
			p.greet(2, 2, "fake")
			p.write(pixelFormat(0, 0, 8, 16), setEncodings(16), fullRequest(2, 2))

			if got := p.zrleTiles(2, 2, len(tc.want)); !bytes.Equal(got, tc.want) {
				t.Errorf("tiles = % x, want % x", got, tc.want)
			}
		})
	}
}

// TestServe_cpixelDropsTheUnusedByte: with the colour in the high three bytes
// the compressed pixel is the last three bytes of the pixel, here 3, 2, 1.
func TestServe_cpixelDropsTheUnusedByte(t *testing.T) {
	_, p, _ := start(t, rfbserver.Config{Image: solidImage(2, 2)})
	p.greet(2, 2, "fake")
	p.write(pixelFormat(0, 24, 16, 8), setEncodings(16), fullRequest(2, 2))

	if got, want := p.zrleTiles(2, 2, 4), lit(1, 3, 2, 1); !bytes.Equal(got, want) {
		t.Errorf("tiles = % x, want % x", got, want)
	}
}

// TestServe_sendsChangesWhenAsked: a change made while no request waits is
// sent with the next incremental request, as only the part that differs.
func TestServe_sendsChangesWhenAsked(t *testing.T) {
	server, p, _ := start(t, rfbserver.Config{Image: solidImage(4, 4)})
	p.greet(4, 4, "fake")
	p.write(pixelFormat(0, 0, 8, 16), setEncodings(0), fullRequest(4, 4))
	p.read(16 + 4*4*4)

	changed := solidImage(4, 4)
	copy(changed.Pix[changed.PixOffset(2, 1):], lit(9, 8, 7, 0xff))

	if err := server.SetImage(changed); err != nil {
		t.Fatalf("SetImage: %v", err)
	}

	p.write(lit(3, 1, 0, 0, 0, 0, 0, 4, 0, 4))
	p.expect(lit(0, 0, 0, 1, 0, 2, 0, 1, 0, 1, 0, 1, 0, 0, 0, 0), lit(9, 8, 7, 0))
}

// TestServe_recordsInputAndInjects: input messages come back byte for byte, in
// order, and injected bytes reach the client in order with other output.
func TestServe_recordsInputAndInjects(t *testing.T) {
	server, p, _ := start(t, rfbserver.Config{Image: solidImage(2, 2)})
	p.greet(2, 2, "fake")

	key := lit(4, 1, 0, 0, 0, 0, 0xff, 0x0d)
	pointer := lit(5, 1, 0, 7, 0, 9)
	cutText := lit(6, 0, 0, 0, 0, 0, 0, 2, 'h', 'i')
	p.write(key, pointer, cutText)

	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()

	got, err := server.Inputs(ctx, 3)
	if err != nil {
		t.Fatalf("Inputs: %v", err)
	}

	if want := [][]byte{key, pointer, cutText}; !slices.EqualFunc(got, want, bytes.Equal) {
		t.Errorf("Inputs = % x, want % x", got, want)
	}

	server.Inject(lit(2))
	server.Inject(lit(2, 2))
	p.expect(lit(2, 2, 2))

	if enc := server.Encodings(); len(enc) != 0 {
		t.Errorf("Encodings = %v before any SetEncodings", enc)
	}
}

// TestServe_servesOneConnection: the session state belongs to the first
// connection, so a second Serve is refused instead of sending a zlib stream
// that has no header and bytes queued for the first client.
func TestServe_servesOneConnection(t *testing.T) {
	server, first, _ := start(t, rfbserver.Config{Image: solidImage(2, 2)})
	first.greet(2, 2, "fake") // the first Serve has begun once its handshake completes

	other, theirs := net.Pipe()
	defer other.Close()

	// Without the guard this Serve would wait for a client that never comes; the
	// timeout turns that into a failure instead of a hang.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	if err := server.Serve(ctx, theirs); err == nil {
		t.Error("second Serve returned nil")
	}

	if _, err := other.Write(lit(0)); err == nil {
		t.Error("the refused connection was left open")
	}
}
