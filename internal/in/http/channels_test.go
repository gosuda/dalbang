package http_test

import (
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestNew_createChannel: a channel input reaches the use case as its
// kind's spec, and the answer shows the channel with its kind's fields,
// state and problem, every time in UTC.
func TestNew_createChannel(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	r := newRequest(t, "POST", "/v1/bots/bot-1/channels", `{"spec":{"kind":"slack","app_token_item":"item-app","bot_token_item":"item-bot"},"enabled":true}`)
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
	if rec.Code != 201 {
		t.Fatalf("create answered %d %s", rec.Code, rec.Body)
	}

	want := createChannelCall{"bot-1", port.ChannelInput{Spec: port.SlackChannel{AppToken: "item-app", BotToken: "item-bot"}, Enabled: true}}
	if calls := f.fakeChannels.recorded(); len(calls) != 1 || !reflect.DeepEqual(calls[0], want) {
		t.Errorf("the use case got %+v, want %+v", calls, want)
	}

	created := f.fakeChannels.channel.CreatedAt.UTC()
	wantBody := map[string]any{
		"id": "channel-1", "bot_id": "bot-1", "enabled": true, "state": "failed", "problem": "credentials",
		"spec":       map[string]any{"kind": "slack", "app_token_item": "item-app", "bot_token_item": "item-bot"},
		"created_at": created.Format(time.RFC3339Nano), "updated_at": created.Add(time.Hour).Format(time.RFC3339Nano),
	}

	if !reflect.DeepEqual(got, wantBody) {
		t.Errorf("create answered %v, want %v", got, wantBody)
	}
}

// TestNew_channelSpecOfOneKind: a spec that carries a field of another
// kind is refused as invalid before any use case runs; a mailbox spec
// reaches the use case whole.
func TestNew_channelSpecOfOneKind(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	h := newAgentHandler(t, f, discardLogs())

	r := newRequest(t, "PUT", "/v1/channels/channel-1", `{"spec":{"kind":"teams","app_id":"a","login_item":"item-1"}}`)
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	if rec, got := serve(t, h, r); rec.Code != 400 || got["field"] != "spec.kind" {
		t.Errorf("a spec with a field of another kind answered %d %v, want invalid for spec.kind", rec.Code, got)
	}

	r = newRequest(t, "PUT", "/v1/channels/channel-1", `{"spec":{"kind":"mailbox","login_item":"item-1","address":"bot@example.com",
		"imap_host":"imap.example.com","imap_port":993,"smtp_host":"smtp.example.com","smtp_port":465,"folder":"INBOX"},"enabled":false}`)
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	if rec, _ := serve(t, h, r); rec.Code != 200 {
		t.Fatalf("update answered %d %s", rec.Code, rec.Body)
	}

	want := updateChannelCall{"channel-1", port.ChannelInput{Spec: port.MailboxChannel{
		Login: "item-1", Address: "bot@example.com", IMAPHost: "imap.example.com", IMAPPort: 993, SMTPHost: "smtp.example.com", SMTPPort: 465, Folder: "INBOX",
	}}}

	if calls := f.fakeChannels.recorded(); len(calls) != 1 || !reflect.DeepEqual(calls[0], want) {
		t.Errorf("the use case got %+v, want %+v", calls, want)
	}
}

// TestNew_teamsActivity: Bot Framework's post needs no session; its
// Authorization header and body reach the use case as sent, whose refusal
// is the answer, and a body past the cap is invalid.
func TestNew_teamsActivity(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	h := newAgentHandler(t, f, discardLogs())
	body := `{"type":"message","text":"Hi"}`

	r := newRequest(t, "POST", "/v1/channels/channel-1/teams/activities", body)
	r.Header.Set("Authorization", "Bearer signed-by-bot-framework")

	if rec, _ := serve(t, h, r); rec.Code != 200 {
		t.Fatalf("an activity answered %d %s", rec.Code, rec.Body)
	}

	want := teamsActivityCall{"channel-1", "Bearer signed-by-bot-framework", body}
	if calls := f.fakeChannels.recorded(); len(calls) != 1 || calls[0] != want {
		t.Errorf("the use case got %+v, want %+v", calls, want)
	}

	f.fakeChannels.err = port.ErrUnauthenticated
	if rec, got := serve(t, h, newRequest(t, "POST", "/v1/channels/channel-1/teams/activities", body)); rec.Code != 401 || got["code"] != "unauthenticated" {
		t.Errorf("a refused activity answered %d %v, want 401 unauthenticated", rec.Code, got)
	}

	huge := newRequest(t, "POST", "/v1/channels/channel-1/teams/activities", strings.Repeat("a", 256<<10+1))
	if rec, got := serve(t, h, huge); rec.Code != 400 || got["field"] != "body" {
		t.Errorf("an activity past the cap answered %d %v, want invalid for body", rec.Code, got)
	}
}

// TestNew_startXLink: the link starts with the caller's session, hands
// the use case the return its return_to names, web when it names none, and
// answers the sign-in URL; a return that is none of them is invalid.
func TestNew_startXLink(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	h := newAgentHandler(t, f, discardLogs())

	for _, path := range []string{"/v1/bots/bot-1/x-link", "/v1/bots/bot-1/x-link?return_to=app", "/v1/bots/bot-1/x-link?return_to=email"} {
		r := newRequest(t, "POST", path, "")
		r.Header.Set("Authorization", "Bearer "+f.accessToken)

		rec, got := serve(t, h, r)

		switch {
		case strings.HasSuffix(path, "email"):
			if rec.Code != 400 || got["field"] != "return_to" {
				t.Errorf("%s answered %d %v, want invalid for return_to", path, rec.Code, got)
			}
		case rec.Code != 200 || got["sign_in_url"] != f.fakeChannels.signInURL:
			t.Errorf("%s answered %d %v, want the sign-in URL", path, rec.Code, got)
		}
	}

	want := []any{startXLinkCall{"bot-1", port.XReturnWeb}, startXLinkCall{"bot-1", port.XReturnApp}}
	if calls := f.fakeChannels.recorded(); !reflect.DeepEqual(calls, want) {
		t.Errorf("the use case got %+v, want %+v", calls, want)
	}
}

const xLandingPath = "/v1/x/oauth/callback?state=s1&code=the-code"

// TestNew_xLandingHandsTheWebClientItsHandoff: X's redirect carries no
// session, yet lands the link with the state and code it carries; the page
// that answers posts the handoff on the X link's BroadcastChannel under a
// policy that admits that one script, and no header or log keeps a secret.
func TestNew_xLandingHandsTheWebClientItsHandoff(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	rec, logs := landed(t, f, "GET", xLandingPath)

	if calls := f.fakeChannels.recorded(); rec.Code != 200 || len(calls) != 1 || calls[0] != (landXLinkCall{"s1", "the-code"}) {
		t.Fatalf("answer %d, use cases %+v; want 200 and one landing of s1 with the code", rec.Code, calls)
	}

	wantPrivatePage(t, rec)
	wantOneScript(t, rec)
	wantPostedHandoff(t, rec.Body.String(), "dalbang-x-link")
	wantNoSecretOutsideTheBody(t, rec, logs, "the-handoff", "the-code")
}

// TestNew_xLandingLinksTheAppItsHandoff: a link started for the app lands
// the same way, and its page runs no script: it links the app at
// dalbang://x-link with the handoff in the link's fragment.
func TestNew_xLandingLinksTheAppItsHandoff(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	f.fakeChannels.xReturn = port.XReturnApp
	rec, logs := landed(t, f, "GET", xLandingPath)

	if rec.Code != 200 || strings.Contains(rec.Body.String(), "<script") || strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src") {
		t.Fatalf("answer %d %s with the policy %q, want a page with no script", rec.Code, rec.Body, rec.Header().Get("Content-Security-Policy"))
	}

	wantPrivatePage(t, rec)
	wantAppLink(t, rec.Body.String(), "x-link")
	wantNoSecretOutsideTheBody(t, rec, logs, "the-handoff", "the-code")
}

// TestNew_finishXLink: a finish needs a session, hands the use case the
// state and the secret, and answers the channel the link made.
func TestNew_finishXLink(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	h := newAgentHandler(t, f, discardLogs())
	body := `{"state":"s1","handoff":"the-handoff"}`

	if rec, _ := serve(t, h, newRequest(t, "POST", "/v1/x/oauth/finish", body)); rec.Code != 401 {
		t.Errorf("a finish without a session answered %d, want 401", rec.Code)
	}

	r := newRequest(t, "POST", "/v1/x/oauth/finish", body)
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	rec, got := serve(t, h, r)
	if spec, _ := got["spec"].(map[string]any); rec.Code != 200 || spec["username"] != "ada_lovelace" {
		t.Errorf("the finish answered %d %v, want the X channel of ada_lovelace", rec.Code, got)
	}

	if calls := f.fakeChannels.recorded(); len(calls) != 1 || calls[0] != (finishXLinkCall{"s1", "the-handoff"}) {
		t.Errorf("the use case got %+v, want the finish of s1 with the-handoff", calls)
	}
}

// serveRaw serves r with h and returns the answer and its body as text.
func serveRaw(t *testing.T, h nethttp.Handler, r *nethttp.Request) (*nethttp.Response, string) {
	t.Helper()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	res := rec.Result()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(string(body), "<!doctype html>") {
		t.Errorf("the body is no HTML page: %q", body)
	}

	return res, string(body)
}

// TestNew_xLinkCallbackFails: an error from X, or a parameter missing or
// given twice, answers 400 without the use case, and the use case's refusal
// answers its status, each with the page that says the link failed and no
// handoff.
func TestNew_xLinkCallbackFails(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	h := newAgentHandler(t, f, discardLogs())

	for _, address := range []string{"/v1/x/oauth/callback?error=access_denied&state=s1", "/v1/x/oauth/callback?state=s1&state=s2&code=c1", "/v1/x/oauth/callback?state=s1"} {
		if res, page := serveRaw(t, h, newRequest(t, "GET", address, "")); res.StatusCode != 400 || !strings.Contains(page, "Link failed") || strings.Contains(page, "<script") {
			t.Errorf("%s answered %d %q, want 400 and the failure page", address, res.StatusCode, page)
		}
	}

	f.fakeChannels.err = port.ErrExpired
	if res, page := serveRaw(t, h, newRequest(t, "GET", "/v1/x/oauth/callback?state=s2&code=c2", "")); res.StatusCode != 410 || !strings.Contains(page, "Link failed") || strings.Contains(page, "<script") {
		t.Errorf("a lapsed link answered %d %q, want 410 and the failure page", res.StatusCode, page)
	}

	if calls := f.fakeChannels.recorded(); len(calls) != 1 {
		t.Errorf("the use case got %+v, want only the last callback", calls)
	}
}
