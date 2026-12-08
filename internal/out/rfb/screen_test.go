package rfb_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"slices"
	"testing"

	"gosuda.org/dalbang/internal/fake/rfbserver"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

// screenGuest is a guest whose loopback serves one fake RFB server on the
// screen port and nothing else.
type screenGuest struct {
	end    io.ReadWriteCloser
	dialed int
}

func (g *screenGuest) DialGuest(_ context.Context, guestPort uint16) (io.ReadWriteCloser, error) {
	g.dialed++

	if guestPort != port.GuestScreenPort {
		return nil, fmt.Errorf("nothing listens on guest port %d", guestPort)
	}

	return g.end, nil
}

// dialScreen serves cfg on a guest and dials its screen with password. The
// changes onChange sees arrive on the returned channel.
func dialScreen(t *testing.T, cfg rfbserver.Config, password string) (port.Screen, *rfbserver.Server, <-chan port.ScreenChange, error) {
	t.Helper()

	end, server, _ := serve(t.Context(), t, cfg)
	changes := make(chan port.ScreenChange, 16)

	var dialer port.ScreenDialer = rfb.Dialer{}

	s, err := dialer.DialScreen(t.Context(), &screenGuest{end: end}, password, func(c port.ScreenChange) { changes <- c })
	if err == nil {
		t.Cleanup(func() { _ = s.Close() })
	}

	return s, server, changes, err
}

func nextChange(t *testing.T, changes <-chan port.ScreenChange) port.ScreenChange {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	select {
	case c := <-changes:
		return c
	case <-ctx.Done():
		t.Fatal("no screen change arrived")

		return nil
	}
}

// covers fails the test unless c is a ScreenDirty whose rectangles cover
// exactly want.
func covers(t *testing.T, c port.ScreenChange, want image.Rectangle) {
	t.Helper()

	dirty, ok := c.(port.ScreenDirty)
	if !ok {
		t.Fatalf("change is %#v, want a ScreenDirty", c)
	}

	var union image.Rectangle
	for _, r := range dirty.Rects {
		union = union.Union(r)
	}

	if union != want {
		t.Fatalf("ScreenDirty covers %v, want %v", union, want)
	}
}

func TestDialer_authenticatesWithThePassword(t *testing.T) {
	password := randomPassword(t)

	if _, _, _, err := dialScreen(t, rfbserver.Config{Image: testImage(8, 8), Password: password}, password); err != nil {
		t.Fatalf("DialScreen with the right password: %v", err)
	}

	_, _, _, err := dialScreen(t, rfbserver.Config{Image: testImage(8, 8), Password: password}, "x"+password[1:])
	if !errors.Is(err, rfb.ErrAuth) {
		t.Fatalf("DialScreen with a wrong password: error %v, want ErrAuth", err)
	}
}

// TestDialer_refusesAnEmptyPassword: an empty password would let a server
// that offers no authentication through, so it never reaches the guest.
func TestDialer_refusesAnEmptyPassword(t *testing.T) {
	end, _, _ := serve(t.Context(), t, rfbserver.Config{Image: testImage(8, 8)})
	guest := &screenGuest{end: end}

	s, err := rfb.Dialer{}.DialScreen(t.Context(), guest, "", func(port.ScreenChange) {})
	if err == nil {
		_ = s.Close()

		t.Fatal("DialScreen with an empty password connected to a server without authentication")
	}

	if guest.dialed != 0 {
		t.Errorf("the guest was dialled %d times, want 0", guest.dialed)
	}
}

// TestDialer_leavesOutTheCursor: with the Cursor pseudo-encoding Xvnc stops
// drawing the pointer into the frame, and screenshots lose it.
func TestDialer_leavesOutTheCursor(t *testing.T) {
	password := randomPassword(t)

	_, server, changes, err := dialScreen(t, rfbserver.Config{Image: testImage(8, 8), Password: password}, password)
	if err != nil {
		t.Fatalf("DialScreen: %v", err)
	}

	// The first update answers the request that follows SetEncodings, so the
	// server has read the list by then.
	nextChange(t, changes)

	if got := server.Encodings(); slices.Contains(got, int32(rfb.EncCursor)) {
		t.Errorf("encodings %v include Cursor (%d)", got, rfb.EncCursor)
	}
}

func TestDialer_reportsScreenChanges(t *testing.T) {
	password := randomPassword(t)

	_, server, changes, err := dialScreen(t, rfbserver.Config{Image: testImage(64, 48), Password: password}, password)
	if err != nil {
		t.Fatalf("DialScreen: %v", err)
	}

	covers(t, nextChange(t, changes), image.Rect(0, 0, 64, 48))

	if err := server.SetImage(testImage(80, 60)); err != nil {
		t.Fatalf("SetImage: %v", err)
	}

	if got, want := nextChange(t, changes), (port.ScreenResize{Width: 80, Height: 60}); got != want {
		t.Fatalf("change after the resize is %#v, want %#v", got, want)
	}

	covers(t, nextChange(t, changes), image.Rect(0, 0, 80, 60))
}

// TestScreen_clipboardTakesLatin1: text the protocol cannot carry is an
// invalid field for the caller and sends nothing.
func TestScreen_clipboardTakesLatin1(t *testing.T) {
	password := randomPassword(t)

	s, server, _, err := dialScreen(t, rfbserver.Config{Image: testImage(8, 8), Password: password}, password)
	if err != nil {
		t.Fatalf("DialScreen: %v", err)
	}

	if err := s.SetClipboard("héllo"); err != nil {
		t.Fatalf("SetClipboard of Latin-1 text: %v", err)
	}

	err = s.SetClipboard("안녕")

	invalid, ok := errors.AsType[*port.InvalidError](err)
	if !ok || invalid.Field != "text" {
		t.Fatalf("SetClipboard of Korean text: error %v, want an *InvalidError for text", err)
	}

	if err := s.Key('a', true); err != nil {
		t.Fatalf("Key: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	got, err := server.Inputs(ctx, 2)
	if err != nil {
		t.Fatalf("Inputs: %v", err)
	}

	want := [][]byte{
		lit(6, 0, 0, 0, 0, 0, 0, 5, 'h', 0xe9, 'l', 'l', 'o'),
		lit(4, 1, 0, 0, 0, 0, 0, 'a'),
	}
	if !slices.EqualFunc(got, want, bytes.Equal) {
		t.Errorf("server received % x, want % x", got, want)
	}
}
