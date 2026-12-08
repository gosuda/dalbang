package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	nethttp "net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/port"
)

// The handshake, authentication, keep-alive and close rules that every
// WebSocket of the API shares, as viewScreen documents them.
const (
	socketAuthTimeout  = 5 * time.Second
	socketPingInterval = 15 * time.Second
	socketPongTimeout  = 10 * time.Second
	// socketWriteTimeout drops a client too slow to take its frames, so it
	// cannot hold up the source of the frames.
	socketWriteTimeout = 10 * time.Second
)

// errGone ends a socket whose connection failed or whose session is over:
// there is no one left to tell why.
var errGone = errors.New("the client is gone")

type (
	authMessage struct {
		Type        string `json:"type"`
		AccessToken string `json:"access_token"`
	}

	errorFrame struct {
		Type    string `json:"type"`
		ReplyTo string `json:"reply_to,omitempty"`
		errorBody
	}
)

// socket is what an apiSocket uses of its WebSocket connection.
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

// apiSocket is one authenticated WebSocket of the API.
type apiSocket struct {
	h         *handler
	conn      socket
	requestID string
	principal port.Principal

	endOnce sync.Once
}

// openSocket checks the handshake's origin, upgrades the connection and
// authenticates its first message. It returns false once it has answered
// the request or ended the socket; otherwise the caller closes the socket.
func (h *handler) openSocket(w nethttp.ResponseWriter, r *nethttp.Request, readLimit int64) (*apiSocket, bool) {
	if !h.trustedOrigin(r.Header) {
		h.writeError(w, r, port.ErrForbidden)

		return nil, false
	}

	requestID := w.Header().Get(requestIDHeader)

	// trustedOrigin has checked Origin against the public origin; the
	// library's own check would compare it with the Host header instead.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		// Accept has answered the request.
		return nil, false
	}

	conn.SetReadLimit(readLimit)

	s := &apiSocket{h: h, conn: conn, requestID: requestID}

	p, err := s.authenticate(r.Context())
	if err != nil {
		s.end(r.Context(), "auth", err)
		_ = conn.CloseNow()

		return nil, false
	}

	s.principal = p

	return s, true
}

// trustedOrigin admits a handshake from the public origin, and one with no
// Origin: browsers send it on every WebSocket handshake, so only a client
// that no other site's page can drive leaves it out.
func (h *handler) trustedOrigin(header nethttp.Header) bool {
	origins := header.Values("Origin")

	return len(origins) == 0 || h.publicOrigin != "" && len(origins) == 1 && strings.EqualFold(origins[0], h.publicOrigin)
}

func (s *apiSocket) authenticate(ctx context.Context) (port.Principal, error) {
	readCtx, cancel := context.WithTimeout(ctx, socketAuthTimeout)
	defer cancel()

	typ, data, err := s.conn.Read(readCtx)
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

	return s.h.app.Authenticate(ctx, msg.AccessToken)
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

// end closes the socket, once. A failure the client can act on reaches it
// first as an error frame, whose code picks the close status.
func (s *apiSocket) end(ctx context.Context, replyTo string, err error) {
	s.endOnce.Do(func() {
		if errors.Is(err, errGone) {
			_ = s.conn.CloseNow()

			return
		}

		code := s.sendError(ctx, replyTo, err)
		_ = s.conn.Close(closeStatus(code), string(code))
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

// keepAlive pings the client and ends a socket whose client stops answering.
// A pong arrives only while another goroutine reads the socket.
func (s *apiSocket) keepAlive(ctx context.Context) {
	ticker := time.NewTicker(socketPingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		pingCtx, cancel := context.WithTimeout(ctx, socketPongTimeout)
		err := s.conn.Ping(pingCtx)

		cancel()

		if err != nil {
			s.end(ctx, "", errGone)

			return
		}
	}
}

// sendError answers with an error frame and returns its code.
func (s *apiSocket) sendError(ctx context.Context, replyTo string, err error) port.Code {
	body := s.h.errorBody(ctx, err, s.requestID)
	_ = s.writeJSON(ctx, errorFrame{Type: "error", ReplyTo: replyTo, errorBody: body})

	return body.Code
}

func (s *apiSocket) writeJSON(ctx context.Context, frame any) error {
	var data bytes.Buffer
	if err := port.WriteJSON(&data, frame); err != nil {
		return fmt.Errorf("encode %T: %w", frame, err)
	}

	return s.write(ctx, websocket.MessageText, data.Bytes())
}

// write sends one frame. A failed write leaves the socket closed.
func (s *apiSocket) write(ctx context.Context, typ websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, socketWriteTimeout)
	defer cancel()

	if err := s.conn.Write(ctx, typ, data); err != nil {
		return fmt.Errorf("%w: %w", errGone, err)
	}

	return nil
}
