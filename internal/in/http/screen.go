package http

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	nethttp "net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/port"
)

const (
	viewerAuthTimeout = 5 * time.Second
	// maxViewerMessageBytes admits the longest valid message, a text input
	// of 4096 characters at up to 12 bytes each once JSON escapes them.
	maxViewerMessageBytes = 64 << 10
	// A socket may send one pointer move per frame of a 240 Hz display,
	// with a second's worth in reserve. Every other message draws on a
	// budget of its own, so typing and lease heartbeats never compete with
	// a pointer moving at that rate: 100 a second is a key press and release
	// every 20 ms, faster than anyone types or a held key repeats.
	viewerPointerRate  = 250
	viewerPointerBurst = 250
	viewerOtherRate    = 100
	viewerOtherBurst   = 100
	viewerPingInterval = 15 * time.Second
	viewerPongTimeout  = 10 * time.Second
	// viewerWriteTimeout drops a viewer too slow to take its frames, so it
	// cannot hold up the screen.
	viewerWriteTimeout  = 10 * time.Second
	leaseReleaseTimeout = 5 * time.Second
	tileHeaderBytes     = 9
)

// errGone ends a viewer whose socket failed or whose session is over: there
// is no one left to tell why.
var errGone = errors.New("the viewer is gone")

// The client's messages, each a JSON object whose type field names it.
type (
	authMessage struct {
		Type        string `json:"type"`
		AccessToken string `json:"access_token"`
	}

	leaseMessage struct {
		Type string `json:"type"`
	}

	keyMessage struct {
		Type   string `json:"type"`
		Keysym uint32 `json:"keysym"`
		Down   bool   `json:"down"`
	}

	pointerMessage struct {
		Type    string `json:"type"`
		X       int    `json:"x"`
		Y       int    `json:"y"`
		Buttons uint8  `json:"buttons"`
	}

	textMessage struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
)

// The server's JSON frames.
type (
	resizeFrame struct {
		Type   string `json:"type"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}

	leaseFrame struct {
		Type      string    `json:"type"`
		Held      bool      `json:"held"`
		ExpiresAt time.Time `json:"expires_at,omitzero"`
	}

	errorFrame struct {
		Type    string `json:"type"`
		ReplyTo string `json:"reply_to,omitempty"`
		errorBody
	}
)

// viewScreen serves GET /v1/computer/screen: the caller's computer screen,
// live, over a WebSocket (RFC 6455). Its wire format:
//
// # Handshake
//
// When the request carries an Origin header, which browsers always send, it
// must be the server's public origin, or the answer is 403 with the error
// contract and code forbidden; a server with no public origin refuses every
// Origin. A request without Origin comes from a client that is not a browser
// and passes. A request that is not a WebSocket
// handshake gets the WebSocket layer's own 4xx answer in plain text. The
// server reads no token from the URL, so none reaches an access log.
//
// # Authentication
//
// Within 5 seconds of the upgrade the client sends one text frame:
//
//	{"type":"auth","access_token":"<access token>"}
//
// A socket that sends nothing for 5 seconds is closed with no close frame. A
// refused token gets an error frame with reply_to "auth", then a close: code
// unauthenticated, or expired, which means refresh the session and connect
// again.
//
// # Session
//
// The socket lives as long as the session its token belongs to, not as long
// as the access token: an access token that expires while the socket is open
// ends nothing. When the session ends, by a sign-out, a refresh-token reuse
// that revokes it, or its refresh expiry passing, the server ends the
// socket's lease, letting go of the keys and buttons it held, sends an error
// frame with code unauthenticated and no reply_to, and closes the socket with
// status 1008. A message that races the end gets an error frame with code
// unauthenticated too.
//
// # Server to client
//
// A binary frame is one tile, a rectangle of the screen. Its header is 9
// bytes, numbers unsigned and big-endian:
//
//	byte 0     codec: 1 PNG, 2 JPEG
//	bytes 1-2  x of the left edge, in desktop pixels
//	bytes 3-4  y of the top edge
//	bytes 5-6  width, at least 1
//	bytes 7-8  height, at least 1
//	byte 9 on  the image in that codec, width by height pixels, to the end
//
// A text frame is a JSON object; its type names it:
//
//	{"type":"resize","width":1920,"height":1080}
//
// The screen is now this size and blank, and tiles that cover it follow. The
// first frame of the screen is a resize, so the client knows the size before
// any tile.
//
//	{"type":"lease","held":true,"expires_at":"2026-12-08T09:30:15Z"}
//	{"type":"lease","held":false}
//
// The first answers acquire and renew: this socket holds the screen lease
// until expires_at, in RFC 3339. The second answers release.
//
//	{"type":"error","reply_to":"renew","code":"expired","message":"expired","request_id":"..."}
//
// A failure, with the code and message of the HTTP error contract. reply_to
// names the type of the client message that failed; it is absent when the
// failure did not answer a message, as when the computer leaves Ready (code
// conflict). field, as in the contract, names the bad field of code invalid.
// request_id is that of the upgrade request.
//
// # Client to server
//
// Each message is a text frame holding one JSON object:
//
//	{"type":"acquire"}  take the screen lease, from its holder if need be
//	{"type":"renew"}    the holder's heartbeat: send it well before expires_at
//	{"type":"release"}  give the lease back
//	{"type":"key","keysym":65307,"down":true}
//	{"type":"pointer","x":640,"y":400,"buttons":1}
//	{"type":"text","text":"안녕하세요"}
//
// key presses (down true) or releases the key with that X11 keysym. pointer
// moves the pointer with the buttons in the mask held: bit 0 left, 1 middle,
// 2 right, 3 wheel up, 4 wheel down. text types the text, Korean included,
// up to 4096 characters.
//
// The server keeps the lease of each socket, so no message names it. Input
// takes effect only under the lease: without it the answer is an error frame
// with code forbidden, or expired once the lease has run out, which means
// acquire again. An error frame that answers a message leaves the socket
// open. Closing the socket releases its lease.
//
// # Limits and closes
//
// A message longer than 64 KiB closes the socket with status 1009. A socket
// may send a burst of 250 pointer messages and 250 a second after that, and
// on top of those a burst of 100 other messages and 100 a second after that;
// past either it gets an error frame with code rate_limited and is closed,
// since dropping a key release instead would leave the key held. A binary frame, a malformed
// object, an unknown type or field gets an error frame with code invalid and
// a close. The server pings every 15 seconds and closes a socket that has
// not answered within 10; browsers and dart:io answer pings themselves.
//
// After an error frame the server closes the socket with status 1000 for
// code conflict, 1011 for internal, 1013 for unavailable, and 1008 for the
// rest.
func (h *handler) viewScreen(w nethttp.ResponseWriter, r *nethttp.Request) {
	if !h.trustedOrigin(r.Header) {
		h.writeError(w, r, port.ErrForbidden)

		return
	}

	requestID := w.Header().Get(requestIDHeader)

	// trustedOrigin has checked Origin against the public origin; the
	// library's own check would compare it with the Host header instead.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		// Accept has answered the request.
		return
	}
	defer func() { _ = conn.CloseNow() }()

	conn.SetReadLimit(maxViewerMessageBytes)

	ctx := r.Context()
	v := &viewer{
		h:         h,
		conn:      conn,
		requestID: requestID,
		pointers:  messageBudget{rate: viewerPointerRate, burst: viewerPointerBurst},
		others:    messageBudget{rate: viewerOtherRate, burst: viewerOtherBurst},
	}

	p, err := v.authenticate(ctx)
	if err != nil {
		v.end(ctx, "auth", err)

		return
	}

	v.principal = p
	v.run(ctx)
}

// trustedOrigin admits a handshake from the public origin, and one with no
// Origin: browsers send it on every WebSocket handshake, so only a client
// that no other site's page can drive leaves it out.
func (h *handler) trustedOrigin(header nethttp.Header) bool {
	origins := header.Values("Origin")

	return len(origins) == 0 || h.publicOrigin != "" && len(origins) == 1 && strings.EqualFold(origins[0], h.publicOrigin)
}

// parsePublicOrigin returns the origin of the URL that browsers reach the
// server at, as a browser writes it in an Origin header: scheme and host in
// lower case, and the port only when it is not the scheme's default.
func parsePublicOrigin(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		!strings.EqualFold(strings.TrimSuffix(s, "/"), u.Scheme+"://"+u.Host) {
		return "", fmt.Errorf("%q must be http:// or https:// and a host, with an optional port and nothing after", s)
	}

	defaultPort := ":443"
	if u.Scheme == "http" {
		defaultPort = ":80"
	}

	return u.Scheme + "://" + strings.TrimSuffix(strings.ToLower(u.Host), defaultPort), nil
}

// socket is what a viewer uses of its WebSocket connection.
type socket interface {
	Read(ctx context.Context) (websocket.MessageType, []byte, error)
	Write(ctx context.Context, typ websocket.MessageType, p []byte) error
	Ping(ctx context.Context) error
	// Close sends a close frame, then reads and drops what the client sends
	// until its close frame comes back, taking up to 5 s for each. Closing
	// with unread data would reset the connection, and the client could lose
	// the error frame sent just before.
	Close(code websocket.StatusCode, reason string) error
	CloseNow() error
}

// viewer is one authenticated socket of the live view.
type viewer struct {
	h         *handler
	conn      socket
	requestID string
	principal port.Principal

	// lease and the budgets belong to readInput, the one goroutine that
	// reads the socket; run reads lease only after readInput has returned.
	lease    port.LeaseID
	pointers messageBudget
	others   messageBudget

	endOnce sync.Once
}

func (v *viewer) authenticate(ctx context.Context) (port.Principal, error) {
	readCtx, cancel := context.WithTimeout(ctx, viewerAuthTimeout)
	defer cancel()

	typ, data, err := v.conn.Read(readCtx)
	if err != nil {
		return port.Principal{}, errGone
	}

	kind, err := messageType(typ, data)
	if err != nil {
		return port.Principal{}, err
	}

	if kind != "auth" {
		return port.Principal{}, &port.InvalidError{Field: "type", Reason: "must be auth in the first message"}
	}

	var msg authMessage
	if err := decodeObject(bytes.NewReader(data), &msg); err != nil {
		return port.Principal{}, err
	}

	return v.h.app.Authenticate(ctx, msg.AccessToken)
}

// run serves the socket until it ends, then releases its lease.
func (v *viewer) run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup

	wg.Go(func() {
		defer cancel()

		v.watch(ctx)
	})
	wg.Go(func() {
		defer cancel()

		v.keepAlive(ctx)
	})

	v.readInput(ctx)
	cancel()
	wg.Wait()
	v.releaseLease(ctx)
}

// end closes the socket, once. A failure the client can act on reaches it
// first as an error frame, whose code picks the close status.
func (v *viewer) end(ctx context.Context, replyTo string, err error) {
	v.endOnce.Do(func() {
		if errors.Is(err, errGone) {
			_ = v.conn.CloseNow()

			return
		}

		code := v.sendError(ctx, replyTo, err)
		_ = v.conn.Close(closeStatus(code), string(code))
	})
}

func closeStatus(code port.Code) websocket.StatusCode {
	switch code {
	case port.CodeConflict:
		return websocket.StatusNormalClosure
	case port.CodeInternal:
		return websocket.StatusInternalError
	case port.CodeUnavailable:
		return websocket.StatusTryAgainLater
	default:
		return websocket.StatusPolicyViolation
	}
}

// readInput reads the client's messages and acts on each in turn. A message
// it cannot read ends the socket; a use case that fails is answered with an
// error frame.
func (v *viewer) readInput(ctx context.Context) {
	for {
		typ, data, err := v.conn.Read(ctx)
		if err != nil {
			v.end(ctx, "", errGone)

			return
		}

		kind, input, err := decodeRequest(typ, data)
		if err != nil {
			v.end(ctx, kind, err)

			return
		}

		if !v.budgetOf(kind).spend(time.Now()) {
			v.end(ctx, "", port.ErrRateLimited)

			return
		}

		err = v.act(ctx, kind, input)

		switch {
		case err == nil:
		case errors.Is(err, errGone) || ctx.Err() != nil:
			v.end(ctx, "", errGone)

			return
		default:
			v.sendError(ctx, kind, err)
		}
	}
}

// decodeRequest returns the type of a client message and, for key, pointer
// and text, its input.
func decodeRequest(typ websocket.MessageType, data []byte) (string, port.ScreenInput, error) {
	kind, err := messageType(typ, data)
	if err != nil {
		return "", nil, err
	}

	switch kind {
	case "acquire", "renew", "release":
		return kind, nil, decodeObject(bytes.NewReader(data), &leaseMessage{})
	case "key":
		var m keyMessage
		err := decodeObject(bytes.NewReader(data), &m)

		return kind, port.KeyInput{Keysym: m.Keysym, Down: m.Down}, err
	case "pointer":
		var m pointerMessage
		err := decodeObject(bytes.NewReader(data), &m)

		return kind, port.PointerInput{Buttons: m.Buttons, X: m.X, Y: m.Y}, err
	case "text":
		var m textMessage
		err := decodeObject(bytes.NewReader(data), &m)

		return kind, port.TextInput{Text: m.Text}, err
	default:
		return "", nil, &port.InvalidError{Field: "type", Reason: "must be acquire, renew, release, key, pointer or text"}
	}
}

// messageType reads the type of a client message, which must be a text
// frame holding a JSON object.
func messageType(typ websocket.MessageType, data []byte) (string, error) {
	var envelope struct {
		Type string `json:"type"`
	}

	if typ != websocket.MessageText || json.Unmarshal(data, &envelope) != nil {
		return "", &port.InvalidError{Field: "frame", Reason: "must be a text frame holding one JSON object"}
	}

	return envelope.Type, nil
}

// act runs the use case of one client message under the socket's lease.
func (v *viewer) act(ctx context.Context, kind string, input port.ScreenInput) error {
	switch kind {
	case "acquire":
		lease, err := v.h.app.AcquireScreen(ctx, v.principal)
		if err != nil {
			return err
		}

		v.lease = lease.ID

		return v.writeJSON(ctx, leaseFrame{Type: "lease", Held: true, ExpiresAt: lease.ExpiresAt})
	case "renew":
		lease, err := v.h.app.RenewScreen(ctx, v.principal, v.lease)
		if err != nil {
			return err
		}

		return v.writeJSON(ctx, leaseFrame{Type: "lease", Held: true, ExpiresAt: lease.ExpiresAt})
	case "release":
		if err := v.h.app.ReleaseScreen(ctx, v.principal, v.lease); err != nil {
			return err
		}

		v.lease = ""

		return v.writeJSON(ctx, leaseFrame{Type: "lease"})
	default:
		return v.h.app.SendScreenInput(ctx, v.principal, v.lease, input)
	}
}

// watch sends the screen until the session ends or the computer leaves
// Ready.
func (v *viewer) watch(ctx context.Context) {
	err := v.h.app.WatchScreen(ctx, v.principal, func(view port.ScreenView) error {
		return v.send(ctx, view)
	})
	if ctx.Err() != nil {
		err = errGone
	}

	v.end(ctx, "", err)
}

func (v *viewer) send(ctx context.Context, view port.ScreenView) error {
	switch view := view.(type) {
	case port.Tile:
		frame, err := tileFrame(view)
		if err != nil {
			return err
		}

		return v.write(ctx, websocket.MessageBinary, frame)
	case port.ScreenResize:
		return v.writeJSON(ctx, resizeFrame{Type: "resize", Width: view.Width, Height: view.Height})
	default:
		return fmt.Errorf("no frame carries a %T", view)
	}
}

// tileFrame lays t out as a binary frame, as viewScreen describes it.
func tileFrame(t port.Tile) ([]byte, error) {
	misfit := func() error { return fmt.Errorf("a %q tile at %v does not fit a tile frame", t.Codec, t.Rect) }

	var codec byte

	switch t.Codec {
	case port.TilePNG:
		codec = 1
	case port.TileJPEG:
		codec = 2
	}

	if codec == 0 || t.Rect.Empty() {
		return nil, misfit()
	}

	frame := make([]byte, 0, tileHeaderBytes+len(t.Data))
	frame = append(frame, codec)

	for _, n := range []int{t.Rect.Min.X, t.Rect.Min.Y, t.Rect.Dx(), t.Rect.Dy()} {
		if n < 0 || n > math.MaxUint16 {
			return nil, misfit()
		}

		frame = binary.BigEndian.AppendUint16(frame, uint16(n))
	}

	return append(frame, t.Data...), nil
}

// keepAlive pings the client and ends a socket whose client stops answering.
func (v *viewer) keepAlive(ctx context.Context) {
	ticker := time.NewTicker(viewerPingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		pingCtx, cancel := context.WithTimeout(ctx, viewerPongTimeout)
		err := v.conn.Ping(pingCtx)

		cancel()

		if err != nil {
			v.end(ctx, "", errGone)

			return
		}
	}
}

// releaseLease ends the lease the socket holds, as closing the socket
// promises. ctx has ended by now, so the release gets a deadline of its own.
// A session that has ended has had its lease ended by the app, and the
// release fails as unauthenticated with nothing left to do. The socket's
// lease is always its session's own, so a release refused as forbidden names
// a lease that ended so long ago that the app no longer remembers it: nothing
// is left to do then either.
func (v *viewer) releaseLease(ctx context.Context) {
	if v.lease == "" {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseReleaseTimeout)
	defer cancel()

	err := v.h.app.ReleaseScreen(ctx, v.principal, v.lease)
	if err != nil && !errors.Is(err, port.ErrUnauthenticated) && !errors.Is(err, port.ErrForbidden) {
		v.h.logger.LogAttrs(ctx, slog.LevelError, "release the lease of a closed screen socket",
			slog.String("request_id", v.requestID),
			slog.Any("error", err),
		)
	}
}

// sendError answers with an error frame and returns its code.
func (v *viewer) sendError(ctx context.Context, replyTo string, err error) port.Code {
	body := v.h.errorBody(ctx, err, v.requestID)
	_ = v.writeJSON(ctx, errorFrame{Type: "error", ReplyTo: replyTo, errorBody: body})

	return body.Code
}

func (v *viewer) writeJSON(ctx context.Context, frame any) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("encode %T: %w", frame, err)
	}

	return v.write(ctx, websocket.MessageText, data)
}

// write sends one frame. A failed write leaves the socket closed.
func (v *viewer) write(ctx context.Context, typ websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, viewerWriteTimeout)
	defer cancel()

	if err := v.conn.Write(ctx, typ, data); err != nil {
		return fmt.Errorf("%w: %w", errGone, err)
	}

	return nil
}

// budgetOf returns the budget a message of kind draws on.
func (v *viewer) budgetOf(kind string) *messageBudget {
	if kind == "pointer" {
		return &v.pointers
	}

	return &v.others
}

// messageBudget is a token bucket of client messages: it holds up to burst
// and refills at rate a second. It starts full.
type messageBudget struct {
	rate, burst float64
	tokens      float64
	at          time.Time
}

func (b *messageBudget) spend(now time.Time) bool {
	b.tokens = min(b.burst, b.tokens+now.Sub(b.at).Seconds()*b.rate)
	b.at = now

	if b.tokens < 1 {
		return false
	}

	b.tokens--

	return true
}
