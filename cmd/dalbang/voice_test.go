package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	nethttp "net/http"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/fake/speech"
	"gosuda.org/dalbang/internal/port"
)

// startVoiceServer starts a server whose agent has the scripted model m
// and the speech endpoint sp, none when sp is nil, and claims it.
func startVoiceServer(t *testing.T, m port.Model, sp port.Speech) (*inProcess, sessionBody) {
	t.Helper()

	s := startInProcess(t, t.TempDir(), app.Computers{}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Model, ag.Speech = m, sp

		return ag, err
	})

	_, ada := s.claim(t)

	return s, ada
}

// audioPost is a request of token's that posts audio to path as
// audio/pcm, and the status it must get.
type audioPost struct {
	token, path string
	audio       port.Audio
	want        int
}

// sendAudio sends r and returns the answer.
func sendAudio(t *testing.T, s *inProcess, r audioPost) map[string]any {
	t.Helper()

	token, path, want := r.token, r.path, r.want

	req, err := nethttp.NewRequestWithContext(t.Context(), nethttp.MethodPost, s.base+path, bytes.NewReader(r.audio))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "audio/pcm")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := nethttp.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != want {
		t.Fatalf("POST %s: %d %s %v, want %d", path, resp.StatusCode, data, err, want)
	}

	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}

	return body
}

// Dictation and voice memos go through the real routes to the speech
// endpoint, and a conversation's socket closes when its session ends.
func TestVoice_onTheServer(t *testing.T) {
	m := scripted()
	s, ada := startVoiceServer(t, m, &speech.Speech{})
	bot := s.createBot(t, ada)

	if got := sendAudio(t, s, audioPost{ada.AccessToken, "/v1/speech/transcriptions", speech.Say("Draft a reply"), nethttp.StatusOK}); got["text"] != "Draft a reply" {
		t.Errorf("dictation answered %v, want the words", got)
	}

	m.Script(model.Text("Watered."))

	memo := sendAudio(t, s, audioPost{ada.AccessToken, "/v1/bots/" + string(bot) + "/voice-memos", speech.Say("Water the plants"), nethttp.StatusCreated})
	if memo["text"] != "Water the plants" || memo["task_id"] == nil {
		t.Errorf("the memo answered %v, want its task and words", memo)
	}

	c := &leakClient{t: t, base: s.base, token: ada.AccessToken}
	v := dialVoiceSocket(t, c, bot, port.VoicePipeline)
	v.waitFor(t, func(f map[string]any) bool { return f["type"] == "state" })

	s.expect(t, request{method: nethttp.MethodDelete, path: "/v1/sessions/current"}.as(ada.AccessToken), nethttp.StatusNoContent)

	if got := v.closedWith(); got != websocket.StatusPolicyViolation {
		t.Errorf("the socket of an ended session closed with %v, want 1008", got)
	}

	v.waitFor(t, func(f map[string]any) bool { return f["type"] == "error" && f["code"] == "unauthenticated" })
}

// A server without a speech endpoint refuses dictation with 503 and closes
// a conversation with 1013, each naming the fix.
func TestVoice_withoutASpeechEndpoint(t *testing.T) {
	s, ada := startVoiceServer(t, scripted(), nil)
	bot := s.createBot(t, ada)

	got := sendAudio(t, s, audioPost{ada.AccessToken, "/v1/speech/transcriptions", speech.Say("Hello"), nethttp.StatusServiceUnavailable})
	if got["code"] != "unavailable" || !strings.Contains(fmt.Sprint(got["message"]), "speech.base_url") {
		t.Errorf("dictation answered %v, want unavailable naming the fix", got)
	}

	c := &leakClient{t: t, base: s.base, token: ada.AccessToken}
	v := dialVoiceSocket(t, c, bot, port.VoicePipeline)

	if status := v.closedWith(); status != websocket.StatusTryAgainLater {
		t.Errorf("the socket closed with %v, want 1013", status)
	}

	v.waitFor(t, func(f map[string]any) bool {
		return f["type"] == "error" && f["code"] == "unavailable" && strings.Contains(fmt.Sprint(f["message"]), "speech.base_url")
	})
}
