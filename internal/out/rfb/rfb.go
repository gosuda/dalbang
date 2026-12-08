// Package rfb is a client for the Remote Framebuffer protocol (RFC 6143, the
// protocol of VNC) that runs over any io.ReadWriteCloser and keeps the remote
// desktop in an *image.RGBA.
//
// The transport needs no deadlines: a Client stops when its stream fails,
// when the context given to Connect ends, which closes the stream, or when
// the server takes no data of a message for ten seconds.
//
// The handshake order, the ZRLE tile decoder and the CopyRect and cursor
// handling derive from github.com/gen2brain/rfb (MIT); NOTICE has the licence.
package rfb

import (
	"errors"
	"fmt"
	"image"
	"strings"
)

var (
	// ErrAuth means the server refused the connection or the password, or
	// wants a password that the Config does not have.
	ErrAuth = errors.New("rfb: authentication failed")
	// ErrProtocol means the server sent something RFC 6143 forbids, or an
	// encoding this client cannot decode. The stream cannot be resynchronized
	// after that, so the Client closes it.
	ErrProtocol = errors.New("rfb: protocol violation")
	// ErrStalled means the server stopped reading: a message the Client
	// sent was not taken within the write timeout.
	ErrStalled = errors.New("rfb: the server stopped reading")
	// ErrClosed is the Err of a Client that was closed by its owner.
	ErrClosed = errors.New("rfb: client closed")
	// ErrNotLatin1 means ClientCutText was given text that ISO 8859-1, the
	// only character set the protocol defines for it, cannot carry.
	ErrNotLatin1 = errors.New("rfb: text is not ISO 8859-1")
)

// SecurityType is a security type number from the RFB handshake.
type SecurityType uint8

// The security types this client implements.
const (
	SecurityNone SecurityType = 1
	SecurityVNC  SecurityType = 2
)

// String names the type the way an operator expects to read it.
func (t SecurityType) String() string {
	switch t {
	case SecurityNone:
		return "None (1)"
	case SecurityVNC:
		return "VNC Authentication (2)"
	case 5:
		return "RA2 (5)"
	case 6:
		return "RA2ne (6)"
	case 16:
		return "Tight (16)"
	case 18:
		return "TLS (18)"
	case 19:
		return "VeNCrypt (19)"
	default:
		return fmt.Sprintf("type %d", uint8(t))
	}
}

// UnsupportedSecurityError is returned when the server offers no security
// type this client accepts: none it implements, such as VeNCrypt or TLS only,
// or, when Config.Password is set, no VNC Authentication. Offered lists
// everything the server offered.
type UnsupportedSecurityError struct {
	Offered []SecurityType
}

func (e *UnsupportedSecurityError) Error() string {
	names := make([]string, len(e.Offered))
	for i, t := range e.Offered {
		names[i] = t.String()
	}

	return "rfb: server offers no security type this client accepts, only " + strings.Join(names, ", ")
}

// Encoding is a rectangle encoding or pseudo-encoding number of SetEncodings.
type Encoding int32

// The encodings this client can decode. Raw is what every server must
// support; the others are optional and listed in Config.Encodings.
const (
	EncRaw                 Encoding = 0
	EncCopyRect            Encoding = 1
	EncZRLE                Encoding = 16
	EncCursor              Encoding = -239
	EncDesktopSize         Encoding = -223
	EncExtendedDesktopSize Encoding = -308
	EncLastRect            Encoding = -224
)

func (e Encoding) supported() bool {
	switch e {
	case EncRaw, EncCopyRect, EncZRLE, EncCursor, EncDesktopSize, EncExtendedDesktopSize, EncLastRect:
		return true
	default:
		return false
	}
}

// Config tunes one connection.
type Config struct {
	// Password answers VNC Authentication; only its first eight bytes count.
	// When it is set, Connect accepts VNC Authentication alone and refuses a
	// server that offers None. Leave it empty for servers without a password.
	Password string
	// Encodings is the preference order sent in SetEncodings. nil selects ZRLE,
	// CopyRect and Raw plus every pseudo-encoding; an empty slice asks for
	// Raw alone. With EncCursor the server stops drawing the pointer into the
	// frame and sends its shape separately, so leave it out when screenshots
	// should show the pointer.
	Encodings []Encoding
	// OnEvent, if set, sees every server push on the Client's reader goroutine
	// with no lock held, so it may call Snapshot. A slow OnEvent stalls the
	// connection; it must not call Close or Settle, which wait for that goroutine.
	OnEvent func(Event)
}

func (cfg Config) encodings() ([]Encoding, error) {
	if cfg.Encodings == nil {
		return []Encoding{EncZRLE, EncCopyRect, EncRaw, EncCursor, EncDesktopSize, EncExtendedDesktopSize, EncLastRect}, nil
	}

	if len(cfg.Encodings) > maxEncodings {
		return nil, fmt.Errorf("rfb: %d encodings, limit %d", len(cfg.Encodings), maxEncodings)
	}

	for _, e := range cfg.Encodings {
		if !e.supported() {
			return nil, fmt.Errorf("rfb: encoding %d is not supported", int32(e))
		}
	}

	return cfg.Encodings, nil
}

// Event is something the server pushed: Update, Resize, Cursor, Bell or
// ServerCutText.
type Event interface{ event() }

// Update lists the rectangles of the frame that a FramebufferUpdate painted.
type Update struct {
	Rects []image.Rectangle
}

// Resize tells that the desktop now has this size and that the frame was
// replaced by an empty one; the server repaints it with later updates.
type Resize struct {
	Width, Height int
}

// Cursor is the pointer shape. The server draws it separately from the
// desktop, so it is never part of the frame. Image is premultiplied RGBA with
// empty bounds for a hidden cursor and must not be modified.
type Cursor struct {
	Image   *image.RGBA
	Hotspot image.Point
}

// Bell is the remote desktop's bell.
type Bell struct{}

// ServerCutText is text copied on the remote desktop.
type ServerCutText struct {
	Text string
}

func (Update) event()        {}
func (Resize) event()        {}
func (Cursor) event()        {}
func (Bell) event()          {}
func (ServerCutText) event() {}
