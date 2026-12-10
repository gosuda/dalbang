package http

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	nethttp "net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/port"
)

const (
	// maxRecordingBytes is port.MaxRecording of Audio.
	maxRecordingBytes = int64(port.MaxRecording/time.Second) * port.AudioSampleRate * 2
	// maxVoiceFrameBytes admits the longest frame a voice socket takes, a
	// second of audio; maxVoiceTextBytes bounds its text frames, which
	// carry small JSON objects.
	maxVoiceFrameBytes = port.AudioSampleRate * 2
	maxVoiceTextBytes  = 4 << 10
	// maxVoiceBacklogFrames bounds the frames a voice socket holds for a
	// conversation busy with what came before them, beside
	// maxRecordingBytes of their data: an utterance at its longest, in
	// pieces of 18 ms or more.
	maxVoiceBacklogFrames = 1 << 14
	// audioType is the media type of a recording: Audio as it is.
	audioType = "audio/pcm"
	// recordingWait bounds how long a dictation or voice memo waits for its
	// transcription, which outlasts the server's 30 s write timeout: the
	// speech adapter waits 2 minutes for a local CPU to transcribe five
	// minutes of speech, after the recording's upload.
	recordingWait = 5 * time.Minute
)

// errTextFrameTooLong ends a voice socket whose client sent a text frame
// past maxVoiceTextBytes with status 1009, as a frame past the read limit
// does.
var errTextFrameTooLong = errors.New("the client sent a text frame longer than 4 KiB")

// errVoiceBacklog ends a voice socket whose client sent more than its
// backlog holds while the conversation was busy.
var errVoiceBacklog = fmt.Errorf("the client sent more than one utterance while the conversation was busy: %w", port.ErrRateLimited)

type (
	transcriptionBody struct {
		Text string `json:"text"`
	}

	voiceMemoBody struct {
		Task port.TaskID `json:"task_id"`
		Text string      `json:"text"`
	}

	// voiceControlFrame is a client's text frame on a voice socket.
	voiceControlFrame struct {
		Type     string            `json:"type"`
		Reply    port.VoiceReplyID `json:"reply_id,omitempty"`
		PlayedMS int64             `json:"played_ms"`
	}

	voiceStateFrame struct {
		Type  string          `json:"type"`
		State port.VoiceState `json:"state"`
		Task  port.TaskID     `json:"task_id,omitempty"`
	}

	voiceReplyFrame struct {
		Type  string            `json:"type"`
		Reply port.VoiceReplyID `json:"reply_id"`
	}

	voiceDeniedFrame struct {
		Type     string          `json:"type"`
		Approval port.ApprovalID `json:"approval_id"`
	}
)

func (h *handler) voiceRoutes() []route {
	return []route{
		{nethttp.MethodPost, "/v1/speech/transcriptions", h.authenticated(h.dictate)},
		{nethttp.MethodPost, "/v1/bots/{id}/voice-memos", h.authenticated(h.postVoiceMemo)},
		{nethttp.MethodGet, "/v1/bots/{id}/voice", h.converse},
	}
}

func (h *handler) dictate(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	waitLonger(w, recordingWait)

	rec, err := readRecording(r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	text, err := h.app.Dictate(r.Context(), p, rec)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, transcriptionBody{Text: text})
}

func (h *handler) postVoiceMemo(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	waitLonger(w, recordingWait)

	rec, err := readRecording(r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	memo, err := h.app.PostVoiceMemo(r.Context(), p, port.BotID(r.PathValue("id")), rec)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, voiceMemoBody{Task: memo.Task, Text: memo.Text})
}

// readRecording reads an audio/pcm body. It reads a sample past the limit
// at most, so a longer body reaches the use case's check as too long
// without the server holding all of it.
func readRecording(r *nethttp.Request) (port.Recording, error) {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != audioType {
		return port.Recording{}, &port.InvalidError{Field: "content_type", Reason: "must be " + audioType}
	}

	audio, err := io.ReadAll(io.LimitReader(r.Body, maxRecordingBytes+2))
	if err != nil {
		return port.Recording{}, &port.InvalidError{Field: "audio", Reason: "must arrive whole"}
	}

	return port.Recording{Audio: audio}, nil
}

// converse serves GET /v1/bots/{id}/voice: one spoken conversation over a
// WebSocket, as docs/api.md describes its frames. The handshake, the auth
// message, the session-bound lifetime, the pings and the error frames and
// closes are those of viewScreen.
//
// The query parameter mode, pipeline or realtime, is required; any other
// value is refused before the upgrade with 400 and code invalid, field
// mode.
//
// From the client: a binary frame is the next piece of what the person
// says; a text frame is {"type":"end_of_speech"}, or
// {"type":"barge_in"|"played","reply_id":"...","played_ms":1200}. A text
// frame longer than 4 KiB closes the socket with status 1009, and any other
// frame gets an error frame with code invalid and a close.
//
// To the client: {"type":"state","state":"listening","task_id":"..."};
// {"type":"reply","reply_id":"..."} and then the reply's audio as binary
// frames; {"type":"reply_end","reply_id":"..."};
// {"type":"silence","reply_id":"..."}; {"type":"denied","approval_id":"..."}.
func (h *handler) converse(w nethttp.ResponseWriter, r *nethttp.Request) {
	setup, err := voiceSetup(r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	s, ok := h.openSocket(w, r, maxVoiceFrameBytes)
	if !ok {
		return
	}
	defer func() { _ = s.conn.CloseNow() }()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var wg sync.WaitGroup
	defer wg.Wait()

	v := &voiceSocket{s: s, ready: make(chan struct{}, 1)}

	wg.Go(func() {
		defer cancel()

		s.keepAlive(ctx)
	})
	wg.Go(func() {
		// A conversation busy with what came before learns of the overflow
		// only once it is done, so the socket ends now.
		if err := v.read(ctx); errors.Is(err, errVoiceBacklog) {
			s.end(ctx, "", err)
			cancel()
		}
	})

	err = h.app.Converse(ctx, s.principal, setup, v)

	if errors.Is(err, errTextFrameTooLong) {
		s.endOnce.Do(func() { _ = s.conn.Close(websocket.StatusMessageTooBig, "") })
	}

	s.end(ctx, "", err)
	cancel()
}

// voiceSetup reads the conversation's bot and its one mode parameter.
func voiceSetup(r *nethttp.Request) (port.VoiceSetup, error) {
	modes := r.URL.Query()["mode"]
	if len(modes) != 1 {
		return port.VoiceSetup{}, &port.InvalidError{Field: "mode", Reason: "must be given once"}
	}

	setup := port.VoiceSetup{Bot: port.BotID(r.PathValue("id")), Mode: port.VoiceMode(modes[0])}

	return setup, setup.Validate()
}

// voiceSocket is a voice socket as Converse's client: it converts the
// socket's frames to and from Converse's inputs and outputs. Its reader
// never waits for Converse, which can be busy for minutes with a
// transcription, since only a read takes the client's pongs in: the frames
// wait in a bounded backlog instead.
type voiceSocket struct {
	s *apiSocket
	// ready holds a token once backlog has a frame for Recv.
	ready chan struct{}
	mu    sync.Mutex
	// backlog holds what read read and Recv has not taken, and
	// backlogBytes the length of its data.
	// +checklocks:mu
	backlog []clientFrame
	// +checklocks:mu
	backlogBytes int
	// announced is the reply whose audio the binary frames carry now.
	// Converse sends one output at a time, so only Send uses it.
	announced port.VoiceReplyID
}

// clientFrame is one frame the client sent, or why none came.
type clientFrame struct {
	typ  websocket.MessageType
	data []byte
	err  error
}

// read reads the socket, which lets pongs in, and queues each frame for
// Recv, until the socket fails, which Recv then returns, or the backlog
// overflows, which read returns.
func (v *voiceSocket) read(ctx context.Context) error {
	for {
		typ, data, err := v.s.conn.Read(ctx)
		if err != nil {
			return v.queue(clientFrame{err: errGone})
		}

		if err := v.queue(clientFrame{typ: typ, data: data}); err != nil {
			return err
		}
	}
}

// queue adds f to the backlog, or fails with errVoiceBacklog when a frame
// is past its bounds. The socket's failure, its last, always goes in.
func (v *voiceSocket) queue(f clientFrame) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	if f.err == nil && (len(v.backlog) >= maxVoiceBacklogFrames || int64(v.backlogBytes+len(f.data)) > maxRecordingBytes) {
		return errVoiceBacklog
	}

	v.backlog = append(v.backlog, f)
	v.backlogBytes += len(f.data)

	select {
	case v.ready <- struct{}{}:
	default:
	}

	return nil
}

// next takes the oldest frame of the backlog, if there is one.
func (v *voiceSocket) next() (clientFrame, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if len(v.backlog) == 0 {
		return clientFrame{}, false
	}

	f := v.backlog[0]
	v.backlog[0] = clientFrame{}
	v.backlog = v.backlog[1:]
	v.backlogBytes -= len(f.data)

	return f, true
}

func (v *voiceSocket) Recv(ctx context.Context) (port.VoiceInput, error) {
	for {
		if f, ok := v.next(); ok {
			return f.input()
		}

		select {
		case <-v.ready:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

func (f clientFrame) input() (port.VoiceInput, error) {
	switch {
	case f.err != nil:
		return nil, f.err
	case f.typ == websocket.MessageBinary:
		return port.VoiceAudio{Audio: f.data}, nil
	case len(f.data) > maxVoiceTextBytes:
		return nil, errTextFrameTooLong
	}

	kind, err := messageType(f.typ, f.data)
	if err != nil {
		return nil, err
	}

	return controlInput(kind, f.data)
}

// controlInput reads a text frame of type kind.
func controlInput(kind string, data []byte) (port.VoiceInput, error) {
	var frame voiceControlFrame
	if err := decodeObject(bytes.NewReader(data), &frame); err != nil {
		return nil, err
	}

	if frame.PlayedMS > math.MaxInt64/int64(time.Millisecond) {
		return nil, &port.InvalidError{Field: "played_ms", Reason: "must be a time a reply can play"}
	}

	played := time.Duration(frame.PlayedMS) * time.Millisecond

	switch kind {
	case "end_of_speech":
		return port.VoiceEndOfSpeech{}, nil
	case "barge_in":
		return port.VoiceBargeIn{Reply: frame.Reply, Played: played}, nil
	case "played":
		return port.VoicePlayed{Reply: frame.Reply, Played: played}, nil
	default:
		return nil, &port.InvalidError{Field: "type", Reason: "must be end_of_speech, barge_in or played"}
	}
}

func (v *voiceSocket) Send(out port.VoiceOutput) error {
	// write bounds each frame by socketWriteTimeout, and fails on a socket
	// that has ended.
	ctx := context.Background()

	switch o := out.(type) {
	case port.VoiceStateChanged:
		return v.s.writeJSON(ctx, voiceStateFrame{Type: "state", State: o.State, Task: o.Task})
	case port.VoiceSpeech:
		if o.Reply != v.announced {
			if err := v.s.writeJSON(ctx, voiceReplyFrame{Type: "reply", Reply: o.Reply}); err != nil {
				return err
			}

			v.announced = o.Reply
		}

		return v.s.write(ctx, websocket.MessageBinary, o.Audio)
	case port.VoiceReplyEnd:
		return v.s.writeJSON(ctx, voiceReplyFrame{Type: "reply_end", Reply: o.Reply})
	case port.VoiceSilence:
		return v.s.writeJSON(ctx, voiceReplyFrame{Type: "silence", Reply: o.Reply})
	case port.VoiceDenied:
		return v.s.writeJSON(ctx, voiceDeniedFrame{Type: "denied", Approval: o.Approval})
	default:
		return fmt.Errorf("unknown voice output %T", out)
	}
}
