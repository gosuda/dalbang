// Package cdp drives a computer's browser over the Chrome DevTools Protocol.
//
// Every connection goes to the DevTools endpoint on the guest's loopback
// through a port.GuestDialer, the HTTP requests to /json and the WebSocket
// alike, so no address the guest reports can send a connection to the
// network. Commands and events are the types of github.com/chromedp/cdproto,
// carried over one WebSocket in flat sessions.
package cdp

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/port"
)

var (
	// ErrProtocol means the endpoint sent what the protocol does not allow:
	// a message that is not JSON, a binary message, a reply to a command
	// never sent, a result or an answer from /json of the wrong shape. A
	// violation in the stream of messages ends the connection; a result of
	// the wrong shape fails only its call.
	ErrProtocol = errors.New("cdp: protocol violation")
	// ErrClosed is the error of a call on a Browser its owner closed.
	ErrClosed = errors.New("cdp: browser connection closed")
)

const (
	// readLimit bounds one message from the browser. The largest is a page's
	// text: at most maxPageText UTF-16 units, which Chrome sends escaped,
	// six bytes for each unit outside ASCII.
	readLimit = 8 << 20
	// maxJSONBody bounds the answers of /json/version and /json/list.
	maxJSONBody = 1 << 20
)

// decodeOptions accept invalid UTF-8 and lone surrogates, replacing them with
// U+FFFD: a page's title or text can hold them, and they must not end the
// connection.
var decodeOptions = jsontext.AllowInvalidUTF8(true)

// guestAuthority is the address requests name. The dial ignores it, but
// Chrome answers only requests whose Host is an IP address or localhost.
var guestAuthority = net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port.GuestBrowserPort)))

// Dialer connects to the browsers of running computers. It implements
// port.BrowserDialer.
type Dialer struct{}

// DialBrowser reads the path of the browser's WebSocket from /json/version
// and opens it.
func (Dialer) DialBrowser(ctx context.Context, guest port.GuestDialer) (port.Browser, error) {
	return dial(ctx, ctx, guest)
}

// dial opens the browser's WebSocket, for the browser tool and the meeting
// adapter alike. ctx bounds the dial, and life the connection.
func dial(ctx, life context.Context, guest port.GuestDialer) (*browser, error) {
	transport := guestTransport(guest)

	var version struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}

	if err := getJSON(ctx, transport, "/json/version", &version); err != nil {
		return nil, err
	}

	path, err := browserPath(version.WebSocketDebuggerURL)
	if err != nil {
		return nil, err
	}

	ws, handshake, err := websocket.Dial(ctx, "ws://"+guestAuthority+path, &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: transport},
	})
	if err != nil {
		// On failure the body is a copy of what the endpoint sent.
		if handshake != nil {
			_ = handshake.Body.Close()
		}

		return nil, fmt.Errorf("cdp: open the DevTools WebSocket: %w", err)
	}

	ws.SetReadLimit(readLimit)

	return &browser{conn: newConn(life, ws), transport: transport}, nil
}

// guestTransport sends every connection to the guest's DevTools port.
// Keep-alive is off so that no idle connection, each a guest tunnel, outlives
// its request: nothing closes the transport's idle connections.
func guestTransport(guest port.GuestDialer) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			rwc, err := guest.DialGuest(ctx, port.GuestBrowserPort)
			if err != nil {
				return nil, err
			}

			return guestConn{rwc}, nil
		},
		DisableKeepAlives: true,
	}
}

// getJSON decodes the answer to GET path from the browser's endpoint into v.
func getJSON(ctx context.Context, transport http.RoundTripper, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+guestAuthority+path, http.NoBody)
	if err != nil {
		return fmt.Errorf("cdp: GET %s: %w", path, err)
	}

	resp, err := transport.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("cdp: GET %s: %w", path, err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: GET %s answered %s", ErrProtocol, path, resp.Status)
	}

	if err := json.UnmarshalRead(io.LimitReader(resp.Body, maxJSONBody), v, decodeOptions); err != nil {
		return fmt.Errorf("%w: GET %s: %w", ErrProtocol, path, err)
	}

	return nil
}

// browserPath returns the path of the browser's WebSocket address, the only
// part of it the dial uses.
func browserPath(address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "ws" || !strings.HasPrefix(u.Path, "/devtools/browser/") {
		return "", fmt.Errorf("%w: browser WebSocket address %q", ErrProtocol, address)
	}

	return u.EscapedPath(), nil
}

// guestConn gives a guest connection the shape net/http dials. Neither the
// HTTP client nor the WebSocket sets deadlines on it: they end a wait by
// closing the connection.
type guestConn struct{ io.ReadWriteCloser }

var guestAddr = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port.GuestBrowserPort)}

func (guestConn) LocalAddr() net.Addr              { return guestAddr }
func (guestConn) RemoteAddr() net.Addr             { return guestAddr }
func (guestConn) SetDeadline(time.Time) error      { return errors.ErrUnsupported }
func (guestConn) SetReadDeadline(time.Time) error  { return errors.ErrUnsupported }
func (guestConn) SetWriteDeadline(time.Time) error { return errors.ErrUnsupported }
