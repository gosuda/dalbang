package port

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ScreenDialer connects to the screen of a running computer, implemented by
// a thin adapter over internal/out/rfb.
type ScreenDialer interface {
	// DialScreen connects to the RFB server on GuestScreenPort of guest and
	// authenticates with password, the ComputerSpec.ScreenPassword the
	// computer started with. ctx bounds the handshake and the life of the
	// Screen: when ctx ends, the Screen closes.
	//
	// onChange sees every change of the remote desktop, in order, on the
	// goroutine that reads the connection, so a slow onChange stalls the
	// screen for everyone. It must return quickly: no encoding, no waiting,
	// and no call to Settle or Close, which wait for that goroutine.
	DialScreen(ctx context.Context, guest GuestDialer, password string, onChange func(ScreenChange)) (Screen, error)
}

// Screen is a live connection to a computer's desktop. Its methods are safe
// for concurrent use.
type Screen interface {
	RemoteInput

	// Snapshot returns a copy of the desktop as it is now.
	Snapshot() *image.RGBA

	// Settle returns the desktop once it has stopped changing: after the
	// first update that follows the call, no update for quiet. limit bounds
	// the call, and when it passes, Settle returns the desktop as it is, so a
	// screen that never rests still yields a picture. It fails only when ctx
	// ends or the Screen has stopped.
	Settle(ctx context.Context, quiet, limit time.Duration) (*image.RGBA, error)

	// Close ends the connection and waits until onChange no longer runs.
	Close() error

	// Done is closed once the connection has ended.
	Done() <-chan struct{}

	// Err is why the connection ended, nil while it runs.
	Err() error
}

// RemoteInput is what can be sent to a remote desktop.
type RemoteInput interface {
	// Key presses (down) or releases the key with the X11 keysym
	// (keysymdef.h).
	Key(keysym uint32, down bool) error

	// Pointer moves the pointer to (x, y) in desktop pixels with the buttons
	// in the mask held: bit 0 left, 1 middle, 2 right, 3 wheel up, 4 wheel
	// down.
	Pointer(buttons uint8, x, y int) error

	// SetClipboard gives the desktop's clipboard text. The protocol carries
	// ISO 8859-1 only, so text with a rune above U+00FF fails with an
	// *InvalidError for the field text and leaves the clipboard as it was.
	SetClipboard(text string) error
}

// ScreenChange is one change of a remote desktop: ScreenDirty or
// ScreenResize.
type ScreenChange interface{ screenChange() }

// ScreenDirty lists the rectangles of the desktop that one update painted.
type ScreenDirty struct {
	Rects []image.Rectangle
}

// ScreenResize says that the desktop now has this size and was blanked;
// updates repaint it.
type ScreenResize struct {
	Width, Height int
}

// ScreenView is one message to a client watching a screen: a Tile or a
// ScreenResize. Raw frames never leave the server.
type ScreenView interface{ screenView() }

// Tile is one rectangle of the screen, encoded for a client.
type Tile struct {
	// Rect is where the tile goes on the screen, in desktop pixels.
	Rect  image.Rectangle
	Codec TileCodec
	// Data is the image in Codec, Rect.Dx() by Rect.Dy() pixels.
	Data []byte
}

// TileCodec is the image format of a Tile.
type TileCodec string

const (
	// TilePNG is lossless.
	TilePNG TileCodec = "png"
	// TileJPEG is lossy and smaller, for slow links.
	TileJPEG TileCodec = "jpeg"
)

func (ScreenDirty) screenChange()  {}
func (ScreenResize) screenChange() {}
func (ScreenResize) screenView()   {}
func (Tile) screenView()           {}

// LeaseID identifies one grant of a screen lease; like the other IDs it is
// opaque. It never appears in an event.
type LeaseID string

// ScreenLease lets its holder send input to a computer's screen until
// ExpiresAt, which each heartbeat moves forward.
type ScreenLease struct {
	ID        LeaseID
	ExpiresAt time.Time
}

// ScreenInput is one input the lease holder sends: a KeyInput, a
// PointerInput or a TextInput.
type ScreenInput interface {
	Validate() error
	screenInput()
}

// KeyInput presses or releases one key.
type KeyInput struct {
	// Keysym is the X11 keysym of the key (keysymdef.h).
	Keysym uint32
	Down   bool
}

// PointerInput moves the pointer to (X, Y) in desktop pixels with the
// buttons in the mask held, as RemoteInput.Pointer takes them.
type PointerInput struct {
	Buttons uint8
	X, Y    int
}

// TextInput types text as a keyboard would, Korean and other text that has
// no key on the desktop's keyboard included.
type TextInput struct {
	Text string
}

// maxTextRunes caps one TextInput. A type-text field sends a phrase or a
// paragraph, and the cap keeps one message from holding the screen for long
// while it types.
const maxTextRunes = 4096

// Validate rejects keysym 0, which X11 reserves for no key.
func (k KeyInput) Validate() error {
	if k.Keysym == 0 {
		return &InvalidError{Field: "keysym", Reason: "must be an X11 keysym, not 0"}
	}

	return nil
}

// Validate rejects positions the protocol cannot carry; the screen clips the
// rest to its edges.
func (p PointerInput) Validate() error {
	return errors.Join(checkPosition("x", p.X), checkPosition("y", p.Y))
}

func checkPosition(field string, v int) error {
	if v < 0 || v > math.MaxUint16 {
		return &InvalidError{Field: field, Reason: fmt.Sprintf("must be 0 to %d", math.MaxUint16)}
	}

	return nil
}

// Validate accepts UTF-8 text with no control characters but newline and
// tab.
func (t TextInput) Validate() error {
	control := func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }

	switch {
	case t.Text == "":
		return &InvalidError{Field: "text", Reason: "must not be empty"}
	case !utf8.ValidString(t.Text) || strings.ContainsFunc(t.Text, control):
		return &InvalidError{Field: "text", Reason: "must be text without control characters other than newline and tab"}
	case utf8.RuneCountInString(t.Text) > maxTextRunes:
		return &InvalidError{Field: "text", Reason: fmt.Sprintf("must be at most %d characters", maxTextRunes)}
	default:
		return nil
	}
}

func (KeyInput) screenInput()     {}
func (PointerInput) screenInput() {}
func (TextInput) screenInput()    {}
