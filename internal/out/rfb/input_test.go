package rfb_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/fake/rfbserver"
	"gosuda.org/dalbang/internal/out/rfb"
)

// TestClient_sendsInput checks KeyEvent, PointerEvent and ClientCutText byte
// for byte against RFC 6143 section 7.5.4 to 7.5.6 as they arrive at a server.
func TestClient_sendsInput(t *testing.T) {
	c, srv := pair(t, rfbserver.Config{Image: testImage(8, 8)}, rfb.Config{})

	sends := []struct {
		name string
		do   func() error
		want []byte
	}{
		{"key down", func() error { return c.Key(rfb.KeyReturn, true) }, lit(4, 1, 0, 0, 0, 0, 0xff, 0x0d)},
		{"key up", func() error { return c.Key(rfb.KeyReturn, false) }, lit(4, 0, 0, 0, 0, 0, 0xff, 0x0d)},
		{"ascii key", func() error { return c.Key('a', true) }, lit(4, 1, 0, 0, 0, 0, 0, 0x61)},
		{"left button", func() error { return c.Pointer(rfb.ButtonLeft, 100, 200) }, lit(5, 1, 0, 100, 0, 200)},
		{"two buttons at the far corner", func() error { return c.Pointer(rfb.ButtonLeft|rfb.ButtonRight, 65535, 0) }, lit(5, 5, 0xff, 0xff, 0, 0)},
		{"wheel up", func() error { return c.Pointer(rfb.ButtonWheelUp, 3, 4) }, lit(5, 8, 0, 3, 0, 4)},
		{"wheel down", func() error { return c.Pointer(rfb.ButtonWheelDown, 3, 4) }, lit(5, 16, 0, 3, 0, 4)},
		{"clipboard", func() error { return c.ClientCutText("héllo") }, lit(6, 0, 0, 0, 0, 0, 0, 5, 'h', 0xe9, 'l', 'l', 'o')},
	}

	for _, s := range sends {
		if err := s.do(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	got, err := srv.Inputs(ctx, len(sends))
	if err != nil {
		t.Fatalf("Inputs: %v", err)
	}

	for i, s := range sends {
		if string(got[i]) != string(s.want) {
			t.Errorf("%s arrived as % x, want % x", s.name, got[i], s.want)
		}
	}
}

// refusal is a send that must fail: with an error that wraps is, if that is
// not nil, and mentions text.
type refusal struct {
	name string
	do   func() error
	is   error
	text string
}

func (r refusal) check(t *testing.T) {
	t.Helper()

	err := r.do()

	switch {
	case err == nil:
		t.Errorf("%s: no error", r.name)
	case r.is != nil && !errors.Is(err, r.is):
		t.Errorf("%s: error %q does not wrap %q", r.name, err, r.is)
	case !strings.Contains(err.Error(), r.text):
		t.Errorf("%s: error %q does not mention %q", r.name, err, r.text)
	}
}

// TestClient_refusesInputItCannotSend: a value that does not fit its field is
// an error at the caller, and nothing reaches the wire.
func TestClient_refusesInputItCannotSend(t *testing.T) {
	c, srv := pair(t, rfbserver.Config{Image: testImage(8, 8)}, rfb.Config{})

	refusals := []refusal{
		{"negative x", func() error { return c.Pointer(0, -1, 0) }, nil, "outside"},
		{"y past 16 bits", func() error { return c.Pointer(0, 0, 65536) }, nil, "outside"},
		{"not latin-1", func() error { return c.ClientCutText("日本") }, rfb.ErrNotLatin1, "'日'"},
		{"invalid utf-8", func() error { return c.ClientCutText("a\xffb") }, rfb.ErrNotLatin1, "'\xef\xbf\xbd'"},
		{"text past the limit", func() error { return c.ClientCutText(strings.Repeat("x", 1<<20+1)) }, nil, "limit"},
	}

	for _, r := range refusals {
		r.check(t)
	}

	// A message that did go out proves the earlier ones did not: it is the first.
	if err := c.Key('x', true); err != nil {
		t.Fatalf("Key: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	got, err := srv.Inputs(ctx, 1)
	if err != nil || len(got) != 1 || got[0][0] != 4 {
		t.Errorf("Inputs = % x, %v, want just the KeyEvent", got, err)
	}
}

func TestKeysym(t *testing.T) {
	cases := []struct {
		r      rune
		want   uint32
		wanted bool
	}{
		{'a', 0x61, true},
		{'A', 0x41, true},
		{' ', 0x20, true},
		{'~', 0x7e, true},
		{'\n', 0xff0d, true},
		{'\r', 0xff0d, true},
		{'\t', 0xff09, true},
		{'\b', 0xff08, true},
		{0x1b, 0xff1b, true},
		{0x7f, 0, false},
		{'é', 0, false},
		{'日', 0, false},
		{-1, 0, false},
	}

	for _, tc := range cases {
		got, ok := rfb.Keysym(tc.r)
		if got != tc.want || ok != tc.wanted {
			t.Errorf("Keysym(%q) = %#x, %v, want %#x, %v", tc.r, got, ok, tc.want, tc.wanted)
		}
	}
}

// TestKeys_matchKeysymdef pins the named keys to the numbers of X11's
// keysymdef.h, which the server on the other end is built from.
func TestKeys_matchKeysymdef(t *testing.T) {
	keys := []struct {
		name string
		got  uint32
		want uint32
	}{
		{"BackSpace", rfb.KeyBackSpace, 0xff08},
		{"Tab", rfb.KeyTab, 0xff09},
		{"Return", rfb.KeyReturn, 0xff0d},
		{"Escape", rfb.KeyEscape, 0xff1b},
		{"Left", rfb.KeyLeft, 0xff51},
		{"Up", rfb.KeyUp, 0xff52},
		{"Right", rfb.KeyRight, 0xff53},
		{"Down", rfb.KeyDown, 0xff54},
		{"Shift_L", rfb.KeyShiftL, 0xffe1},
		{"Control_L", rfb.KeyControlL, 0xffe3},
		{"Alt_L", rfb.KeyAltL, 0xffe9},
		{"Super_L", rfb.KeySuperL, 0xffeb},
	}

	for _, k := range keys {
		if k.got != k.want {
			t.Errorf("Key%s = %#x, want %#x", k.name, k.got, k.want)
		}
	}
}
