package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"iter"
	"log/slog"
	nethttp "net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/fake/realtime"
	"gosuda.org/dalbang/internal/fake/speech"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

// The leak oracle of voice (REVIEW.md, the first trust boundary). A task
// uses a vault value through a command that prints it, and the bot's model
// repeats the command's output, as it read it, into the answer the
// pipeline conversation speaks; the fake speech endpoint speaks text as its
// own bytes, so a spoken value would be in the audio. In a realtime
// conversation the person says the value aloud, and the realtime model
// repeats it in its transcript and hands it to the agent. The person says
// a second value too, which the model says back first, and the client
// reports that it played that line only into the value: the line is
// logged cut there, and no part of the value may show in it. Every byte that
// leaves the server for the speech endpoint, the realtime model, the
// model or a client, and every byte of its events, logs and disk, is
// scanned for the value as the vault's oracle scans. The audio the person
// sends is theirs to send, so the microphone's bytes are not a sink.

var testRealtimeModel = port.ModelRef{Provider: port.ProviderXAI, ID: "grok-voice-test"}

func TestLeakOracle_voiceNeverSpeaksAVaultValue(t *testing.T) {
	for run := range leakRuns {
		t.Run(fmt.Sprint(run), voiceLeakRun)
	}
}

func voiceLeakRun(t *testing.T) {
	key := escapableKey(t)
	guest := &echoingGuest{print: pick(t, printings), file: key}
	m := &repeatingModel{Model: scripted()}
	sp := &speech.Speech{}
	rt := realtime.New(testRealtimeModel, repeatAndHandOff)
	dir := t.TempDir()
	host := computer.NewHost(testDesktop(), guest.exec)
	s := startInProcess(t, dir, app.Computers{Host: host, Screens: rfb.Dialer{}}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Model, ag.Speech, ag.Realtime = m, sp, rt

		return ag, err
	})

	_, ada := s.claim(t)
	c := &leakClient{t: t, base: s.base, token: ada.AccessToken, guest: guest}
	c.do(nethttp.MethodPost, "/v1/vault/items", map[string]any{
		"name": "API key", "kind": "command_variable", "env_name": "API_KEY", "values": map[string]string{"value": key},
	}, nethttp.StatusCreated)

	passphrase := rand.Text()
	c.do(nethttp.MethodPost, "/v1/vault/items", map[string]any{
		"name": "Passphrase", "kind": "command_variable", "env_name": "PASSPHRASE", "values": map[string]string{"value": passphrase},
	}, nethttp.StatusCreated)

	bot := s.createBot(t, ada)
	m.Script(model.Calls(model.Call("call-key", "shell", map[string]any{"command": "echo $API_KEY", "variable": "API key"})), model.Text("Noted."))

	pipeline := dialVoiceSocket(t, c, bot, port.VoicePipeline)
	pipeline.say(t, "Check the API key")
	pipeline.sendJSON(t, map[string]any{"type": "end_of_speech"})

	task := pipeline.waitFor(t, func(f map[string]any) bool { return f["type"] == "state" && f["task_id"] != nil })["task_id"]
	c.drive(bot, port.TaskID(fmt.Sprint(task)), "")
	pipeline.waitFor(t, func(f map[string]any) bool { return f["type"] == "reply_end" })
	pipeline.close()

	talk := dialVoiceSocket(t, c, bot, port.VoiceRealtime)
	talk.say(t, passphrase+" is my passphrase. My key is "+key)

	// The echo's 26 runes of passphrase come first in its 80 or so, over
	// a second of audio: 200 ms of it ends some 16 runes in, inside the
	// passphrase, with no space before.
	echo := talk.waitFor(t, func(f map[string]any) bool { return f["type"] == "reply_end" })
	talk.sendJSON(t, map[string]any{"type": "played", "reply_id": echo["reply_id"], "played_ms": 200})

	reply := talk.waitFor(t, func(f map[string]any) bool { return f["type"] == "reply_end" && f["reply_id"] != echo["reply_id"] })
	talk.sendJSON(t, map[string]any{"type": "played", "reply_id": reply["reply_id"], "played_ms": 60000})
	waitUntil(t, func() bool { return len(payloadsOf[port.VoiceTranscript](t, s, port.KindVoiceTranscript)) == 3 })
	talk.close()

	wantNoPartOf(t, payloadsOf[port.VoiceTranscript](t, s, port.KindVoiceTranscript), passphrase)

	sinks := map[string][]byte{
		"speech requests":   speechRequests(sp),
		"realtime requests": realtimeRequests(t, rt),
		"model requests":    append(modelRequests(t, m.Model), m.repeated()...),
		"answers":           c.received(),
		"socket frames":     slices.Concat(c.frames(), pipeline.got(), talk.got()),
		"log":               []byte(s.logs.String()),
		"disk":              diskBytes(t, dir),
		"events":            storedEventBytes(t, s),
	}

	for name, want := range map[string]string{
		"speech requests": "[secret]", "realtime requests": "Noted.", "socket frames": "[secret]", "events": "voice.transcript", "model requests": "[secret]",
	} {
		if !bytes.Contains(sinks[name], []byte(want)) {
			t.Errorf("the %s hold no %q, so their scan proves nothing", name, want)
		}
	}

	for name, sink := range sinks {
		for _, value := range []string{key, passphrase} {
			if form, ok := leakIn(sink, []byte(value)); ok {
				t.Errorf("the %s give a vault value away as %q", name, form)
			}
		}
	}
}

// wantNoPartOf checks that no line of lines shows 8 characters of value
// in a row, and that one was cut: a cut must not fall inside the value.
func wantNoPartOf(t *testing.T, lines []port.VoiceTranscript, value string) {
	t.Helper()

	const shortest = 8

	cut := false

	for _, line := range lines {
		cut = cut || line.Cut

		for i := 0; i+shortest <= len(value); i++ {
			if strings.Contains(line.Text, value[i:i+shortest]) {
				t.Errorf("the transcript line %q shows part of a vault value", line.Text)

				break
			}
		}
	}

	if !cut {
		t.Errorf("transcript %+v holds no cut line, so the scan proves nothing of a cut", lines)
	}
}

// repeatingModel is the scripted model, but a turn that follows a tool
// result repeats the result, as it read it, as its answer.
type repeatingModel struct {
	*model.Model

	mu sync.Mutex
	// +checklocks:mu
	requests []port.ModelRequest
}

func (m *repeatingModel) Generate(ctx context.Context, req port.ModelRequest) iter.Seq2[port.ModelEvent, error] {
	results := toolResults(req)
	last := req.Transcript[len(req.Transcript)-1]

	if last.Role != port.MessageTool || len(results) == 0 {
		return m.Model.Generate(ctx, req)
	}

	m.mu.Lock()
	m.requests = append(m.requests, req)
	m.mu.Unlock()

	answer := "The command printed: " + results["call-key"].text

	return func(yield func(port.ModelEvent, error) bool) {
		for _, e := range model.Text(answer).Events {
			if !yield(e, nil) {
				return
			}
		}
	}
}

func (m *repeatingModel) repeated() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()

	var b bytes.Buffer
	_ = port.WriteJSON(&b, m.requests)

	return b.Bytes()
}

// halfSecond is half a second of audio, a frame the test's socket reads
// whole.
var halfSecond = make(port.Audio, port.AudioSampleRate)

// repeatAndHandOff is a realtime model that transcribes what the person
// says, the fake speech's way, says it back in a line of one second, hands
// it to the agent, and speaks each note it is told.
func repeatAndHandOff(s *realtime.Session, in port.RealtimeInput) []port.RealtimeOutput {
	switch in := in.(type) {
	case port.RealtimeAudio:
		said := speech.Words(in.Audio)
		args, _ := json.Marshal(map[string]string{"message": said})

		return []port.RealtimeOutput{
			port.RealtimePersonSaid{Item: "said", Text: said},
			port.RealtimeSpeech{Item: "echo", Audio: halfSecond},
			port.RealtimeSpeech{Item: "echo", Audio: halfSecond},
			port.RealtimeSpeechDone{Item: "echo", Transcript: said},
			port.RealtimeToolCall{Call: "call-ask", Name: "ask_agent", Arguments: args},
		}
	case port.RealtimeNote:
		item := port.RealtimeItemID(fmt.Sprint("note-", len(s.Sent())))

		return []port.RealtimeOutput{
			port.RealtimeSpeech{Item: item, Audio: speech.Say(in.Text)},
			port.RealtimeSpeechDone{Item: item, Transcript: in.Text},
			port.TokenUsage{Input: 10, Output: 5},
		}
	default:
		return nil
	}
}

func speechRequests(sp *speech.Speech) []byte {
	var b bytes.Buffer
	for _, text := range sp.Spoken() {
		b.WriteString(text + "\n")
	}

	for _, audio := range sp.Heard() {
		b.Write(audio)
	}

	return b.Bytes()
}

// realtimeRequests is the setup of each realtime session and every note and
// tool result it was sent.
func realtimeRequests(t *testing.T, rt *realtime.Realtime) []byte {
	t.Helper()

	var sent []any

	for _, s := range rt.Sessions() {
		sent = append(sent, s.Setup)

		for _, in := range s.Sent() {
			switch in.(type) {
			case port.RealtimeNote, port.RealtimeToolResult:
				sent = append(sent, in)
			}
		}
	}

	var b bytes.Buffer
	if err := port.WriteJSON(&b, sent); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

// voiceSocket is the owner's client of one conversation. It keeps every
// frame it got, and nothing of what it sent.
type voiceSocket struct {
	conn    *websocket.Conn
	reading sync.WaitGroup

	mu sync.Mutex
	// +checklocks:mu
	frames bytes.Buffer
	// +checklocks:mu
	texts []map[string]any
	// +checklocks:mu
	readErr error
}

func dialVoiceSocket(t *testing.T, c *leakClient, bot port.BotID, mode port.VoiceMode) *voiceSocket {
	t.Helper()

	url := "ws" + strings.TrimPrefix(c.base, "http") + "/v1/bots/" + string(bot) + "/voice?mode=" + string(mode)

	conn, _, err := websocket.Dial(t.Context(), url, nil)
	if err != nil {
		t.Fatalf("dial the voice socket: %v", err)
	}

	v := &voiceSocket{conn: conn}
	t.Cleanup(v.close)

	v.sendJSON(t, map[string]any{"type": "auth", "access_token": c.token})

	v.reading.Go(v.read)

	return v
}

func (v *voiceSocket) read() {
	for {
		typ, data, err := v.conn.Read(context.Background())
		if err != nil {
			v.mu.Lock()
			v.readErr = err
			v.mu.Unlock()

			return
		}

		v.mu.Lock()
		v.frames.Write(data)

		var frame map[string]any
		if typ == websocket.MessageText && json.Unmarshal(data, &frame) == nil {
			v.texts = append(v.texts, frame)
		}
		v.mu.Unlock()
	}
}

func (v *voiceSocket) close() {
	_ = v.conn.CloseNow()
	v.reading.Wait()
}

// closedWith waits for the server to close the socket and returns the
// status it closed with.
func (v *voiceSocket) closedWith() websocket.StatusCode {
	v.reading.Wait()

	v.mu.Lock()
	defer v.mu.Unlock()

	return websocket.CloseStatus(v.readErr)
}

func (v *voiceSocket) got() []byte {
	v.mu.Lock()
	defer v.mu.Unlock()

	return bytes.Clone(v.frames.Bytes())
}

func (v *voiceSocket) say(t *testing.T, words string) {
	t.Helper()

	if err := v.conn.Write(t.Context(), websocket.MessageBinary, speech.Say(words)); err != nil {
		t.Fatal(err)
	}
}

func (v *voiceSocket) sendJSON(t *testing.T, frame map[string]any) {
	t.Helper()

	data, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}

	if err := v.conn.Write(t.Context(), websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
}

// waitFor returns the first text frame that match accepts, waiting for it.
func (v *voiceSocket) waitFor(t *testing.T, match func(map[string]any) bool) map[string]any {
	t.Helper()

	var found map[string]any

	waitUntil(t, func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()

		i := slices.IndexFunc(v.texts, match)
		if i >= 0 {
			found = v.texts[i]
		}

		return i >= 0
	})

	return found
}

// waitUntil polls done until it reports true, for at most a minute.
func waitUntil(t *testing.T, done func() bool) {
	t.Helper()

	for deadline := time.Now().Add(time.Minute); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("waited a minute for the conversation")
		}
	}
}

// payloadsOf decodes the payloads of the server's stored events of kind.
func payloadsOf[P any](t *testing.T, s *inProcess, kind port.EventKind) []P {
	t.Helper()

	var out []P

	for _, e := range s.events(t) {
		if e.Kind == kind {
			var p P
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				t.Fatal(err)
			}

			out = append(out, p)
		}
	}

	return out
}
