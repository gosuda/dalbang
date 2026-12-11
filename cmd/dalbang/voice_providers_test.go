package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	nethttp "net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/fake/realtimeserver"
	"gosuda.org/dalbang/internal/fake/speech"
	"gosuda.org/dalbang/internal/fake/speechserver"
	"gosuda.org/dalbang/internal/out/rfb"
	outspeech "gosuda.org/dalbang/internal/out/speech"
	"gosuda.org/dalbang/internal/port"
)

// The voice round trips through the server's own speech and realtime
// adapters, built from the [speech] settings as the binary builds them,
// against fakes of each provider's wire. Both conversations carry a vault
// value, as the voice leak oracle's do, and every byte that crossed either
// wire is scanned for it.

// voiceProvider is one deployment: a speech endpoint and a realtime model.
type voiceProvider struct {
	speech        speechserver.Dialect
	realtime      port.ModelRef
	wire          realtimeserver.Dialect
	transcription string
}

var voiceProviders = []voiceProvider{
	{speechserver.XAI, port.ModelRef{Provider: port.ProviderXAI, ID: "grok-voice-3.0"}, realtimeserver.XAI, ""},
	{speechserver.OpenAI, port.ModelRef{Provider: port.ProviderOpenAI, ID: "gpt-realtime-2.1"}, realtimeserver.OpenAI, "gpt-4o-transcribe"},
}

// voiceWire is a server whose voice reaches the fakes over HTTP.
type voiceWire struct {
	*inProcess

	speech   *speechserver.Server
	realtime *realtimeserver.Server
	model    *repeatingModel
	reply    []byte
	dir      string
}

// startVoiceWire starts the fakes of p, configures the server's speech
// settings to reach them, and checks the settings as the binary does.
func startVoiceWire(t *testing.T, p voiceProvider, guest *echoingGuest) *voiceWire {
	t.Helper()

	speechKey, realtimeKey := rand.Text(), rand.Text()
	reply := make([]byte, 4800)
	_, _ = rand.Read(reply)

	w := &voiceWire{
		speech: speechserver.New(speechserver.Config{
			Dialect: p.speech, Key: speechKey, Transcription: []byte(`{"text":"Check the API key"}`), Speech: reply, Chunks: []int{1, 3, 5},
		}),
		realtime: realtimeserver.New(realtimeserver.Config{Dialect: p.wire, Key: realtimeKey, Model: p.realtime.ID}),
		model:    &repeatingModel{Model: scripted()},
		reply:    reply,
		dir:      t.TempDir(),
	}

	speechURL, realtimeURL := httptest.NewServer(w.speech), httptest.NewServer(w.realtime)
	t.Cleanup(speechURL.Close)
	t.Cleanup(realtimeURL.Close)

	cfg := config{Speech: speechSettings{
		BaseURL: speechURL.URL, Dialect: outspeech.Dialect(p.speech), APIKeyEnv: "SPEECH_KEY",
		RealtimeModel: string(p.realtime.Provider) + "/" + p.realtime.ID, RealtimeTranscriptionModel: p.transcription,
	}}
	if p.speech == speechserver.OpenAI {
		cfg.Speech.TranscriptionModel, cfg.Speech.SpeechModel, cfg.Speech.Voice = "gpt-4o-transcribe", "gpt-4o-mini-tts", "alloy"
	}

	rt := cfg.Providers.of(p.realtime.Provider)
	rt.APIKeyEnv, rt.BaseURL = "REALTIME_KEY", realtimeURL.URL

	env := map[string]string{"SPEECH_KEY": speechKey, "REALTIME_KEY": realtimeKey}
	if err := cfg.resolveKeys(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
		t.Fatalf("the speech settings: %v", err)
	}

	host := computer.NewHost(testDesktop(), guest.exec)
	w.inProcess = startInProcess(t, w.dir, app.Computers{Host: host, Screens: rfb.Dialer{}}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := cfg.agent(blobs, logger)
		ag.Model = w.model

		return ag, err
	})

	return w
}

func TestVoice_throughEachProvider(t *testing.T) {
	for _, p := range voiceProviders {
		t.Run(string(p.realtime.Provider), func(t *testing.T) { voiceThrough(t, p) })
	}
}

func voiceThrough(t *testing.T, p voiceProvider) {
	key := escapableKey(t)
	guest := &echoingGuest{print: pick(t, printings), file: key}
	w := startVoiceWire(t, p, guest)

	_, ada := w.claim(t)
	c := &leakClient{t: t, base: w.base, token: ada.AccessToken, guest: guest}
	c.do(nethttp.MethodPost, "/v1/vault/items", map[string]any{
		"name": "API key", "kind": "command_variable", "env_name": "API_KEY", "values": map[string]string{"value": key},
	}, nethttp.StatusCreated)

	bot := w.createBot(t, ada)
	w.model.Script(model.Calls(model.Call("call-key", "shell", map[string]any{"command": "echo $API_KEY", "variable": "API key"})), model.Text("Noted."))

	pipeline := w.pipeline(t, c, bot)
	talk, sent := w.talk(t, c, bot, key)

	sinks := map[string][]byte{
		"speech requests":   speechWireBytes(t, w.speech.Requests()),
		"realtime requests": sent,
		"model requests":    append(modelRequests(t, w.model.Model), w.model.repeated()...),
		"answers":           c.received(),
		"socket frames":     slices.Concat(c.frames(), pipeline, talk),
		"log":               []byte(w.logs.String()),
		"disk":              diskBytes(t, w.dir),
		"events":            storedEventBytes(t, w.inProcess),
	}

	for name, want := range map[string]string{
		"speech requests": "[secret]", "realtime requests": "Noted.", "model requests": "[secret]", "events": "My key is [secret]",
	} {
		if !bytes.Contains(sinks[name], []byte(want)) {
			t.Errorf("the %s hold no %q, so their scan proves nothing", name, want)
		}
	}

	for name, sink := range sinks {
		if form, ok := leakIn(sink, []byte(key)); ok {
			t.Errorf("the %s give a vault value away as %q", name, form)
		}
	}
}

// pipeline holds a pipeline conversation: the person's words reach the
// speech endpoint as they were said, its transcript becomes the bot's
// task, and the task's answer is spoken by the endpoint and reaches the
// client as the endpoint's audio. It returns the frames the client got.
func (w *voiceWire) pipeline(t *testing.T, c *leakClient, bot port.BotID) []byte {
	t.Helper()

	said := speech.Say("Check the API key")
	v := dialVoiceSocket(t, c, bot, port.VoicePipeline)
	v.say(t, "Check the API key")
	v.sendJSON(t, map[string]any{"type": "end_of_speech"})

	task := v.waitFor(t, func(f map[string]any) bool { return f["type"] == "state" && f["task_id"] != nil })["task_id"]
	c.drive(bot, port.TaskID(fmt.Sprint(task)), "")
	v.waitFor(t, func(f map[string]any) bool { return f["type"] == "reply_end" })

	if !bytes.Contains(v.got(), w.reply) {
		t.Error("the client did not get the speech endpoint's audio of the answer")
	}

	reqs := w.speech.Requests()
	spoken := slices.ContainsFunc(reqs, func(r speechserver.Request) bool { return strings.Contains(r.Text, "[secret]") })
	if len(reqs) < 2 || !bytes.Equal(reqs[0].Audio, said) || !spoken {
		t.Errorf("the speech endpoint got %d requests, want the words as said, then the masked answer spoken", len(reqs))
	}

	v.close()

	return v.got()
}

// talk holds a realtime conversation on the bot's own session, then hands
// a task off and speaks over replies in it. It returns the frames the
// client got and every event the model was sent but the person's audio.
func (w *voiceWire) talk(t *testing.T, c *leakClient, bot port.BotID, key string) (frames, sent []byte) {
	t.Helper()

	w.model.Script(model.Text("Noted."))

	v := dialVoiceSocket(t, c, bot, port.VoiceRealtime)
	conn, err := w.realtime.Accept(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	var tools []string
	for _, tool := range conn.Setup.Tools {
		tools = append(tools, tool.Name)
	}
	if !strings.HasPrefix(conn.Setup.Instructions, "Help Ada.") || !slices.Equal(tools, []string{"ask_agent", "stop_task", "deny_card"}) {
		t.Errorf("the session started from %q with %v, want the bot's instructions and the three voice functions", conn.Setup.Instructions, tools)
	}

	log := &realtimeLog{t: t, conn: conn}
	log.add(conn.Setup)

	reply := w.handOff(t, v, log, key)
	speakOver(t, v, log, reply)
	v.close()

	return v.got(), log.bytes()
}

// handOff: the person's audio reaches the model unchanged, the person says
// the vault value, the model hands it to the agent, the agent's answer
// comes back as a note and is spoken, and both lines reach the event log.
// It returns the spoken reply.
func (w *voiceWire) handOff(t *testing.T, v *voiceSocket, log *realtimeLog, key string) any {
	t.Helper()

	v.say(t, "My key")
	if e := log.next(); e.Type != "input_audio_buffer.append" || !bytes.Equal(e.Audio, speech.Say("My key")) {
		t.Errorf("the person's audio reached the model as %q of %d bytes", e.Type, len(e.Audio))
	}

	args, _ := json.Marshal(map[string]string{"message": "My key is " + key})
	log.send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"said_1","content_index":0,"transcript":%q}`, "My key is "+key)
	log.send(`{"type":"response.function_call_arguments.done","response_id":"resp_1","item_id":"fc_1","output_index":0,"call_id":"call_1","name":"ask_agent","arguments":%q}`, string(args))

	log.until("function_call_output")
	if note := log.until("conversation.item.create"); !strings.Contains(note.Text, "Noted.") {
		t.Errorf("the note told the model %q, want the agent's answer", note.Text)
	}

	log.speak("msg_1", "Noted.", true)
	reply := v.waitFor(t, func(f map[string]any) bool { return f["type"] == "reply_end" })["reply_id"]
	v.sendJSON(t, map[string]any{"type": "played", "reply_id": reply, "played_ms": 60000})
	waitUntil(t, func() bool {
		return len(payloadsOf[port.VoiceTranscript](t, w.inProcess, port.KindVoiceTranscript)) == 2
	})

	return reply
}

// speakOver: the person speaks over a reply, which is cancelled; the
// provider refuses the cancel as there is no reply under way, and the
// conversation goes on, cutting the reply at what was heard. A reply the
// provider fails ends on the client, and the conversation goes on.
func speakOver(t *testing.T, v *voiceSocket, log *realtimeLog, spoken any) {
	t.Helper()

	cut := log.startReply(v, "msg_2", spoken)
	log.send(`{"type":"input_audio_buffer.speech_started","item_id":"said_2","audio_start_ms":220}`)
	log.until("response.cancel")
	log.send(`{"type":"error","error":{"type":"invalid_request_error","code":"response_cancel_not_active","message":"Cancellation failed: no active response found"}}`)

	v.waitFor(t, func(f map[string]any) bool { return f["type"] == "silence" && f["reply_id"] == cut })
	v.sendJSON(t, map[string]any{"type": "played", "reply_id": cut, "played_ms": 50})
	if e := log.until("conversation.item.truncate"); e.ItemID != "msg_2" || e.AudioEndMs != 50 {
		t.Errorf("the spoken-over reply was cut as %+v, want msg_2 at 50 ms", e)
	}

	log.goesOn(v, "after the refused cancel")

	failed := log.startReply(v, "msg_3", spoken, cut)
	log.send(`{"type":"response.done","response":{"id":"resp_msg_3","status":"failed"}}`)
	v.waitFor(t, func(f map[string]any) bool { return f["type"] == "reply_end" && f["reply_id"] == failed })

	log.goesOn(v, "after a failed reply")
}

// startReply has the model start speaking item, and returns the client's
// reply of it: the one that is none of the replies known.
func (l *realtimeLog) startReply(v *voiceSocket, item string, known ...any) any {
	l.t.Helper()

	l.speak(item, "", false)

	return v.waitFor(l.t, func(f map[string]any) bool {
		return f["type"] == "reply" && !slices.Contains(known, f["reply_id"])
	})["reply_id"]
}

// goesOn checks that the person's audio still reaches the model.
func (l *realtimeLog) goesOn(v *voiceSocket, when string) {
	l.t.Helper()

	v.say(l.t, "Still there")
	if e := l.next(); e.Type != "input_audio_buffer.append" {
		l.t.Errorf("%s the model got %q, want the person's audio: the conversation ended", when, e.Type)
	}
}

// realtimeLog reads what the server sends the fake realtime model, and
// keeps all of it but the person's audio.
type realtimeLog struct {
	t    *testing.T
	conn *realtimeserver.Conn
	sent []any
}

func (l *realtimeLog) add(v any) { l.sent = append(l.sent, v) }

func (l *realtimeLog) next() realtimeserver.Event {
	l.t.Helper()

	e, err := l.conn.Next(l.t.Context())
	if err != nil {
		l.t.Fatalf("read what the server sent the model: %v", err)
	}

	if e.Type != "input_audio_buffer.append" {
		l.add(e)
	}

	return e
}

// until returns the next event of the type wanted, or whose function call
// output is set when want is function_call_output.
func (l *realtimeLog) until(want string) realtimeserver.Event {
	l.t.Helper()

	for {
		e := l.next()
		if e.Type == want || (want == "function_call_output" && e.CallID != "") {
			return e
		}
	}
}

func (l *realtimeLog) send(format string, args ...any) {
	l.t.Helper()

	if err := l.conn.Send(l.t.Context(), fmt.Sprintf(format, args...)); err != nil {
		l.t.Fatal(err)
	}
}

// speak has the model speak item: 100 ms of audio, and when done its
// transcript and the reply's usage.
func (l *realtimeLog) speak(item, transcript string, done bool) {
	l.t.Helper()

	pcm := make([]byte, port.AudioSampleRate/10*2)
	_, _ = rand.Read(pcm)
	audio := base64.StdEncoding.EncodeToString(pcm)
	l.send(`{"type":"response.output_audio.delta","response_id":"resp_%s","item_id":%q,"output_index":0,"content_index":0,"delta":%q}`, item, item, audio)

	if !done {
		return
	}

	l.send(`{"type":"response.output_audio.done","response_id":"resp_%s","item_id":%q,"output_index":0,"content_index":0}`, item, item)
	l.send(`{"type":"response.output_audio_transcript.done","response_id":"resp_%s","item_id":%q,"output_index":0,"content_index":0,"transcript":%q}`, item, item, transcript)
	l.send(`{"type":"response.done","response":{"id":"resp_%s","status":"completed","usage":{"input_tokens":10,"output_tokens":5}}}`, item)
}

func (l *realtimeLog) bytes() []byte {
	l.t.Helper()

	var b bytes.Buffer
	if err := port.WriteJSON(&b, l.sent); err != nil {
		l.t.Fatal(err)
	}

	return b.Bytes()
}

// speechWireBytes is every request the speech endpoint got, but the audio
// the person said, which is theirs to send.
func speechWireBytes(t *testing.T, reqs []speechserver.Request) []byte {
	t.Helper()

	for i := range reqs {
		reqs[i].Audio = nil
	}

	var b bytes.Buffer
	if err := port.WriteJSON(&b, reqs); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}
