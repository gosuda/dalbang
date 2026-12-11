package rfb_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/rfb"
)

// Encoding numbers as they travel, written out from RFC 6143 and the
// extension documents so that the tests do not share the client's constants.
const (
	wireRaw                 = 0
	wireCopyRect            = 1
	wireZRLE                = 16
	wireCursor              = 0xffffff11 // -239
	wireDesktopSize         = 0xffffff21 // -223
	wireLastRect            = 0xffffff20 // -224
	wireExtendedDesktopSize = 0xfffffecc // -308
	wireUnknown             = 99
)

// step is one line of a scripted server: bytes it sends, bytes it expects to
// read from the client, a pause, or its leaving, which closes its end.
type step struct {
	send   []byte
	expect []byte
	pause  time.Duration
	leave  bool
}

func say(b ...[]byte) step       { return step{send: bytes.Join(b, nil)} }
func hear(b ...[]byte) step      { return step{expect: bytes.Join(b, nil)} }
func pause(d time.Duration) step { return step{pause: d} }
func leave() step                { return step{leave: true} }

// lit makes a byte slice out of the values, for readable wire bytes.
func lit(b ...byte) []byte { return b }

// be32 is v as the four bytes of a protocol U32.
func be32(v uint32) []byte {
	return lit(byte(v>>24&0xff), byte(v>>16&0xff), byte(v>>8&0xff), byte(v&0xff))
}

// be32n is a length as a protocol U32.
func be32n(n int) []byte {
	return be32(uint32(min(max(n, 0), math.MaxUint32)))
}

// be16 is v as the two bytes of a protocol U16.
func be16(v int) []byte {
	return lit(byte(v>>8&0xff), byte(v&0xff))
}

// play runs the script against conn and reports the first mismatch.
func play(conn net.Conn, steps []step) error {
	for i, s := range steps {
		if err := s.perform(conn); err != nil {
			return fmt.Errorf("step %d: %w", i, err)
		}
	}

	return nil
}

// perform does one step of a script on conn.
func (s step) perform(conn net.Conn) error {
	if s.pause > 0 {
		time.Sleep(s.pause)
	}

	switch {
	case s.leave:
		return conn.Close()
	case len(s.send) > 0:
		if _, err := conn.Write(s.send); err != nil {
			return fmt.Errorf("send: %w", err)
		}

		return nil
	}

	got := make([]byte, len(s.expect))
	if _, err := io.ReadFull(conn, got); err != nil {
		return fmt.Errorf("read: %w", err)
	}

	if !bytes.Equal(got, s.expect) {
		return fmt.Errorf("client sent % x, want % x", got, s.expect)
	}

	return nil
}

// startScript returns the client end of a pipe whose other end plays steps,
// and a function that waits for the script to reach its last step. Both ends
// are closed and the script is joined when the test ends; a script that did
// not run to its last step fails the test. A script that stalls fails on a
// deadline instead of hanging.
func startScript(t *testing.T, steps ...step) (net.Conn, func()) {
	t.Helper()

	clientEnd, serverEnd := net.Pipe()
	if err := serverEnd.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatalf("SetDeadline: %v", err)
	}

	var (
		wg  sync.WaitGroup
		err error
	)

	wg.Go(func() { err = play(serverEnd, steps) })

	finish := sync.OnceFunc(func() {
		wg.Wait()

		if err != nil {
			t.Errorf("script: %v", err)
		}
	})
	t.Cleanup(func() {
		_ = clientEnd.Close()
		_ = serverEnd.Close()

		finish()
	})

	return clientEnd, finish
}

// scripted is startScript for tests that only need the connection.
func scripted(t *testing.T, steps ...step) net.Conn {
	t.Helper()

	conn, _ := startScript(t, steps...)

	return conn
}

// connect runs rfb.Connect over conn with a bounded context and closes the
// Client when the test ends.
func connect(t *testing.T, conn net.Conn, cfg rfb.Config) (*rfb.Client, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	client, err := rfb.Connect(ctx, conn, cfg)
	if err == nil {
		t.Cleanup(func() { _ = client.Close() })
	}

	return client, err
}

// wait fails the test unless done closes before the timeout.
func wait(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for %s", what)
	}
}
