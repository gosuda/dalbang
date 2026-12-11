package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	nethttp "net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

// The Wave 7 round trip through serve's wiring and the HTTP API, as the
// native app and the web app make it: the native app signs in through the
// browser with PKCE, the web session subscribes to Web Push, a gated call
// raises a card, the push reaches an in-process push service, and the
// native app's acknowledgement ends the escalation before its email rung.
// An attention no device acknowledges reaches the email rung. What the
// server sends on the way is held to the recorded wire file that the
// client's decoders read in app/test/api/native_wire_test.dart.

// nativeWireFile is the recorded server output both sides read.
const nativeWireFile = "../../app/test/testdata/wire/native.json"

// nativeEmailAfter leaves the acknowledgement seconds before the email
// rung, so a slow machine cannot race them.
const nativeEmailAfter = 3 * time.Second

func TestNativeApp_signInPushAcknowledge(t *testing.T) {
	service := newPushService(t)
	browser := newLeakBrowser(t)
	mailer := &recordingMailer{}
	commands := &commandLog{}
	m := scripted()

	s := startInProcess(t, t.TempDir(), app.Computers{Host: computer.NewHost(testDesktop(), commands.exec), Screens: rfb.Dialer{}},
		func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
			ag, err := config{}.agent(blobs, logger)
			ag.Model = m
			ag.Notices = app.Notices{
				Pusher: service.client(t), Mailer: mailer, Origin: "https://dalbang.example.org",
				Escalation: port.EscalationOptions{PushAfter: 50 * time.Millisecond, EmailAfter: nativeEmailAfter},
			}

			return ag, err
		})

	_, web := s.claim(t)
	wire := map[string]any{"server_status": decodeAnswer[map[string]any](t, s.expect(t, get("/v1/server/status").as(web.AccessToken), nethttp.StatusOK))}

	token, native := signInNativeApp(t, s, web)
	wire["app_sign_in_token"] = token

	subscription := map[string]any{
		"endpoint": "https://push.example.com/send/" + rand.Text(),
		"keys":     map[string]string{"p256dh": base64.RawURLEncoding.EncodeToString(browser.key.PublicKey().Bytes()), "auth": base64.RawURLEncoding.EncodeToString(browser.auth)},
	}
	s.expect(t, post("/v1/push-subscriptions", subscription).as(web.AccessToken), nethttp.StatusCreated)
	wire["push_subscription_request"] = subscription

	bot := s.createBot(t, web)
	events := watchBot(t, s, bot, native)

	m.Script(model.Calls(model.Call("call-push", "shell", map[string]string{"command": "git push origin main"})), model.Text("Pushed."))
	task := s.post(t, web, bot, "Push my work")

	raised := events.until(t, func(e eventFrame) bool { return e.Kind == port.KindAttentionRaised })
	attention := decodePayload[port.AttentionRaised](t, raised[len(raised)-1])
	card := approvalOf(t, raised)
	wire["attention_raised"] = raised[len(raised)-1]

	waitFor(t, "the card's push", func() bool { return service.count() >= 1 })

	pushed := decodeAnswer[port.AttentionPush](t, service.decrypted(t, browser))
	want := port.AttentionPush{Attention: attention.Attention, Bot: bot, Kind: port.AttentionApproval, Subject: string(card), Title: attention.Title, Body: attention.Body}
	if pushed != want {
		t.Errorf("the push %+v, want %+v", pushed, want)
	}
	wire["push"] = pushed

	s.expect(t, post("/v1/attentions/"+string(attention.Attention)+"/acknowledge", nil).as(native.AccessToken), nethttp.StatusNoContent)

	ended := events.until(t, func(e eventFrame) bool { return e.Kind == port.KindAttentionEnded })
	end := decodePayload[port.AttentionEnded](t, ended[len(ended)-1])
	if want := (port.AttentionEnded{Attention: attention.Attention, Subject: attention.Subject, Outcome: port.AttentionAcknowledged}); end != want {
		t.Errorf("attention.ended %+v, want the acknowledged %+v", end, want)
	}
	wire["attention_ended"] = ended[len(ended)-1]

	time.Sleep(nativeEmailAfter + time.Second)

	if got := mailer.emails(); len(got) != 0 {
		t.Errorf("an acknowledged attention was emailed: %+v", got)
	}
	if commands.ran("git push origin main") {
		t.Error("the acknowledgement ran the gated command: an acknowledgement decides nothing")
	}

	s.expect(t, post("/v1/approvals/"+string(card)+"/decision", decisionBody{Verdict: port.VerdictAllowOnce}).as(native.AccessToken), nethttp.StatusNoContent)
	events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, task) })

	if !commands.ran("git push origin main") {
		t.Error("the gated command did not run after the native app's allow_once")
	}

	wantWire(t, wire)
	unacknowledgedIsEmailed(t, s, m, web)
	waitFor(t, "the card's email", func() bool { return len(mailer.emails()) >= 1 })

	if got := mailer.emails()[0]; got.To != "ada@example.com" || !strings.Contains(got.Subject, "approval") {
		t.Errorf("the email %+v, want one to ada@example.com about the approval", got)
	}
}

// unacknowledgedIsEmailed raises a card that no device acknowledges, so
// its escalation goes on to the email rung.
func unacknowledgedIsEmailed(t *testing.T, s *inProcess, m *model.Model, web sessionBody) {
	t.Helper()

	bot := s.createBot(t, web)
	events := watchBot(t, s, bot, web)

	m.Script(model.Calls(model.Call("call-tag", "shell", map[string]string{"command": "git push origin v1"})), model.Text("Tagged."))
	s.post(t, web, bot, "Push the tag")
	events.until(t, func(e eventFrame) bool { return e.Kind == port.KindAttentionRaised })
}

// signInNativeApp makes the native app's sign-in: the browser session web
// approves a code for a loopback redirect, and the app exchanges it with
// its verifier, as app/lib/api/http_api.dart's exchangeAppCode sends it.
// The new session reads the same account, and the spent code exchanges no
// more.
func signInNativeApp(t *testing.T, s *inProcess, web sessionBody) (map[string]any, sessionBody) {
	t.Helper()

	verifier := strings.Repeat(rand.Text(), 2)
	sum := sha256.Sum256([]byte(verifier))
	redirect := "http://127.0.0.1:49152/oauth/callback"

	code := decodeAnswer[struct{ Code string }](t, s.expect(t, post("/v1/app-sign-in/codes", map[string]string{
		"redirect_uri": redirect, "code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]),
	}).as(web.AccessToken), nethttp.StatusCreated)).Code

	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "client_id": {"dalbang"}, "code_verifier": {verifier}}

	status, answer := exchangeCode(t, s, form)
	if status != nethttp.StatusOK {
		t.Fatalf("the token exchange answered %d: %s", status, answer)
	}

	native := decodeAnswer[sessionBody](t, answer)
	if s.me(t, native) != s.me(t, web) {
		t.Error("the native app's session reads another account")
	}

	if status, again := exchangeCode(t, s, form); status != nethttp.StatusBadRequest || !bytes.Contains(again, []byte("invalid_grant")) {
		t.Errorf("the spent code exchanged again: %d %s", status, again)
	}

	return decodeAnswer[map[string]any](t, answer), native
}

func exchangeCode(t *testing.T, s *inProcess, form url.Values) (int, []byte) {
	t.Helper()

	req, err := nethttp.NewRequestWithContext(t.Context(), nethttp.MethodPost, s.base+"/v1/app-sign-in/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Dalbang-Api", "1")

	resp, err := nethttp.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	var answer bytes.Buffer
	if _, err := answer.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}

	return resp.StatusCode, answer.Bytes()
}

// approvalOf is the card of the one approval.requested in seen.
func approvalOf(t *testing.T, seen []eventFrame) port.ApprovalID {
	t.Helper()

	i := slices.IndexFunc(seen, func(e eventFrame) bool { return e.Kind == port.KindApprovalRequested })
	if i < 0 {
		t.Fatal("the attention came before its card")
	}

	return decodePayload[port.ApprovalCard](t, seen[i]).ID
}

// TestNativeApp_pushWorkerReadsThePush holds the service worker to the
// push's plaintext: every field app/web/push/sw.js reads of a push is one
// the server sends.
func TestNativeApp_pushWorkerReadsThePush(t *testing.T) {
	worker, err := os.ReadFile("../../app/web/push/sw.js")
	if err != nil {
		t.Fatal(err)
	}

	sent, err := json.Marshal(port.AttentionPush{})
	if err != nil {
		t.Fatal(err)
	}

	var fields map[string]any
	if err := json.Unmarshal(sent, &fields); err != nil {
		t.Fatal(err)
	}

	read := regexp.MustCompile(`\bpush\.([a-z_]+)`).FindAllSubmatch(worker, -1)
	if len(read) == 0 {
		t.Fatal("sw.js reads no field of the push, so this check proves nothing")
	}

	for _, field := range read {
		if _, ok := fields[string(field[1])]; !ok {
			t.Errorf("sw.js reads push.%s, which the server's push does not carry", field[1])
		}
	}
}

// wantWire compares got, with each value that differs per run replaced as
// wireStable says, with the recorded wire file.
func wantWire(t *testing.T, got map[string]any) {
	t.Helper()

	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}

	var generic any
	if err := json.Unmarshal(encoded, &generic); err != nil {
		t.Fatal(err)
	}

	var stable bytes.Buffer

	enc := json.NewEncoder(&stable)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")

	if err := enc.Encode(wireStable("", generic)); err != nil {
		t.Fatal(err)
	}

	recorded, err := os.ReadFile(nativeWireFile)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(stable.Bytes(), recorded) {
		t.Errorf("the server's wire differs from %s, which the client's decoders read; the server sends:\n%s", nativeWireFile, stable.Bytes())
	}
}

// wireStable replaces the values that differ per run, at any depth, as
// stableLeaf says.
func wireStable(key string, v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = wireStable(k, x)
		}

		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = wireStable(key, x)
		}

		return out
	default:
		return stableLeaf(key, v)
	}
}

// stableTimes are the keys whose values are times.
var stableTimes = []string{"time", "created_at", "access_expires_at", "refresh_expires_at", "expires_at"}

// stableLeaf replaces identifiers, tokens, keys and the words a person
// reads by their key's name, times by one fixed time, and seq by 1, so the
// file holds the fields and kinds of value, not wording.
func stableLeaf(key string, v any) any {
	if _, ok := v.(float64); ok && key == "seq" {
		return 1
	}

	if _, ok := v.(string); !ok {
		return v
	}

	switch {
	case slices.Contains(stableTimes, key):
		return "2026-01-02T03:04:05Z"
	case key == "id" || strings.HasSuffix(key, "_id") || strings.HasSuffix(key, "_token") ||
		slices.Contains([]string{"push_key", "endpoint", "p256dh", "auth", "title", "body"}, key):
		return "<" + key + ">"
	default:
		return v
	}
}
