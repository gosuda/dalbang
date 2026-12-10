package realtime

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/port"
)

// session is one open realtime conversation. Recv and Send may run at once:
// the only state they share, the reply items, is under mu.
type session struct {
	conn    *websocket.Conn
	dialect dialect
	// stop stops the session from ending with the ctx of Dial.
	stop func() bool

	mu sync.Mutex
	// endedBy is the cause of the ctx of Dial once it ended the session.
	// +checklocks:mu
	endedBy error
	// pending is the failure of a reply whose usage Recv returned first;
	// the next Recv returns it.
	// +checklocks:mu
	pending port.RealtimeOutput
	// +checklocks:mu
	items map[port.RealtimeItemID]*reply
}

// reply is the audio state of one reply item: the content part its audio
// is in, which a truncation names, and a byte held back from a delta that
// ended inside a sample.
type reply struct {
	content int64
	held    []byte
}

var _ port.RealtimeSession = (*session)(nil)

// newSession returns the session on conn, which ends when life does.
func newSession(life context.Context, conn *websocket.Conn, d dialect) *session {
	s := &session{conn: conn, dialect: d, items: map[port.RealtimeItemID]*reply{}}
	s.stop = context.AfterFunc(life, func() {
		s.mu.Lock()
		s.endedBy = context.Cause(life)
		s.mu.Unlock()

		_ = conn.CloseNow()
	})

	return s
}

// Close ends the session with a normal closure, unless the ctx of Dial
// already ended it.
func (s *session) Close() error {
	if !s.stop() {
		return nil
	}

	return s.conn.Close(websocket.StatusNormalClosure, "")
}

// abort ends a session whose setup failed, without a closing handshake.
func (s *session) abort() {
	s.stop()
	_ = s.conn.CloseNow()
}

// awaitSetup consumes the events of a new session until the provider
// confirms its setup, and fails on an error event or anything else.
func (s *session) awaitSetup(ctx context.Context) error {
	for {
		kind, data, err := s.read(ctx)
		if err != nil {
			return err
		}

		switch {
		case kind == "session.updated":
			return nil
		case kind == "error":
			refusal, err := errorEvent(data)
			if err != nil {
				return err
			}

			return refusal
		case !s.dialect.isSilent(kind):
			return fmt.Errorf("%w: %q before the session was set up", ErrProtocol, kind)
		}
	}
}

// Recv returns the next output, consuming the documented events that report
// nothing an output holds.
func (s *session) Recv(ctx context.Context) (port.RealtimeOutput, error) {
	s.mu.Lock()
	pending := s.pending
	s.pending = nil
	s.mu.Unlock()

	if pending != nil {
		return pending, nil
	}

	for {
		kind, data, err := s.read(ctx)
		if err != nil {
			return nil, err
		}

		decode, ok := outputs[kind]

		switch {
		case ok:
			out, err := decode(s, data)
			if err != nil || out != nil {
				return out, err
			}
		case !s.dialect.isSilent(kind):
			return nil, fmt.Errorf("%w: unknown event %q", ErrProtocol, kind)
		}
	}
}

// read returns the type and body of the next event.
func (s *session) read(ctx context.Context) (string, []byte, error) {
	kind, data, err := s.conn.Read(ctx)
	if err != nil {
		return "", nil, s.ended(ctx, err)
	}

	if kind != websocket.MessageText {
		return "", nil, fmt.Errorf("%w: a binary frame; the session asked for JSON events", ErrProtocol)
	}

	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return "", nil, fmt.Errorf("%w: an event that is not a JSON object: %w", ErrProtocol, err)
	}

	if envelope.Type == "" {
		return "", nil, fmt.Errorf("%w: an event without a type", ErrProtocol)
	}

	return envelope.Type, data, nil
}

// ended reports a failed read or write: with the cause of the ctx that
// ended, or with why the session closed.
func (s *session) ended(ctx context.Context, err error) error {
	s.mu.Lock()
	endedBy := s.endedBy
	s.mu.Unlock()

	switch {
	case endedBy != nil:
		return endedBy
	case ctx.Err() != nil:
		return context.Cause(ctx)
	default:
		return fmt.Errorf("realtime: the session ended: %w", err)
	}
}

// Send sends in as the client events the provider documents for it.
func (s *session) Send(ctx context.Context, in port.RealtimeInput) error {
	events, err := s.clientEvents(in)
	if err != nil {
		return err
	}

	for _, event := range events {
		if err := s.write(ctx, event); err != nil {
			return err
		}
	}

	return nil
}

func (s *session) write(ctx context.Context, event []byte) error {
	if err := s.conn.Write(ctx, websocket.MessageText, event); err != nil {
		return s.ended(ctx, err)
	}

	return nil
}

type messageContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type systemMessage struct {
	Type    string           `json:"type"`
	Role    string           `json:"role"`
	Content []messageContent `json:"content"`
}

type functionCallOutput struct {
	Type   string          `json:"type"`
	CallID port.ToolCallID `json:"call_id"`
	Output string          `json:"output"`
}

type itemCreate struct {
	Type string `json:"type"`
	Item any    `json:"item"`
}

type bare struct {
	Type string `json:"type"`
}

// clientEvents returns the events that send in, encoded.
func (s *session) clientEvents(in port.RealtimeInput) ([][]byte, error) {
	var events []any

	var err error

	switch in := in.(type) {
	case port.RealtimeAudio:
		events, err = appendAudio(in)
	case port.RealtimeNote:
		events = note(in)
	case port.RealtimeToolResult:
		events = []any{
			itemCreate{Type: "conversation.item.create", Item: functionCallOutput{Type: "function_call_output", CallID: in.Call, Output: in.Output}},
			bare{Type: "response.create"},
		}
	case port.RealtimeTruncate:
		events, err = s.truncate(in)
	case port.RealtimeCancel:
		events = []any{bare{Type: "response.cancel"}}
	default:
		err = fmt.Errorf("realtime: no event sends %T", in)
	}

	if err != nil {
		return nil, err
	}

	encoded := make([][]byte, len(events))
	for i, e := range events {
		data, err := json.Marshal(e)
		if err != nil {
			return nil, fmt.Errorf("realtime: encode %T: %w", in, err)
		}
		encoded[i] = data
	}

	return encoded, nil
}

// appendAudio sends the person's audio, whole samples only.
func appendAudio(in port.RealtimeAudio) ([]any, error) {
	if len(in.Audio)%2 != 0 {
		return nil, &port.InvalidError{Field: "audio", Reason: "must be 16-bit PCM, two bytes a sample"}
	}

	return []any{struct {
		Type  string `json:"type"`
		Audio string `json:"audio"`
	}{Type: "input_audio_buffer.append", Audio: base64.StdEncoding.EncodeToString(in.Audio)}}, nil
}

// note adds a system message, then asks for a reply when it says to.
func note(in port.RealtimeNote) []any {
	events := []any{itemCreate{Type: "conversation.item.create", Item: systemMessage{
		Type: "message", Role: "system", Content: []messageContent{{Type: "input_text", Text: in.Text}},
	}}}
	if in.Respond {
		events = append(events, bare{Type: "response.create"})
	}

	return events
}

type truncateEvent struct {
	Type         string              `json:"type"`
	ItemID       port.RealtimeItemID `json:"item_id"`
	ContentIndex int64               `json:"content_index"`
	AudioEndMs   int64               `json:"audio_end_ms"`
}

// truncate cuts Item at the whole milliseconds of Heard, in the content part
// its audio came in.
func (s *session) truncate(in port.RealtimeTruncate) ([]any, error) {
	if in.Heard < 0 {
		return nil, &port.InvalidError{Field: "heard", Reason: "must not be negative"}
	}

	s.mu.Lock()
	r, ok := s.items[in.Item]
	s.mu.Unlock()

	if !ok {
		return nil, &port.InvalidError{Field: "item", Reason: "must name a reply whose audio this session received"}
	}

	return []any{truncateEvent{Type: "conversation.item.truncate", ItemID: in.Item, ContentIndex: r.content, AudioEndMs: in.Heard.Milliseconds()}}, nil
}

// outputs decodes each event that reports an output; nil with no error
// means the event held nothing to return yet.
var outputs = map[string]func(s *session, data []byte) (port.RealtimeOutput, error){
	"response.output_audio.delta":                           (*session).audioDelta,
	"response.output_audio.done":                            (*session).audioDone,
	"response.output_audio_transcript.done":                 speechDone,
	"conversation.item.input_audio_transcription.completed": personSaid,
	"input_audio_buffer.speech_started":                     speechStarted,
	"response.function_call_arguments.done":                 toolCall,
	"response.done":                                         (*session).replyDone,
	"error":                                                 refused,
}

func malformed(kind string, err error) error {
	return fmt.Errorf("%w: a malformed %s event: %w", ErrProtocol, kind, err)
}

var errNoItem = errors.New("no item_id")

// audioDelta yields the delta's whole samples, holding back a last odd byte
// for the item's next delta.
func (s *session) audioDelta(data []byte) (port.RealtimeOutput, error) {
	var e struct {
		ItemID       port.RealtimeItemID `json:"item_id"`
		ContentIndex int64               `json:"content_index"`
		Delta        []byte              `json:"delta"`
	}

	if err := json.Unmarshal(data, &e); err != nil {
		return nil, malformed("response.output_audio.delta", err)
	}

	if e.ItemID == "" {
		return nil, malformed("response.output_audio.delta", errNoItem)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	r, ok := s.items[e.ItemID]
	if !ok {
		r = &reply{}
		s.items[e.ItemID] = r
	}

	r.content = e.ContentIndex
	audio := append(append(make([]byte, 0, len(r.held)+len(e.Delta)), r.held...), e.Delta...)
	whole := len(audio) &^ 1
	r.held = audio[whole:]

	if whole == 0 {
		return nil, nil
	}

	return port.RealtimeSpeech{Item: e.ItemID, Audio: port.Audio(audio[:whole])}, nil
}

// audioDone refuses a reply whose audio ended inside a sample.
func (s *session) audioDone(data []byte) (port.RealtimeOutput, error) {
	var e struct {
		ItemID port.RealtimeItemID `json:"item_id"`
	}

	if err := json.Unmarshal(data, &e); err != nil {
		return nil, malformed("response.output_audio.done", err)
	}

	if e.ItemID == "" {
		return nil, malformed("response.output_audio.done", errNoItem)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if r, ok := s.items[e.ItemID]; ok && len(r.held) != 0 {
		return nil, fmt.Errorf("%w: the audio of %q ended inside a sample", ErrProtocol, e.ItemID)
	}

	return nil, nil
}

func speechDone(_ *session, data []byte) (port.RealtimeOutput, error) {
	var e struct {
		ItemID     port.RealtimeItemID `json:"item_id"`
		Transcript string              `json:"transcript"`
	}

	if err := json.Unmarshal(data, &e); err != nil {
		return nil, malformed("response.output_audio_transcript.done", err)
	}

	if e.ItemID == "" {
		return nil, malformed("response.output_audio_transcript.done", errNoItem)
	}

	return port.RealtimeSpeechDone{Item: e.ItemID, Transcript: e.Transcript}, nil
}

func personSaid(_ *session, data []byte) (port.RealtimeOutput, error) {
	var e struct {
		ItemID     port.RealtimeItemID `json:"item_id"`
		Transcript string              `json:"transcript"`
	}

	if err := json.Unmarshal(data, &e); err != nil {
		return nil, malformed("conversation.item.input_audio_transcription.completed", err)
	}

	if e.ItemID == "" {
		return nil, malformed("conversation.item.input_audio_transcription.completed", errNoItem)
	}

	return port.RealtimePersonSaid{Item: e.ItemID, Text: e.Transcript}, nil
}

func speechStarted(_ *session, data []byte) (port.RealtimeOutput, error) {
	var e struct{}
	if err := json.Unmarshal(data, &e); err != nil {
		return nil, malformed("input_audio_buffer.speech_started", err)
	}

	return port.RealtimeSpeechStarted{}, nil
}

func toolCall(_ *session, data []byte) (port.RealtimeOutput, error) {
	var e struct {
		CallID    port.ToolCallID `json:"call_id"`
		Name      port.ToolName   `json:"name"`
		Arguments string          `json:"arguments"`
	}

	const kind = "response.function_call_arguments.done"

	switch err := json.Unmarshal(data, &e); {
	case err != nil:
		return nil, malformed(kind, err)
	case e.CallID == "" || e.Name == "":
		return nil, malformed(kind, errors.New("no call_id or name"))
	case !jsontext.Value(e.Arguments).IsValid():
		return nil, malformed(kind, errors.New("arguments that are not JSON"))
	}

	return port.RealtimeToolCall{Call: e.CallID, Name: e.Name, Arguments: []byte(e.Arguments)}, nil
}

// replyDone returns the tokens of one finished reply; xAI may leave a
// reply's usage out, and then there is nothing to count. A reply that
// failed is RealtimeReplyFailed, after its usage when it has one.
func (s *session) replyDone(data []byte) (port.RealtimeOutput, error) {
	var e struct {
		Response struct {
			Status string `json:"status"`
			Usage  *struct {
				InputTokens       int64 `json:"input_tokens"`
				OutputTokens      int64 `json:"output_tokens"`
				InputTokenDetails struct {
					CachedTokens int64 `json:"cached_tokens"`
				} `json:"input_token_details"`
			} `json:"usage"`
		} `json:"response"`
	}

	const kind = "response.done"

	if err := json.Unmarshal(data, &e); err != nil {
		return nil, malformed(kind, err)
	}

	var failed port.RealtimeOutput
	if e.Response.Status == "failed" {
		failed = port.RealtimeReplyFailed{}
	}

	u := e.Response.Usage
	if u == nil {
		return failed, nil
	}

	if u.InputTokens < 0 || u.OutputTokens < 0 || u.InputTokenDetails.CachedTokens < 0 || u.InputTokenDetails.CachedTokens > u.InputTokens {
		return nil, malformed(kind, errors.New("token counts that are negative or cache more than the input"))
	}

	s.mu.Lock()
	s.pending = failed
	s.mu.Unlock()

	return port.TokenUsage{Input: u.InputTokens, CachedInput: u.InputTokenDetails.CachedTokens, Output: u.OutputTokens}, nil
}

// refused is an error event during the session, which refuses one input
// and leaves the session open.
func refused(_ *session, data []byte) (port.RealtimeOutput, error) {
	e, err := errorEvent(data)
	if err != nil {
		return nil, err
	}

	return port.RealtimeRefused{Code: e.Code}, nil
}

// errorEvent decodes the provider's error event.
func errorEvent(data []byte) (*ProviderError, error) {
	var e struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}

	if err := json.Unmarshal(data, &e); err != nil {
		return nil, malformed("error", err)
	}

	if e.Error.Type == "" {
		return nil, malformed("error", errors.New("no error type"))
	}

	return &ProviderError{Type: e.Error.Type, Code: e.Error.Code, Message: e.Error.Message}, nil
}
