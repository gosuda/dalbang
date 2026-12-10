// Package realtimeserver is an in-process realtime voice endpoint for tests:
// the JSON event wire of xAI's or OpenAI's realtime WebSocket, over
// github.com/coder/websocket. It checks the bearer key and the model of the
// handshake, opens a session as the provider does, refuses a session.update
// whose shape its provider does not take with an error event, and hands
// each session to the test, which reads the client's events and sends the
// server's.
//
// It is written from the references, not from the adapter it tests, so the
// two can disagree:
//
//   - xAI: https://docs.grok.com/developers/rest-api-reference/inference/voice.md
//     and its schema https://docs.grok.com/voice-realtime.ws.json; function
//     tools flat, as https://docs.grok.com/developers/model-capabilities/audio/speech-to-speech.md
//     and xAI's cookbook send them.
//   - OpenAI: the event types of github.com/openai/openai-go/v4 v4.3.0,
//     package realtime.
package realtimeserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/coder/websocket"
)

// Dialect selects the provider whose wire the server speaks.
type Dialect string

const (
	OpenAI Dialect = "openai"
	XAI    Dialect = "xai"
)

// Config says what a Server serves.
type Config struct {
	Dialect Dialect
	// Key is the bearer token the handshake must carry.
	Key string
	// Model is the model the handshake's query must name.
	Model string
	// Status, when set, refuses every handshake with it.
	Status int
}

// Tool is one function tool a session offers.
type Tool struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// Format is an audio format object.
type Format struct {
	Type string `json:"type"`
	Rate int    `json:"rate"`
}

// Session is a session's setup as the client sent it.
type Session struct {
	Instructions       string
	Voice              string
	TurnDetection      string
	Tools              []Tool
	Input, Output      Format
	TranscriptionModel string
}

// Event is one client event as the server read it. Only the fields of its
// type are set.
type Event struct {
	Type string
	// Audio is the decoded audio of input_audio_buffer.append.
	Audio []byte
	// Role and Text are the message of conversation.item.create.
	Role, Text string
	// CallID and Output are the function_call_output of
	// conversation.item.create.
	CallID, Output string
	// ItemID, ContentIndex and AudioEndMs are conversation.item.truncate's.
	ItemID       string
	ContentIndex int64
	AudioEndMs   int64
}

// Server accepts sessions. Its zero value is not usable; call New.
type Server struct {
	cfg      Config
	sessions chan *Conn
}

// New returns a Server for cfg.
func New(cfg Config) *Server {
	return &Server{cfg: cfg, sessions: make(chan *Conn, 16)}
}

// Conn is one session the server accepted and set up.
type Conn struct {
	ws *websocket.Conn
	// frames holds what the client sent after the setup, read as it comes
	// so that a close from the client is answered, as a provider answers
	// it, whether or not the test is reading.
	frames chan frame
	// Setup is the session.update that set the session up.
	Setup Session
	done  chan struct{}
}

type frame struct {
	data []byte
	err  error
}

// Accept returns the next session that was set up.
func (s *Server) Accept(ctx context.Context) (*Conn, error) {
	select {
	case c := <-s.sessions:
		return c, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// refusal returns the status and message that refuse r's handshake, or 0.
func (s *Server) refusal(r *http.Request) (int, string) {
	switch {
	case r.Header.Get("Authorization") != "Bearer "+s.cfg.Key:
		return http.StatusUnauthorized, "missing or wrong API key"
	case s.cfg.Status != 0:
		return s.cfg.Status, http.StatusText(s.cfg.Status)
	case r.URL.Path != "/realtime" || len(r.URL.Query()) != 1 || r.URL.Query().Get("model") != s.cfg.Model:
		return http.StatusBadRequest, "want GET /realtime?model=" + s.cfg.Model
	default:
		return 0, ""
	}
}

// ServeHTTP runs one session until the test drops it or the client goes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if status, message := s.refusal(r); status != 0 {
		http.Error(w, message, status)

		return
	}

	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}

	ws.SetReadLimit(-1)

	ctx, cancel := context.WithCancel(r.Context())
	c := &Conn{ws: ws, frames: make(chan frame, 64), done: make(chan struct{})}

	var reader sync.WaitGroup
	defer reader.Wait()
	defer cancel()
	defer func() { _ = ws.CloseNow() }()

	if err := c.open(ctx, s.cfg.Dialect); err != nil {
		return
	}

	reader.Go(func() { c.readAll(ctx) })

	select {
	case s.sessions <- c:
	case <-ctx.Done():
		return
	}

	select {
	case <-c.done:
	case <-ctx.Done():
	}
}

// open sends the events of a new session, then reads session.updates until
// one is valid, answering each invalid one with an error event, as the
// providers do.
func (c *Conn) open(ctx context.Context, d Dialect) error {
	for _, event := range []string{
		`{"event_id":"event_001","type":"session.created","session":{"id":"sess_001","type":"realtime","object":"realtime.session"}}`,
		`{"event_id":"event_002","type":"conversation.created","conversation":{"id":"conv_001","object":"realtime.conversation"}}`,
	} {
		if err := c.Send(ctx, event); err != nil {
			return err
		}
	}

	for {
		data, err := c.read(ctx)
		if err != nil {
			return err
		}

		setup, err := decodeUpdate(d, data)
		if err == nil {
			c.Setup = setup

			return c.Send(ctx, `{"event_id":"event_003","type":"session.updated","session":{"id":"sess_001","type":"realtime"}}`)
		}

		refusal, _ := json.Marshal(map[string]any{
			"type":  "error",
			"error": map[string]string{"type": "invalid_request_error", "code": "invalid_session", "message": err.Error()},
		})
		if err := c.Send(ctx, string(refusal)); err != nil {
			return err
		}
	}
}

type function struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type vad struct {
	Type string `json:"type"`
}

// decodeUpdate reads a session.update strictly in d's shape: a field d does
// not take is refused, as OpenAI refuses an unknown parameter.
func decodeUpdate(d Dialect, data []byte) (Session, error) {
	var update struct {
		Type    string          `json:"type"`
		Session json.RawMessage `json:"session"`
	}

	if err := strict(data, &update); err != nil {
		return Session{}, fmt.Errorf("want session.update first: %w", err)
	}
	if update.Type != "session.update" {
		return Session{}, fmt.Errorf("want session.update first, not %q", update.Type)
	}

	decode := decodeXAISession
	if d == OpenAI {
		decode = decodeOpenAISession
	}

	s, tools, err := decode(update.Session)
	if err != nil {
		return Session{}, err
	}

	for _, f := range tools {
		if f.Type != "function" || f.Name == "" {
			return Session{}, errors.New("a tool must be a function with a name")
		}
		s.Tools = append(s.Tools, Tool{Name: f.Name, Description: f.Description, Parameters: f.Parameters})
	}

	return s, nil
}

// decodeOpenAISession reads OpenAI's session: of type realtime, the voice
// under audio.output, turn detection and transcription under audio.input.
func decodeOpenAISession(data []byte) (Session, []function, error) {
	var session struct {
		Type         string     `json:"type"`
		Instructions string     `json:"instructions"`
		Tools        []function `json:"tools"`
		Audio        struct {
			Input struct {
				Format        Format `json:"format"`
				TurnDetection vad    `json:"turn_detection"`
				Transcription struct {
					Model string `json:"model"`
				} `json:"transcription"`
			} `json:"input"`
			Output struct {
				Format Format `json:"format"`
				Voice  string `json:"voice"`
			} `json:"output"`
		} `json:"audio"`
	}

	if err := strict(data, &session); err != nil {
		return Session{}, nil, err
	}
	if session.Type != "realtime" {
		return Session{}, nil, errors.New("session.type must be realtime")
	}

	in, out := session.Audio.Input, session.Audio.Output

	return Session{
		Instructions: session.Instructions, Voice: out.Voice, TurnDetection: in.TurnDetection.Type,
		Input: in.Format, Output: out.Format, TranscriptionModel: in.Transcription.Model,
	}, session.Tools, nil
}

// decodeXAISession reads xAI's session: the voice and turn detection at its
// top, the formats under audio, and an optional transcription model under
// audio.input, which the guide's OpenAI compatibility section names.
func decodeXAISession(data []byte) (Session, []function, error) {
	type side struct {
		Format Format `json:"format"`
	}

	var session struct {
		Instructions  string     `json:"instructions"`
		Voice         string     `json:"voice"`
		TurnDetection vad        `json:"turn_detection"`
		Tools         []function `json:"tools"`
		Audio         struct {
			Input struct {
				Format        Format `json:"format"`
				Transcription struct {
					Model string `json:"model"`
				} `json:"transcription"`
			} `json:"input"`
			Output side `json:"output"`
		} `json:"audio"`
	}

	if err := strict(data, &session); err != nil {
		return Session{}, nil, err
	}

	return Session{
		Instructions: session.Instructions, Voice: session.Voice, TurnDetection: session.TurnDetection.Type,
		Input: session.Audio.Input.Format, Output: session.Audio.Output.Format,
		TranscriptionModel: session.Audio.Input.Transcription.Model,
	}, session.Tools, nil
}

func strict(data []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	return dec.Decode(into)
}

func (c *Conn) read(ctx context.Context) ([]byte, error) {
	kind, data, err := c.ws.Read(ctx)
	if err != nil {
		return nil, err
	}

	if kind != websocket.MessageText {
		return nil, errors.New("a binary frame on a JSON transport")
	}

	return data, nil
}

// readAll reads the client's frames until the session ends, the last
// frame carrying why.
func (c *Conn) readAll(ctx context.Context) {
	for {
		data, err := c.read(ctx)
		select {
		case c.frames <- frame{data: data, err: err}:
		case <-ctx.Done():
			return
		}

		if err != nil {
			return
		}
	}
}

// clientEvent is every field of the client events the fake takes.
type clientEvent struct {
	Type         string  `json:"type"`
	Audio        *string `json:"audio"`
	ItemID       string  `json:"item_id"`
	ContentIndex *int64  `json:"content_index"`
	AudioEndMs   *int64  `json:"audio_end_ms"`
	Item         *item   `json:"item"`
}

type item struct {
	Type    string  `json:"type"`
	Role    string  `json:"role"`
	CallID  string  `json:"call_id"`
	Output  *string `json:"output"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// Next returns the next client event, checking its shape.
func (c *Conn) Next(ctx context.Context) (Event, error) {
	var f frame

	select {
	case f = <-c.frames:
	case <-ctx.Done():
		return Event{}, context.Cause(ctx)
	}

	if f.err != nil {
		return Event{}, f.err
	}

	var e clientEvent
	if err := strict(f.data, &e); err != nil {
		return Event{}, err
	}

	switch e.Type {
	case "input_audio_buffer.append":
		return appended(e)
	case "conversation.item.create":
		return created(e)
	case "conversation.item.truncate":
		return truncated(e)
	case "response.create", "response.cancel":
		return Event{Type: e.Type}, nil
	default:
		return Event{}, fmt.Errorf("unknown client event %q", e.Type)
	}
}

func appended(e clientEvent) (Event, error) {
	if e.Audio == nil {
		return Event{}, errors.New("append without audio")
	}

	audio, err := base64.StdEncoding.DecodeString(*e.Audio)
	if err != nil {
		return Event{}, err
	}

	return Event{Type: e.Type, Audio: audio}, nil
}

func created(e clientEvent) (Event, error) {
	switch it := e.Item; {
	case it == nil:
		return Event{}, errors.New("item.create without an item")
	case it.Type == "message" && len(it.Content) == 1 && it.Content[0].Type == "input_text":
		return Event{Type: e.Type, Role: it.Role, Text: it.Content[0].Text}, nil
	case it.Type == "function_call_output" && it.CallID != "" && it.Output != nil:
		return Event{Type: e.Type, CallID: it.CallID, Output: *it.Output}, nil
	default:
		return Event{}, fmt.Errorf("an item of type %q this fake does not take", it.Type)
	}
}

func truncated(e clientEvent) (Event, error) {
	if e.ItemID == "" || e.ContentIndex == nil || e.AudioEndMs == nil {
		return Event{}, errors.New("truncate needs item_id, content_index and audio_end_ms")
	}

	return Event{Type: e.Type, ItemID: e.ItemID, ContentIndex: *e.ContentIndex, AudioEndMs: *e.AudioEndMs}, nil
}

// Send sends one server event, as JSON text.
func (c *Conn) Send(ctx context.Context, event string) error {
	return c.ws.Write(ctx, websocket.MessageText, []byte(event))
}

// SendBinary sends a binary frame, which neither provider sends on the JSON
// transport.
func (c *Conn) SendBinary(ctx context.Context, data []byte) error {
	return c.ws.Write(ctx, websocket.MessageBinary, data)
}

// Drop ends the session from the server's side without a close
// handshake, as a provider that goes away does.
func (c *Conn) Drop() error {
	defer close(c.done)

	return c.ws.CloseNow()
}
