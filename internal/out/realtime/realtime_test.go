package realtime_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/fake/realtimeserver"
	"gosuda.org/dalbang/internal/out/realtime"
	"gosuda.org/dalbang/internal/port"
)

type provider struct {
	ref  port.ModelRef
	fake realtimeserver.Dialect
	// transcription is the transcription model the provider needs, or none.
	transcription string
	// silent is an event of the provider's list that reports nothing.
	silent string
}

var providers = []provider{
	{port.ModelRef{Provider: port.ProviderXAI, ID: "grok-voice-3.0"}, realtimeserver.XAI, "", "conversation.item.input_audio_transcription.updated"},
	{port.ModelRef{Provider: port.ProviderOpenAI, ID: "gpt-realtime-2.1"}, realtimeserver.OpenAI, "gpt-4o-transcribe", "rate_limits.updated"},
}

// rig is one realtime adapter dialled into a fake of its provider.
type rig struct {
	rt      *realtime.Realtime
	fake    *realtimeserver.Server
	key     string
	cfg     realtime.Config
	baseURL string
}

func newRig(t *testing.T, p provider, status int) rig {
	t.Helper()

	key := rand.Text()
	fake := realtimeserver.New(realtimeserver.Config{Dialect: p.fake, Key: key, Model: p.ref.ID, Status: status})
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	cfg := realtime.Config{Model: p.ref, APIKey: key, BaseURL: srv.URL, Voice: "ara-" + rand.Text()[:5], TranscriptionModel: p.transcription}

	rt, err := realtime.New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	return rig{rt: rt, fake: fake, key: key, cfg: cfg, baseURL: srv.URL}
}

func (r rig) dial(t *testing.T, setup port.RealtimeSetup) (port.RealtimeSession, *realtimeserver.Conn) {
	t.Helper()

	s, err := r.rt.Dial(t.Context(), setup)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	conn, err := r.fake.Accept(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	return s, conn
}

func send(t *testing.T, conn *realtimeserver.Conn, format string, args ...any) {
	t.Helper()

	if err := conn.Send(t.Context(), fmt.Sprintf(format, args...)); err != nil {
		t.Fatal(err)
	}
}

func next(t *testing.T, conn *realtimeserver.Conn) realtimeserver.Event {
	t.Helper()

	e, err := conn.Next(t.Context())
	if err != nil {
		t.Fatalf("the provider read: %v", err)
	}

	return e
}

func recv(t *testing.T, s port.RealtimeSession) port.RealtimeOutput {
	t.Helper()

	out, err := s.Recv(t.Context())
	if err != nil {
		t.Fatalf("Recv: %v", err)
	}

	return out
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)

	return b
}

func randInt(t *testing.T, n int) int {
	t.Helper()

	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		t.Fatal(err)
	}

	return int(v.Int64())
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// TestSession runs one conversation through each provider's wire: setup,
// audio both ways, a note, a tool call and its result, barge-in and its
// truncation, cancel, the person's transcript, usage, a documented event
// that reports nothing, an unknown event and an error event.
func TestSession(t *testing.T) {
	for _, p := range providers {
		t.Run(string(p.ref.Provider), func(t *testing.T) {
			r := newRig(t, p, 0)
			setup := port.RealtimeSetup{
				Instructions: "You are Ada. " + rand.Text(),
				Tools: []port.ToolSpec{
					{Name: "hand_off", Description: "Hand the task to the agent.", Parameters: json.RawMessage(`{"type":"object","properties":{"task":{"type":"string"}},"required":["task"]}`)},
					{Name: "stop_task", Description: "Stop the task.", Parameters: json.RawMessage(`{"type":"object"}`)},
				},
			}

			s, conn := r.dial(t, setup)
			wantSetup(t, conn.Setup, setup, r.cfg)

			personSpeaks(t, s, conn)
			replySpoken(t, s, conn)
			toolCalled(t, s, conn)
			bargeIn(t, s, conn, p.silent)
			lastEvents(t, s, conn)
		})
	}
}

// personSpeaks: the person's audio and a note go out exactly as given.
func personSpeaks(t *testing.T, s port.RealtimeSession, conn *realtimeserver.Conn) {
	t.Helper()

	heard := randomBytes(4800)
	if err := s.Send(t.Context(), port.RealtimeAudio{Audio: heard}); err != nil {
		t.Fatal(err)
	}
	if e := next(t, conn); e.Type != "input_audio_buffer.append" || !bytes.Equal(e.Audio, heard) {
		t.Errorf("append %q of %d bytes, want the %d given", e.Type, len(e.Audio), len(heard))
	}

	note := "The agent finished: " + rand.Text()
	if err := s.Send(t.Context(), port.RealtimeNote{Text: note, Respond: true}); err != nil {
		t.Fatal(err)
	}
	if e := next(t, conn); e.Type != "conversation.item.create" || e.Role != "system" || e.Text != note {
		t.Errorf("note sent as %+v, want a system message holding %q", e, note)
	}
	if e := next(t, conn); e.Type != "response.create" {
		t.Errorf("after a note that asks for a reply: %q, want response.create", e.Type)
	}
}

// replySpoken: the reply's audio arrives in deltas that split samples, one
// of them past coder/websocket's default 32 KiB read limit, and comes out
// unchanged in whole samples, then done with its transcript.
func replySpoken(t *testing.T, s port.RealtimeSession, conn *realtimeserver.Conn) {
	t.Helper()

	reply := randomBytes(3 + 48000 + 5)
	start := 0

	var spoken []byte

	for i, end := range []int{3, 3 + 48000, len(reply)} {
		send(t, conn, `{"event_id":"e%d","type":"response.output_audio.delta","response_id":"resp_1","item_id":"msg_8","output_index":0,"content_index":1,"delta":%q}`, i, b64(reply[start:end]))
		start = end

		out, ok := recv(t, s).(port.RealtimeSpeech)
		if !ok || out.Item != "msg_8" || len(out.Audio)%2 != 0 {
			t.Fatalf("delta %d gave %+v, want whole samples of msg_8", i, out)
		}
		spoken = append(spoken, out.Audio...)
	}

	if !bytes.Equal(spoken, reply) {
		t.Errorf("the reply's audio came out as %d bytes, want the %d sent unchanged", len(spoken), len(reply))
	}

	send(t, conn, `{"type":"response.output_audio.done","response_id":"resp_1","item_id":"msg_8","output_index":0,"content_index":1}`)
	send(t, conn, `{"type":"response.output_audio_transcript.done","response_id":"resp_1","item_id":"msg_8","output_index":0,"content_index":1,"transcript":"Done, it is booked."}`)
	if out := recv(t, s); out != (port.RealtimeSpeechDone{Item: "msg_8", Transcript: "Done, it is booked."}) {
		t.Errorf("after the audio: %+v, want the speech done with its transcript", out)
	}

	send(t, conn, `{"type":"response.done","response":{"id":"resp_1","status":"completed"}}`)
}

// toolCalled: a tool call comes out as sent, and its result goes back with
// a request to go on.
func toolCalled(t *testing.T, s port.RealtimeSession, conn *realtimeserver.Conn) {
	t.Helper()

	send(t, conn, `{"type":"response.function_call_arguments.done","response_id":"resp_2","item_id":"fc_9","output_index":0,"call_id":"call_1","name":"hand_off","arguments":"{\"task\":\"book a table\"}"}`)
	call, ok := recv(t, s).(port.RealtimeToolCall)
	if !ok || call.Call != "call_1" || call.Name != "hand_off" || string(call.Arguments) != `{"task":"book a table"}` {
		t.Errorf("tool call %+v, want hand_off call_1 with its arguments as sent", call)
	}

	result := `{"task_id":"` + rand.Text() + `"}`
	if err := s.Send(t.Context(), port.RealtimeToolResult{Call: "call_1", Output: result}); err != nil {
		t.Fatal(err)
	}
	if e := next(t, conn); e.CallID != "call_1" || e.Output != result {
		t.Errorf("tool result sent as %+v, want call_1 with %s", e, result)
	}
	if e := next(t, conn); e.Type != "response.create" {
		t.Errorf("after a tool result: %q, want response.create", e.Type)
	}
}

// bargeIn: a documented event that reports nothing is consumed; the person
// speaking over the reply comes out as a barge-in; the reply is cut where
// they stopped hearing it, in its content part, and cancelled.
func bargeIn(t *testing.T, s port.RealtimeSession, conn *realtimeserver.Conn, silent string) {
	t.Helper()

	send(t, conn, `{"type":%q}`, silent)
	send(t, conn, `{"event_id":"event_1516","type":"input_audio_buffer.speech_started","item_id":"msg_10","audio_start_ms":220}`)
	if out := recv(t, s); out != (port.RealtimeSpeechStarted{}) {
		t.Errorf("after speech started: %+v, want the barge-in", out)
	}

	if err := s.Send(t.Context(), port.RealtimeTruncate{Item: "msg_8", Heard: 1234*time.Millisecond + 999*time.Microsecond}); err != nil {
		t.Fatal(err)
	}
	if e := next(t, conn); e.Type != "conversation.item.truncate" || e.ItemID != "msg_8" || e.ContentIndex != 1 || e.AudioEndMs != 1234 {
		t.Errorf("truncate sent as %+v, want msg_8, content 1, 1234 ms", e)
	}

	if err := s.Send(t.Context(), port.RealtimeCancel{}); err != nil {
		t.Fatal(err)
	}
	if e := next(t, conn); e.Type != "response.cancel" {
		t.Errorf("cancel sent as %q", e.Type)
	}
}

// lastEvents: the person's transcript; a reply without usage, as xAI's
// example has, counts nothing and the next one with usage counts it; an
// unknown event fails Recv; an error event refuses one input and the
// session goes on.
func lastEvents(t *testing.T, s port.RealtimeSession, conn *realtimeserver.Conn) {
	t.Helper()

	send(t, conn, `{"event_id":"event_2122","type":"conversation.item.input_audio_transcription.completed","item_id":"msg_10","transcript":"Stop, wait.","content_index":0}`)
	if out := recv(t, s); out != (port.RealtimePersonSaid{Item: "msg_10", Text: "Stop, wait."}) {
		t.Errorf("after the person's transcript: %+v", out)
	}

	send(t, conn, `{"event_id":"event_3132","type":"response.done","response":{"id":"resp_3","object":"realtime.response","status":"cancelled"}}`)
	send(t, conn, `{"type":"response.done","response":{"id":"resp_2","status":"completed","usage":{"total_tokens":1700,"input_tokens":1500,"output_tokens":200,"input_token_details":{"cached_tokens":1024,"text_tokens":500,"audio_tokens":1000}}}}`)
	if out := recv(t, s); out != (port.TokenUsage{Input: 1500, CachedInput: 1024, Output: 200}) {
		t.Errorf("usage %+v, want 1500 in, 1024 of them cached, 200 out", out)
	}

	send(t, conn, `{"type":"response.audio_delta_v9","delta":"AAAA"}`)
	if _, err := s.Recv(t.Context()); !errors.Is(err, realtime.ErrProtocol) {
		t.Errorf("an unknown event: %v, want a protocol error", err)
	}

	send(t, conn, `{"event_id":"event_err01","type":"error","error":{"type":"invalid_request_error","code":"invalid_audio_format","message":"Audio format not supported."}}`)
	if out := recv(t, s); out != (port.RealtimeRefused{Code: "invalid_audio_format"}) {
		t.Errorf("an error event: %+v, want the refusal with its code", out)
	}

	send(t, conn, `{"type":"input_audio_buffer.speech_started","item_id":"msg_11","audio_start_ms":900}`)
	if out := recv(t, s); out != (port.RealtimeSpeechStarted{}) {
		t.Errorf("after a refusal: %+v, want the session going on", out)
	}
}

// wantSetup checks that the provider got setup's instructions and exactly
// its tools, with server VAD and PCM at 24 kHz both ways.
func wantSetup(t *testing.T, got realtimeserver.Session, setup port.RealtimeSetup, cfg realtime.Config) {
	t.Helper()

	pcm := realtimeserver.Format{Type: "audio/pcm", Rate: port.AudioSampleRate}
	if got.Instructions != setup.Instructions || got.Voice != cfg.Voice || got.TurnDetection != "server_vad" ||
		got.Input != pcm || got.Output != pcm || got.TranscriptionModel != cfg.TranscriptionModel {
		t.Errorf("session set up as %+v, want the instructions, voice %q, server VAD, PCM 24 kHz and transcription %q", got, cfg.Voice, cfg.TranscriptionModel)
	}

	wantTools(t, got.Tools, setup.Tools)
}

// wantTools checks that the session offers exactly want.
func wantTools(t *testing.T, got []realtimeserver.Tool, want []port.ToolSpec) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("the session offers %d tools, want exactly the %d of the setup", len(got), len(want))
	}

	for i, tool := range got {
		w := want[i]
		if tool.Name != string(w.Name) || tool.Description != w.Description || !jsonEqual(t, tool.Parameters, w.Parameters) {
			t.Errorf("tool %d offered as %+v, want %+v", i, tool, w)
		}
	}
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()

	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}

	return fmt.Sprint(x) == fmt.Sprint(y)
}

// TestSession_xAITranscription: a transcription model set for xAI, whose
// grok-transcribe adds live updates, reaches the session; without one none
// is sent, as TestSession's setup shows.
func TestSession_xAITranscription(t *testing.T) {
	p := providers[0]
	p.transcription = "grok-transcribe"

	_, conn := newRig(t, p, 0).dial(t, port.RealtimeSetup{})
	if conn.Setup.TranscriptionModel != "grok-transcribe" {
		t.Errorf("transcription model %q, want grok-transcribe", conn.Setup.TranscriptionModel)
	}
}

// TestRecv_failedReply: a reply that failed is RealtimeReplyFailed, after
// its usage when it has one, so the tokens still count and the caller
// learns the reply will not finish.
func TestRecv_failedReply(t *testing.T) {
	r := newRig(t, providers[1], 0)
	s, conn := r.dial(t, port.RealtimeSetup{})

	send(t, conn, `{"type":"response.done","response":{"id":"resp_1","status":"failed","usage":{"input_tokens":10,"output_tokens":2}}}`)
	if out := recv(t, s); out != (port.TokenUsage{Input: 10, Output: 2}) {
		t.Errorf("a failed reply with usage: %+v, want its usage first", out)
	}
	if out := recv(t, s); out != (port.RealtimeReplyFailed{}) {
		t.Errorf("after a failed reply's usage: %+v, want the reply failed", out)
	}

	send(t, conn, `{"type":"response.done","response":{"id":"resp_2","status":"failed"}}`)
	if out := recv(t, s); out != (port.RealtimeReplyFailed{}) {
		t.Errorf("a failed reply without usage: %+v, want the reply failed", out)
	}

	send(t, conn, `{"type":"input_audio_buffer.speech_started"}`)
	if out := recv(t, s); out != (port.RealtimeSpeechStarted{}) {
		t.Errorf("after the failure: %+v, want the session going on", out)
	}
}

// TestSession_noTools: a setup without tools offers none, rather than
// leaving the provider's own.
func TestSession_noTools(t *testing.T) {
	for _, p := range providers {
		r := newRig(t, p, 0)
		_, conn := r.dial(t, port.RealtimeSetup{Instructions: "hi"})

		if len(conn.Setup.Tools) != 0 {
			t.Errorf("%s: a setup without tools offered %+v", p.ref.Provider, conn.Setup.Tools)
		}
	}
}

// TestSession_audioProperty splits random replies into random deltas, odd
// ones included: every output is whole samples and together they are the
// reply; Truncate sends Heard in whole milliseconds, floored, whatever it
// is.
func TestSession_audioProperty(t *testing.T) {
	r := newRig(t, providers[0], 0)
	s, conn := r.dial(t, port.RealtimeSetup{})

	for run := range 200 {
		item := fmt.Sprintf("msg_%d", run)
		reply := randomBytes(2 * (1 + randInt(t, 200)))

		for rest := reply; len(rest) > 0; {
			n := min(1+randInt(t, 9), len(rest))
			send(t, conn, `{"type":"response.output_audio.delta","item_id":%q,"content_index":0,"delta":%q}`, item, b64(rest[:n]))
			rest = rest[n:]
		}

		send(t, conn, `{"type":"response.output_audio.done","item_id":%q}`, item)
		send(t, conn, `{"type":"response.output_audio_transcript.done","item_id":%q,"transcript":""}`, item)

		if got := spokenUntilDone(t, s, item); !bytes.Equal(got, reply) {
			t.Fatalf("run %d: %d bytes out, want the %d sent", run, len(got), len(reply))
		}

		heard := time.Duration(randInt(t, 1<<40))
		if err := s.Send(t.Context(), port.RealtimeTruncate{Item: port.RealtimeItemID(item), Heard: heard}); err != nil {
			t.Fatal(err)
		}
		if e := next(t, conn); e.AudioEndMs != int64(heard)/1_000_000 {
			t.Fatalf("Heard %d ns sent as %d ms", int64(heard), e.AudioEndMs)
		}
	}
}

// spokenUntilDone returns the audio of item up to its speech done, failing
// on a speech output that is not whole samples.
func spokenUntilDone(t *testing.T, s port.RealtimeSession, item string) []byte {
	t.Helper()

	var got []byte

	for {
		out := recv(t, s)

		speech, ok := out.(port.RealtimeSpeech)
		if !ok {
			if out != (port.RealtimeSpeechDone{Item: port.RealtimeItemID(item)}) {
				t.Fatalf("%+v, want the speech done of %s", out, item)
			}

			return got
		}

		if len(speech.Audio) == 0 || len(speech.Audio)%2 != 0 {
			t.Fatalf("a speech output of %d bytes", len(speech.Audio))
		}
		got = append(got, speech.Audio...)
	}
}

// TestRecv_malformed: each event a provider could garble fails Recv with a
// protocol error rather than being skipped.
func TestRecv_malformed(t *testing.T) {
	cases := map[string]string{
		"not JSON":              `{"type":"response.output_audio.delta",`,
		"no type":               `{"item_id":"msg_1"}`,
		"delta not base64":      `{"type":"response.output_audio.delta","item_id":"msg_1","delta":"%%%"}`,
		"delta without item":    `{"type":"response.output_audio.delta","delta":"AAAA"}`,
		"arguments not JSON":    `{"type":"response.function_call_arguments.done","call_id":"c","name":"n","arguments":"{task"}`,
		"call without name":     `{"type":"response.function_call_arguments.done","call_id":"c","arguments":"{}"}`,
		"transcript wrong type": `{"type":"conversation.item.input_audio_transcription.completed","item_id":"m","transcript":7}`,
		"usage negative":        `{"type":"response.done","response":{"usage":{"input_tokens":-1}}}`,
		"error without type":    `{"type":"error","error":{"message":"x"}}`,
	}

	for name, event := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, providers[1], 0)
			s, conn := r.dial(t, port.RealtimeSetup{})
			send(t, conn, "%s", event)

			if out, err := s.Recv(t.Context()); !errors.Is(err, realtime.ErrProtocol) {
				t.Errorf("Recv = %+v, %v; want a protocol error", out, err)
			}
		})
	}

	t.Run("audio ending inside a sample", func(t *testing.T) {
		r := newRig(t, providers[0], 0)
		s, conn := r.dial(t, port.RealtimeSetup{})
		send(t, conn, `{"type":"response.output_audio.delta","item_id":"m","delta":%q}`, b64([]byte{1, 2, 3}))
		send(t, conn, `{"type":"response.output_audio.done","item_id":"m"}`)

		if out := recv(t, s); len(out.(port.RealtimeSpeech).Audio) != 2 {
			t.Fatalf("first output %+v, want one whole sample", out)
		}
		if _, err := s.Recv(t.Context()); !errors.Is(err, realtime.ErrProtocol) {
			t.Errorf("done with a byte held: %v, want a protocol error", err)
		}
	})

	t.Run("binary frame", func(t *testing.T) {
		r := newRig(t, providers[0], 0)
		s, conn := r.dial(t, port.RealtimeSetup{})
		if err := conn.SendBinary(t.Context(), []byte{0, 1}); err != nil {
			t.Fatal(err)
		}

		if _, err := s.Recv(t.Context()); !errors.Is(err, realtime.ErrProtocol) {
			t.Errorf("a binary frame: %v, want a protocol error", err)
		}
	})
}

// TestSend_refusals: audio holding half a sample, a negative Heard, and a
// truncation of a reply the session never received are refused before
// anything is sent.
func TestSend_refusals(t *testing.T) {
	r := newRig(t, providers[0], 0)
	s, _ := r.dial(t, port.RealtimeSetup{})

	for _, in := range []port.RealtimeInput{
		port.RealtimeAudio{Audio: []byte{1, 2, 3}},
		port.RealtimeTruncate{Item: "msg_1", Heard: time.Second},
		port.RealtimeTruncate{Item: "msg_1", Heard: -time.Millisecond},
	} {
		if err := s.Send(t.Context(), in); !errors.As(err, new(*port.InvalidError)) {
			t.Errorf("Send(%+v) = %v, want an invalid input error", in, err)
		}
	}
}

// TestDial_unavailable: overload, rate limits and an unreachable provider
// are unavailable, and no error quotes the key.
func TestDial_unavailable(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		r := newRig(t, providers[0], status)
		_, err := r.rt.Dial(t.Context(), port.RealtimeSetup{})
		if !errors.Is(err, port.ErrUnavailable) || strings.Contains(err.Error(), r.key) {
			t.Errorf("handshake answered %d: %v, want unavailable, without the key", status, err)
		}
	}

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	cfg := realtime.Config{Model: providers[0].ref, APIKey: rand.Text(), BaseURL: closed.URL}
	rt, err := realtime.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Dial(t.Context(), port.RealtimeSetup{}); !errors.Is(err, port.ErrUnavailable) || strings.Contains(err.Error(), cfg.APIKey) {
		t.Errorf("unreachable provider: %v, want unavailable, without the key", err)
	}
}

// TestDial_refused: a refused key is internal and not quoted; an ended ctx
// gives its cause.
func TestDial_refused(t *testing.T) {
	r := newRig(t, providers[0], 0)

	wrongKey := r.cfg
	wrongKey.APIKey = rand.Text()
	rt, err := realtime.New(wrongKey)
	if err != nil {
		t.Fatal(err)
	}

	_, err = rt.Dial(t.Context(), port.RealtimeSetup{})
	if code, _ := port.Classify(err); err == nil || code != port.CodeInternal || strings.Contains(err.Error(), wrongKey.APIKey) {
		t.Errorf("a refused key: %v, want an internal error without the key", err)
	}

	cause := errors.New("the person left")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(cause)
	if _, err := r.rt.Dial(ctx, port.RealtimeSetup{}); !errors.Is(err, cause) {
		t.Errorf("an ended ctx: %v, want its cause", err)
	}
}

// TestDial_refusedSetup: a provider that refuses the setup keeps its
// defaults, so Dial must not return its session. The xAI fake refuses
// OpenAI's shape.
func TestDial_refusedSetup(t *testing.T) {
	key := rand.Text()
	mismatch := realtimeserver.New(realtimeserver.Config{Dialect: realtimeserver.XAI, Key: key, Model: providers[1].ref.ID})
	srv := httptest.NewServer(mismatch)
	defer srv.Close()

	rt, err := realtime.New(realtime.Config{Model: providers[1].ref, APIKey: key, BaseURL: srv.URL, TranscriptionModel: "gpt-4o-transcribe"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Dial(t.Context(), port.RealtimeSetup{}); !errors.As(err, new(*realtime.ProviderError)) {
		t.Errorf("a refused setup: %v, want the provider's error", err)
	}
}

// TestSession_endsWithCtx: the ctx of Dial bounds the session, and Recv
// then fails with its cause; a session the provider closes fails Recv.
func TestSession_endsWithCtx(t *testing.T) {
	r := newRig(t, providers[1], 0)

	ctx, cancel := context.WithCancelCause(t.Context())
	s, err := r.rt.Dial(ctx, port.RealtimeSetup{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err := r.fake.Accept(t.Context()); err != nil {
		t.Fatal(err)
	}

	cause := errors.New("the conversation ended")
	cancel(cause)

	if _, err := s.Recv(t.Context()); !errors.Is(err, cause) {
		t.Errorf("Recv after the session's ctx ended: %v, want its cause", err)
	}

	s2, conn := r.dial(t, port.RealtimeSetup{})
	if err := conn.Drop(); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Recv(t.Context()); err == nil || errors.Is(err, realtime.ErrProtocol) {
		t.Errorf("Recv after the provider closed: %v, want the session's end", err)
	}
}

// TestConfig_Validate refuses a config whose sessions could not work,
// naming the field.
func TestConfig_Validate(t *testing.T) {
	cases := []struct {
		field string
		cfg   realtime.Config
	}{
		{"model", realtime.Config{Model: port.ModelRef{Provider: port.ProviderAnthropic, ID: "claude-opus-5-5"}, APIKey: "k"}},
		{"model", realtime.Config{Model: port.ModelRef{Provider: port.ProviderXAI}, APIKey: "k"}},
		{"api_key", realtime.Config{Model: providers[0].ref}},
		{"transcription_model", realtime.Config{Model: providers[1].ref, APIKey: "k"}},
		{"base_url", realtime.Config{Model: providers[0].ref, APIKey: "k", BaseURL: "wss://api.x.ai/v1"}},
	}

	for _, tc := range cases {
		field, ok := errors.AsType[*realtime.FieldError](tc.cfg.Validate())
		if !ok || field.Field != tc.field {
			t.Errorf("config %+v: %v, want a FieldError for %s", tc.cfg, tc.cfg.Validate(), tc.field)
		}
	}

	for _, p := range providers {
		if err := (realtime.Config{Model: p.ref, APIKey: "k", TranscriptionModel: p.transcription}).Validate(); err != nil {
			t.Errorf("%s with its defaults: %v", p.ref.Provider, err)
		}
	}
}

// Event types of a session's replies.
const (
	itemCreate     = "conversation.item.create"
	responseCreate = "response.create"
	replyBegan     = `{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`
)

func replyEnded(status string) string {
	return fmt.Sprintf(`{"type":"response.done","response":{"id":"resp_1","status":%q}}`, status)
}

// replyRig plays the provider's part in the replies of a session, whose one
// rule here is that a reply under way refuses a second response.create: the
// test hands the session the provider's events and reads what it sent.
type replyRig struct {
	t    *testing.T
	s    port.RealtimeSession
	conn *realtimeserver.Conn
}

// hear has the session take the events the provider sends, then an event
// that reports an output, so that Recv has handled them all when it returns.
func (r replyRig) hear(events ...string) {
	r.t.Helper()

	for _, e := range events {
		send(r.t, r.conn, "%s", e)
	}

	send(r.t, r.conn, `{"type":"input_audio_buffer.speech_started"}`)

	for {
		if out := recv(r.t, r.s); out == (port.RealtimeSpeechStarted{}) {
			return
		}
	}
}

func (r replyRig) ask(in port.RealtimeInput) {
	r.t.Helper()

	if err := r.s.Send(r.t.Context(), in); err != nil {
		r.t.Fatal(err)
	}
}

// sent returns the types of the events the session sent since the last
// call, ended by an event of the test's own, so that none sent before it is
// missed.
func (r replyRig) sent() []string {
	r.t.Helper()

	r.ask(port.RealtimeAudio{Audio: []byte{0, 0}})

	var types []string

	for {
		e := next(r.t, r.conn)
		if e.Type == "input_audio_buffer.append" {
			return types
		}

		types = append(types, e.Type)
	}
}

func (r replyRig) want(when string, want ...string) {
	r.t.Helper()

	if got := r.sent(); !slices.Equal(got, want) {
		r.t.Fatalf("%s: the session sent %v, want %v", when, got, want)
	}
}

// TestSession_oneReplyAtATime: the provider refuses a response.create made
// while a reply is under way, so the session asks for one only when none is.
// A request made meanwhile waits for the reply to end, with every other, and
// one response.create then serves them all. A reply the provider began on its
// own counts as under way; one that ends cancelled takes the waiting request
// with it; a provider that refuses a request leaves no reply under way.
func TestSession_oneReplyAtATime(t *testing.T) {
	note := port.RealtimeNote{Text: "The agent answered.", Respond: true}
	result := port.RealtimeToolResult{Call: "call_1", Output: "{}"}

	for _, p := range providers {
		t.Run(string(p.ref.Provider), func(t *testing.T) {
			s, conn := newRig(t, p, 0).dial(t, port.RealtimeSetup{})
			r := replyRig{t: t, s: s, conn: conn}

			// The agent's answer, then at once the card it raises: the reply
			// to the first has not begun when the second asks.
			r.ask(note)
			r.ask(note)
			r.want("two notes back to back", itemCreate, responseCreate, itemCreate)

			r.hear(replyBegan)
			r.ask(result)
			r.want("a tool result while the reply speaks", itemCreate)

			r.hear(replyEnded("completed"))
			r.want("the end of the reply", responseCreate)

			r.hear(replyBegan, replyEnded("completed"))
			r.want("the reply that served them all")

			r.hear(replyBegan)
			r.ask(note)
			r.want("a note while a reply the provider began speaks", itemCreate)

			r.hear(replyEnded("completed"))
			r.want("the end of the provider's reply", responseCreate)

			r.hear(replyBegan)
			r.ask(note)
			r.hear(replyEnded("cancelled"))
			r.want("a reply cancelled while a note waited", itemCreate)

			r.ask(note)
			r.want("a note when nothing is under way", itemCreate, responseCreate)

			r.hear(`{"type":"error","error":{"type":"server_error","code":"overloaded","message":"try later"}}`)
			r.ask(note)
			r.want("a note after the provider refused a reply", itemCreate, responseCreate)
		})
	}
}

// replyModel is the provider's side of the property below: whether it has a
// reply under way, which the session knows of once it is told, and how many
// requests no response.create has followed.
type replyModel struct {
	replyRig

	trace     []string
	underway  bool
	announced bool
	unserved  int
}

// request makes the session a request that asks for a reply.
func (m *replyModel) request(in port.RealtimeInput) {
	m.t.Helper()

	m.ask(in)

	m.trace, m.unserved = append(m.trace, "ask"), m.unserved+1
	m.observe()
}

// begin has the provider begin a reply of its own, or tell the session of
// the one it accepted.
func (m *replyModel) begin() {
	m.t.Helper()

	m.trace = append(m.trace, "begin")

	if !m.underway {
		m.hear(replyBegan)

		m.underway, m.announced = true, true
	}

	m.announce()
}

func (m *replyModel) announce() {
	m.t.Helper()

	if m.underway && !m.announced {
		m.hear(replyBegan)

		m.announced = true
	}
}

// finish has the provider end the reply under way, if any, as status says.
func (m *replyModel) finish(status string) {
	m.t.Helper()

	if !m.underway {
		return
	}

	m.trace = append(m.trace, status)
	m.announce()
	m.hear(replyEnded(status))

	m.underway, m.announced = false, false
	if status == "cancelled" {
		m.unserved = 0
	}

	m.observe()
}

// observe reads what the session sent: a response.create while a reply is
// under way breaks the provider's rule; one when none is begins a reply.
func (m *replyModel) observe() {
	m.t.Helper()

	for _, typ := range m.sent() {
		if typ != responseCreate {
			continue
		}

		if m.underway {
			m.t.Fatalf("response.create while a reply is under way, after %v", m.trace)
		}

		m.underway, m.announced, m.unserved = true, false, 0
	}
}

// TestSession_repliesNeverOverlap: whatever order random requests and a
// provider that begins and ends replies as it likes come in, the session
// never asks for a reply while the provider has one under way, and each
// request is answered by a reply asked for after it, except those that a
// cancelled reply took.
func TestSession_repliesNeverOverlap(t *testing.T) {
	statuses := []string{"completed", "failed", "incomplete", "cancelled"}
	requests := []port.RealtimeInput{
		port.RealtimeNote{Text: "The agent answered.", Respond: true},
		port.RealtimeToolResult{Call: "call_1", Output: "{}"},
	}

	for _, p := range providers {
		t.Run(string(p.ref.Provider), func(t *testing.T) {
			s, conn := newRig(t, p, 0).dial(t, port.RealtimeSetup{})
			m := &replyModel{t: t, s: s, conn: conn}

			for range 300 {
				switch randInt(t, 4) {
				case 0, 1:
					m.request(requests[randInt(t, len(requests))])
				case 2:
					m.begin()
				default:
					m.finish(statuses[randInt(t, len(statuses))])
				}
			}

			for m.underway {
				m.finish("completed")
			}

			if m.unserved != 0 {
				t.Fatalf("%d requests were never answered, after %v", m.unserved, m.trace)
			}
		})
	}
}
