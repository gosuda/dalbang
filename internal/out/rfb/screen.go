package rfb

import (
	"context"
	"errors"
	"fmt"

	"gosuda.org/dalbang/internal/port"
)

// screenEncodings is every encoding the Client decodes but Cursor: without
// it the server draws the pointer into the frame, so the agent's screenshots
// show where the pointer is.
var screenEncodings = []Encoding{EncZRLE, EncCopyRect, EncRaw, EncDesktopSize, EncExtendedDesktopSize, EncLastRect}

// Dialer connects to the screens of running computers. It implements
// port.ScreenDialer.
type Dialer struct{}

// DialScreen connects to the RFB server on port.GuestScreenPort of guest and
// authenticates with VNC Authentication. It refuses an empty password, with
// which Connect would accept a server that asks for no authentication.
func (Dialer) DialScreen(ctx context.Context, guest port.GuestDialer, password string, onChange func(port.ScreenChange)) (port.Screen, error) {
	if password == "" {
		return nil, errors.New("rfb: a screen connection needs the screen password")
	}

	rwc, err := guest.DialGuest(ctx, port.GuestScreenPort)
	if err != nil {
		return nil, fmt.Errorf("rfb: dial the guest screen: %w", err)
	}

	c, err := Connect(ctx, rwc, Config{
		Password:  password,
		Encodings: screenEncodings,
		OnEvent:   screenChanges(onChange),
	})
	if err != nil {
		return nil, err
	}

	return screen{c}, nil
}

// screenChanges passes on the events that change the desktop's picture.
func screenChanges(onChange func(port.ScreenChange)) func(Event) {
	return func(ev Event) {
		switch ev := ev.(type) {
		case Update:
			onChange(port.ScreenDirty{Rects: ev.Rects})
		case Resize:
			onChange(port.ScreenResize{Width: ev.Width, Height: ev.Height})
		}
	}
}

// screen is a Client as port.Screen sees it.
type screen struct{ *Client }

// SetClipboard sends text with ClientCutText.
func (s screen) SetClipboard(text string) error {
	err := s.ClientCutText(text)
	if errors.Is(err, ErrNotLatin1) {
		return &port.InvalidError{Field: "text", Reason: "must hold only ISO 8859-1 (Latin-1) characters"}
	}

	return err
}
