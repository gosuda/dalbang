package http_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	nethttp "net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/port"
)

const voiceURL = "ws://dalbang.test/v1/bots/bot-1/voice"

// audioRequest is a request of f's caller whose body is audio, as
// audio/pcm.
func audioRequest(t *testing.T, f *fakeApp, path string, audio []byte) *nethttp.Request {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), nethttp.MethodPost, path, bytes.NewReader(audio))
	r.Header.Set("Content-Type", "audio/pcm")
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	return r
}

func TestNew_voiceRecordings(t *testing.T) {
	t.Parallel()

	audio := bytes.Repeat([]byte{1, 2}, 480)

	t.Run("dictation", func(t *testing.T) {
		t.Parallel()

		f := newFakeApp()
		rec, body := serve(t, newHandler(t, f), audioRequest(t, f, "/v1/speech/transcriptions", audio))

		if rec.Code != nethttp.StatusOK || !reflect.DeepEqual(body, map[string]any{"text": f.text}) {
			t.Errorf("answer %d %v, want 200 with the words", rec.Code, body)
		}

		if calls := f.fakeVoice.recorded(); !reflect.DeepEqual(calls, []any{dictateCall{p: f.principal, rec: port.Recording{Audio: audio}}}) {
			t.Errorf("calls = %+v, want one dictation of the body", calls)
		}
	})

	t.Run("voice memo", func(t *testing.T) {
		t.Parallel()

		f := newFakeApp()
		r := audioRequest(t, f, "/v1/bots/bot-1/voice-memos", audio)
		r.Header.Set("Content-Type", "audio/pcm; rate=24000")
		rec, body := serve(t, newHandler(t, f), r)

		if rec.Code != nethttp.StatusCreated || !reflect.DeepEqual(body, map[string]any{"task_id": "task-1", "text": "Water the plants"}) {
			t.Errorf("answer %d %v, want 201 with the task and the words", rec.Code, body)
		}

		if calls := f.fakeVoice.recorded(); !reflect.DeepEqual(calls, []any{voiceMemoCall{p: f.principal, bot: "bot-1", rec: port.Recording{Audio: audio}}}) {
			t.Errorf("calls = %+v, want one memo to bot-1", calls)
		}
	})

	t.Run("another content type", func(t *testing.T) {
		t.Parallel()

		f := newFakeApp()
		r := audioRequest(t, f, "/v1/speech/transcriptions", audio)
		r.Header.Set("Content-Type", "audio/wav")
		rec, body := serve(t, newHandler(t, f), r)

		if rec.Code != nethttp.StatusBadRequest || body["field"] != "content_type" || len(f.fakeVoice.recorded()) != 0 {
			t.Errorf("answer %d %v, want 400 for content_type and no call", rec.Code, body)
		}
	})

	t.Run("a body past the limit reaches the use case cut a sample past it", func(t *testing.T) {
		t.Parallel()

		const limit = 5 * 60 * 48000

		f := newFakeApp()
		serve(t, newHandler(t, f), audioRequest(t, f, "/v1/speech/transcriptions", make([]byte, limit+4800)))

		calls := f.fakeVoice.recorded()
		if len(calls) != 1 || len(calls[0].(dictateCall).rec.Audio) != limit+2 {
			t.Errorf("the use case got %d calls, want one with %d bytes, which its check refuses", len(calls), limit+2)
		}
	})

	t.Run("no speech endpoint", func(t *testing.T) {
		t.Parallel()

		f := newFakeApp()
		f.fakeVoice.err = fmt.Errorf("dictate: %w", port.ErrNoSpeech)
		rec, body := serve(t, newHandler(t, f), audioRequest(t, f, "/v1/speech/transcriptions", audio))

		if rec.Code != nethttp.StatusServiceUnavailable || body["code"] != "unavailable" || !strings.Contains(fmt.Sprint(body["message"]), "speech.base_url") {
			t.Errorf("answer %d %v, want 503 naming the fix", rec.Code, body)
		}
	})
}

// A recording is transcribed before its answer goes out, which on a local
// CPU takes longer than the server's 30 s write timeout, up to the two
// minutes the speech adapter waits. The answer must still arrive.
func TestNew_voiceRecordingOutlastsWriteTimeout(t *testing.T) {
	t.Parallel()

	routes := map[string]int{"/v1/speech/transcriptions": nethttp.StatusOK, "/v1/bots/bot-1/voice-memos": nethttp.StatusCreated}
	for path, status := range routes {
		for _, transcribing := range []time.Duration{45 * time.Second, 2 * time.Minute} {
			t.Run(fmt.Sprint(path, " ", transcribing), func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					f := newFakeApp()
					f.fakeVoice.transcribing = transcribing

					client, stop := serveOnPipes(newAgentHandler(t, f, discardLogs()))
					defer stop()

					r := audioRequest(t, f, "http://dalbang.test"+path, bytes.Repeat([]byte{1, 2}, 480))
					r.RequestURI = ""

					resp, err := client.Do(r)
					if err != nil {
						t.Fatalf("POST %s transcribed in %v: %v", path, transcribing, err)
					}
					defer func() { _ = resp.Body.Close() }()

					if resp.StatusCode != status {
						t.Errorf("status = %d after %v, want %d", resp.StatusCode, transcribing, status)
					}
				})
			})
		}
	}
}

// dialVoice dials the voice socket of bot-1 with query from the public
// origin and authenticates. Call it inside a synctest bubble.
func dialVoice(t *testing.T, f *fakeApp, query string) (*websocket.Conn, func()) {
	t.Helper()

	client, stop := serveOnPipes(newAgentHandler(t, f, discardLogs()))

	conn, resp, err := websocket.Dial(t.Context(), voiceURL+query, &websocket.DialOptions{HTTPClient: client, HTTPHeader: originHeader(publicOrigin)})
	if err != nil {
		stop()
		t.Fatalf("dial the voice socket: %v (answer %+v)", err, resp)
	}

	sendAuth(t, conn, f.accessToken)

	return conn, func() {
		_ = conn.CloseNow()

		synctest.Wait()
		stop()
	}
}

// The frames of docs/api.md, both ways.
func TestNew_voiceFrames(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := newFakeApp()
		audio := bytes.Repeat([]byte{7, 0}, 1200)
		f.fakeVoice.outputs = []port.VoiceOutput{
			port.VoiceStateChanged{State: port.VoiceListening},
			port.VoiceStateChanged{State: port.VoiceSpeaking, Task: "task-1"},
			port.VoiceSpeech{Reply: "reply-1", Audio: audio[:600]},
			port.VoiceSpeech{Reply: "reply-1", Audio: audio[600:]},
			port.VoiceReplyEnd{Reply: "reply-1"},
			port.VoiceSpeech{Reply: "reply-2", Audio: audio},
			port.VoiceSilence{Reply: "reply-2"},
			port.VoiceDenied{Approval: "approval-1"},
		}

		conn, stop := dialVoice(t, f, "?mode=realtime")
		defer stop()

		want := []any{
			map[string]any{"type": "state", "state": "listening"},
			map[string]any{"type": "state", "state": "speaking", "task_id": "task-1"},
			map[string]any{"type": "reply", "reply_id": "reply-1"},
			audio[:600], audio[600:],
			map[string]any{"type": "reply_end", "reply_id": "reply-1"},
			map[string]any{"type": "reply", "reply_id": "reply-2"},
			audio,
			map[string]any{"type": "silence", "reply_id": "reply-2"},
			map[string]any{"type": "denied", "approval_id": "approval-1"},
		}

		for _, w := range want {
			if got := readAnyFrame(t, conn); !reflect.DeepEqual(got, w) {
				t.Errorf("frame %v, want %v", got, w)
			}
		}

		mic := bytes.Repeat([]byte{3, 4}, 24000)
		if err := conn.Write(t.Context(), websocket.MessageBinary, mic); err != nil {
			t.Fatal(err)
		}

		sendJSON(t, conn, map[string]any{"type": "end_of_speech"})
		sendJSON(t, conn, map[string]any{"type": "barge_in", "reply_id": "reply-2", "played_ms": 1200})
		sendJSON(t, conn, map[string]any{"type": "played", "reply_id": "reply-1", "played_ms": 0})
		synctest.Wait()

		wantInputs := []port.VoiceInput{
			port.VoiceAudio{Audio: mic},
			port.VoiceEndOfSpeech{},
			port.VoiceBargeIn{Reply: "reply-2", Played: 1200 * time.Millisecond},
			port.VoicePlayed{Reply: "reply-1"},
		}
		if got := f.fakeVoice.received(); !reflect.DeepEqual(got, wantInputs) {
			t.Errorf("inputs %+v\nwant %+v", got, wantInputs)
		}

		if calls := f.fakeVoice.recorded(); !reflect.DeepEqual(calls, []any{converseCall{p: f.principal, setup: port.VoiceSetup{Bot: "bot-1", Mode: port.VoiceRealtime}}}) {
			t.Errorf("calls = %+v, want one realtime conversation with bot-1", calls)
		}
	})
}

func readAnyFrame(t *testing.T, conn *websocket.Conn) any {
	t.Helper()

	typ, data := readFrame(t, conn)
	if typ == websocket.MessageBinary {
		return data
	}

	var frame map[string]any
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("text frame %q is not a JSON object: %v", data, err)
	}

	return frame
}

func TestNew_voiceHandshake(t *testing.T) {
	t.Parallel()

	for _, query := range []string{"", "?mode=", "?mode=duplex", "?mode=pipeline&mode=realtime"} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			r := newRequest(t, "GET", "/v1/bots/bot-1/voice"+query, "")
			maps.Copy(r.Header, originHeader(publicOrigin))

			rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
			if rec.Code != nethttp.StatusBadRequest || got["field"] != "mode" || len(f.fakeVoice.recorded()) != 0 {
				t.Errorf("answer %d %v, want 400 for mode before the upgrade", rec.Code, got)
			}
		})
	}
}

// A conversation ends as the events socket does: an error frame whose code
// picks the close status.
func TestNew_voiceEnd(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		end        func(t *testing.T, conn *websocket.Conn, f *fakeApp)
		want       errorWant
		wantStatus websocket.StatusCode
	}{
		{
			name:       "no speech endpoint",
			end:        func(_ *testing.T, _ *websocket.Conn, f *fakeApp) { f.fakeVoice.converseEnd <- port.ErrNoSpeech },
			want:       errorWant{code: "unavailable"},
			wantStatus: websocket.StatusTryAgainLater,
		},
		{
			name:       "budget reached",
			end:        func(_ *testing.T, _ *websocket.Conn, f *fakeApp) { f.fakeVoice.converseEnd <- port.ErrVoiceBudget },
			want:       errorWant{code: "unavailable"},
			wantStatus: websocket.StatusTryAgainLater,
		},
		{
			name: "session ends",
			end: func(_ *testing.T, _ *websocket.Conn, f *fakeApp) {
				f.fakeVoice.converseEnd <- fmt.Errorf("the session has ended: %w", port.ErrUnauthenticated)
			},
			want:       errorWant{code: "unauthenticated"},
			wantStatus: websocket.StatusPolicyViolation,
		},
		{
			name: "an unknown frame",
			end: func(t *testing.T, conn *websocket.Conn, _ *fakeApp) {
				sendJSON(t, conn, map[string]any{"type": "allow"})
			},
			want:       errorWant{code: "invalid", field: "type"},
			wantStatus: websocket.StatusPolicyViolation,
		},
		{
			name: "a frame with another field",
			end: func(t *testing.T, conn *websocket.Conn, _ *fakeApp) {
				sendJSON(t, conn, map[string]any{"type": "played", "reply_id": "r", "played_ms": 1, "verdict": "allow_once"})
			},
			want:       errorWant{code: "invalid", field: "body"},
			wantStatus: websocket.StatusPolicyViolation,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				f.fakeVoice.converseEnd = make(chan error, 1)

				conn, stop := dialVoice(t, f, "?mode=pipeline")
				defer stop()

				tc.end(t, conn, f)

				wantError(t, conn, tc.want)

				wantClose(t, conn, tc.wantStatus)
			})
		})
	}
}

// A conversation busy for longer than a ping takes, as a transcription can
// be, keeps the socket of a client that answers pings, and gets every frame
// the client sent meanwhile; a client that sends more than an utterance's
// worth meanwhile is told rate_limited.
func TestNew_voiceBusyConversation(t *testing.T) {
	t.Parallel()

	const backlog = 5 * 60 * 48000

	cases := []struct {
		name   string
		frames [][]byte
		// overflow is whether the frames are past the backlog.
		overflow bool
	}{
		{"frames within the backlog", [][]byte{{1, 0}, {2, 0}, {3, 0}}, false},
		{"one sample past the backlog", append(slices.Repeat([][]byte{make([]byte, 48000)}, backlog/48000), []byte{1, 0}), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				f.fakeVoice.hold = make(chan struct{})

				// The client's reader ends as stop closes the socket.
				var reader sync.WaitGroup
				defer reader.Wait()

				conn, stop := dialVoice(t, f, "?mode=pipeline")
				defer stop()

				for _, frame := range tc.frames {
					if err := conn.Write(t.Context(), websocket.MessageBinary, frame); err != nil {
						t.Fatalf("write: %v", err)
					}
				}

				if tc.overflow {
					wantError(t, conn, errorWant{code: "rate_limited"})
					wantClose(t, conn, websocket.StatusPolicyViolation)

					return
				}

				// The client reads on, so it answers each ping.
				closed := make(chan struct{})
				reader.Go(func() {
					defer close(closed)

					_, _, _ = conn.Read(t.Context())
				})

				time.Sleep(3 * (pingInterval + pongTimeout))
				synctest.Wait()

				select {
				case <-closed:
					t.Fatal("the socket of a client answering pings ended while the conversation was busy")
				default:
				}

				close(f.fakeVoice.hold)
				synctest.Wait()

				var want []port.VoiceInput
				for _, frame := range tc.frames {
					want = append(want, port.VoiceAudio{Audio: frame})
				}

				if got := f.fakeVoice.received(); !reflect.DeepEqual(got, want) {
					t.Errorf("inputs %+v, want %+v", got, want)
				}
			})
		})
	}
}

// A text frame past 4 KiB closes the socket with 1009, as a binary frame
// past a second of audio does.
func TestNew_voiceFrameSize(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		typ  websocket.MessageType
		size int
	}{
		{"a long text frame", websocket.MessageText, 4<<10 + 1},
		{"a long binary frame", websocket.MessageBinary, 48000 + 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()

				conn, stop := dialVoice(t, f, "?mode=pipeline")
				defer stop()

				data := bytes.Repeat([]byte(" "), tc.size)
				copy(data, `{"type":"end_of_speech"}`)

				if err := conn.Write(t.Context(), tc.typ, data); err != nil {
					t.Fatal(err)
				}

				wantClose(t, conn, websocket.StatusMessageTooBig)
			})
		})
	}
}
