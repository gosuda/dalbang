// Package slackapi is Slack for one app, in process: the Web API methods
// auth.test, apps.connections.open and chat.postMessage, and Socket Mode,
// in Slack's wire format as its documentation shows it. Serve it with
// pipenet, whose transport keeps the host names it routes by.
//
// Like Slack, it delivers each queued envelope until the app acknowledges
// it: on every connection it opens, after hello, it sends each envelope
// still unacknowledged, with retry_attempt counting the deliveries before.
package slackapi

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/coder/websocket"
)

// Request is one request the server got, as it came.
type Request struct {
	Host          string
	Path          string
	Authorization string
}

// Post is one message chat.postMessage posted.
type Post struct {
	Channel  string
	Text     string
	ThreadTS string
}

// Server is one app's Slack. Its tokens are the ones it accepts.
type Server struct {
	appToken, botToken string

	mu sync.Mutex
	// +checklocks:mu
	requests []Request
	// +checklocks:mu
	posts []Post
	// +checklocks:mu
	acks []string
	// +checklocks:mu
	envelopes []*envelope
	// +checklocks:mu
	opened int
	// +checklocks:mu
	live *session
	// +checklocks:mu
	open map[*session]bool
	// +checklocks:mu
	tickets int
}

// session is one live connection. Its frames go out through a writer of
// their own, so the server always reads the app's acks: a pipe holds no
// bytes, and a server that wrote while the app wrote an ack would block
// both.
type session struct {
	conn *websocket.Conn
	out  chan []byte
	// ctx ends with the connection.
	ctx context.Context
}

// maxQueuedFrames bounds what waits to go out on one connection; a test
// queues far fewer.
const maxQueuedFrames = 256

func (c *session) send(frame []byte) {
	select {
	case c.out <- frame:
	case <-c.ctx.Done():
	}
}

func (c *session) write() {
	for {
		select {
		case frame := <-c.out:
			if c.conn.Write(c.ctx, websocket.MessageText, frame) != nil {
				return
			}
		case <-c.ctx.Done():
			return
		}
	}
}

type envelope struct {
	id         string
	payload    json.RawMessage
	kind       string
	deliveries int
	acked      bool
}

// New returns the Slack of an app whose app-level token is appToken and
// whose bot token is botToken.
func New(appToken, botToken string) *Server {
	return &Server{appToken: appToken, botToken: botToken, open: map[*session]bool{}}
}

// Queue queues an envelope of kind, such as events_api, with payload, and
// sends it at once on the live connection.
func (s *Server) Queue(envelopeID, kind string, payload json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()

	e := &envelope{id: envelopeID, payload: payload, kind: kind}
	s.envelopes = append(s.envelopes, e)

	if s.live != nil {
		s.sendLocked(s.live, e)
	}
}

// Send writes frame as it is on the live connection, as Slack writes hello
// and disconnect frames, and reports whether one was live.
func (s *Server) Send(frame []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.live == nil {
		return false
	}

	s.live.send(frame)

	return true
}

// Disconnect sends a disconnect frame for reason on the live connection.
func (s *Server) Disconnect(reason string) bool {
	return s.Send([]byte(`{"type":"disconnect","reason":"` + reason + `","debug_info":{"host":"wss-111.slack.com"}}`))
}

// Requests returns every request so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]Request(nil), s.requests...)
}

// Acks returns the envelope IDs acknowledged so far, in order.
func (s *Server) Acks() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.acks...)
}

// Posts returns the messages posted so far.
func (s *Server) Posts() []Post {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]Post(nil), s.posts...)
}

// Connections returns how many Socket Mode connections opened so far.
func (s *Server) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.opened
}

// Close ends every open connection.
func (s *Server) Close() {
	s.mu.Lock()
	open := slices.Collect(maps.Keys(s.open))
	s.mu.Unlock()

	for _, c := range open {
		_ = c.conn.CloseNow()
	}
}

// ServeHTTP serves the Web API at slack.com and Socket Mode at
// wss-primary.slack.com.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, Request{Host: r.Host, Path: r.URL.Path, Authorization: r.Header.Get("Authorization")})
	s.mu.Unlock()

	switch {
	case r.Host == "wss-primary.slack.com" && r.URL.Path == "/link/":
		s.socket(w, r)
	case r.Host != "slack.com" || r.Method != http.MethodPost:
		http.NotFound(w, r)
	case r.URL.Path == "/api/auth.test":
		s.method(w, r, s.botToken, func() any {
			return map[string]any{"ok": true, "url": "https://example.slack.com/", "team": "Example", "user": "bot", "team_id": "T123ABC456", "user_id": "U0LAN0Z89", "bot_id": "B123ABC456"}
		})
	case r.URL.Path == "/api/apps.connections.open":
		s.method(w, r, s.appToken, func() any {
			s.mu.Lock()
			s.tickets++
			ticket := s.tickets
			s.mu.Unlock()

			return map[string]any{"ok": true, "url": "wss://wss-primary.slack.com/link/?ticket=" + strconv.Itoa(ticket) + "&app_id=A123ABC456"}
		})
	case r.URL.Path == "/api/chat.postMessage":
		s.method(w, r, s.botToken, func() any { return s.post(r) })
	default:
		writeJSON(w, map[string]any{"ok": false, "error": "unknown_method"})
	}
}

// method answers a Web API call that needs token. A refusal names the
// token it got in its response_metadata, so a client that quotes answers
// shows in its errors.
func (*Server) method(w http.ResponseWriter, r *http.Request, token string, ok func() any) {
	got, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")

	switch {
	case !found || got == "":
		writeJSON(w, map[string]any{"ok": false, "error": "not_authed"})
	case got != token:
		writeJSON(w, map[string]any{"ok": false, "error": "invalid_auth", "response_metadata": map[string]any{"messages": []string{"[ERROR] token " + got + " is not valid"}}})
	default:
		writeJSON(w, ok())
	}
}

func (s *Server) post(r *http.Request) any {
	if err := r.ParseForm(); err != nil || r.PostForm.Get("channel") == "" {
		return map[string]any{"ok": false, "error": "channel_not_found"}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	p := Post{Channel: r.PostForm.Get("channel"), Text: r.PostForm.Get("text"), ThreadTS: r.PostForm.Get("thread_ts")}
	s.posts = append(s.posts, p)

	return map[string]any{"ok": true, "channel": p.Channel, "ts": fmt.Sprintf("1503435956.%06d", len(s.posts)), "message": map[string]any{"type": "message", "text": p.Text}}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// socket holds one Socket Mode connection: hello, every unacknowledged
// envelope, then acks until the connection ends.
func (s *Server) socket(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}

	defer func() { _ = conn.CloseNow() }()

	ctx, cancel := context.WithCancel(r.Context())
	live := &session{conn: conn, out: make(chan []byte, maxQueuedFrames), ctx: ctx}

	var writer sync.WaitGroup

	writer.Go(live.write)
	defer func() {
		cancel()
		writer.Wait()
	}()

	// The app may hold more than one connection, as Slack allows; frames
	// go to the newest.
	s.mu.Lock()
	s.live = live
	s.open[live] = true
	s.opened++
	live.send([]byte(`{"type":"hello","num_connections":1,"debug_info":{"host":"applink-7fc4fdbb64-4x5xq","build_number":10,"approximate_connection_time":18060},"connection_info":{"app_id":"A123ABC456"}}`))

	for _, e := range s.envelopes {
		if !e.acked {
			s.sendLocked(live, e)
		}
	}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		if s.live == live {
			s.live = nil
		}

		delete(s.open, live)
		s.mu.Unlock()
	}()

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}

		var a struct {
			EnvelopeID string `json:"envelope_id"`
		}
		if json.Unmarshal(data, &a) != nil {
			return
		}

		s.ack(a.EnvelopeID)
	}
}

func (s *Server) ack(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.acks = append(s.acks, id)

	for _, e := range s.envelopes {
		if e.id == id {
			e.acked = true
		}
	}
}

// sendLocked sends e on live; s.mu is held.
func (*Server) sendLocked(live *session, e *envelope) {
	reason := ""
	if e.deliveries > 0 {
		reason = "timeout"
	}

	frame, err := json.Marshal(map[string]any{
		"envelope_id": e.id, "payload": e.payload, "type": e.kind,
		"accepts_response_payload": false, "retry_attempt": e.deliveries, "retry_reason": reason,
	})
	if err != nil {
		return
	}

	e.deliveries++
	live.send(frame)
}
