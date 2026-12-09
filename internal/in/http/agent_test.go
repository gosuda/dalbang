package http_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	nethttp "net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/port"
)

const eventsURL = "ws://dalbang.test/v1/bots/bot-1/events"

// newAgentHandler serves f to pages of publicOrigin.
func newAgentHandler(t *testing.T, f *fakeApp, logger *slog.Logger) nethttp.Handler {
	t.Helper()

	h, err := http.New(f, http.Config{PublicOrigin: publicOrigin}, testBuild, logger)
	if err != nil {
		t.Fatal(err)
	}

	return h
}

func botJSON(b port.Bot) map[string]any {
	return map[string]any{
		"id":           string(b.ID),
		"owner":        string(b.Owner),
		"name":         b.Name,
		"avatar":       string(b.Avatar),
		"model":        map[string]any{"provider": string(b.Model.Provider), "id": b.Model.ID},
		"instructions": b.Instructions,
		"status":       string(b.Status),
		"created_at":   b.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func TestNew_botRoutes(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	p := f.principal
	settings := map[string]any{
		"name": "Scout", "avatar": "sha256-avatar", "instructions": "Answer in Korean.",
		"model": map[string]any{"provider": "anthropic", "id": "claude-opus-5-5"},
	}
	wantSettings := port.BotSettings{
		Name: "Scout", Avatar: "sha256-avatar", Instructions: "Answer in Korean.",
		Model: port.ModelRef{Provider: "anthropic", ID: "claude-opus-5-5"},
	}
	archived := f.bot
	archived.Avatar = ""
	archived.Status = port.BotArchived

	ruleScope := map[string]any{"tool": "fetch", "target": map[string]any{"kind": "domain", "value": "example.com"}}
	ruleJSON := map[string]any{"id": "rule-1", "kind": "allow", "scope": ruleScope}
	ruleInput := port.RuleInput{Kind: port.RuleAllow, Scope: f.rule.Scope}
	builtin := port.Rule{ID: "builtin-ask-gated", Kind: port.RuleAskFirst, Scope: port.RuleScope{Effect: port.EffectGated}, Builtin: true}

	cases := []struct {
		name         string
		method, path string
		body         map[string]any
		bots         []port.Bot
		rules        []port.Rule
		wantStatus   int
		wantBody     map[string]any
		wantCall     any
	}{
		{
			name: "list models", method: "GET", path: "/v1/models",
			wantStatus: 200, wantBody: map[string]any{"models": []any{
				map[string]any{
					"model":       map[string]any{"provider": "xai", "id": "grok-5"},
					"image_input": true, "computer": true, "search": map[string]any{"web": true, "x": true},
				},
				map[string]any{
					"model":       map[string]any{"provider": "openai", "id": "gpt-6-mini"},
					"image_input": false, "computer": false, "search": map[string]any{"web": false, "x": false},
				},
			}},
			wantCall: listModelsCall{p: p},
		},
		{
			name: "list bots", method: "GET", path: "/v1/bots", bots: []port.Bot{f.bot, archived},
			wantStatus: 200, wantBody: map[string]any{"bots": []any{botJSON(f.bot), func() map[string]any {
				b := botJSON(archived)
				delete(b, "avatar")

				return b
			}()}},
			wantCall: listBotsCall{p: p},
		},
		{
			name: "list no bots", method: "GET", path: "/v1/bots",
			wantStatus: 200, wantBody: map[string]any{"bots": []any{}},
			wantCall: listBotsCall{p: p},
		},
		{
			name: "create a bot", method: "POST", path: "/v1/bots", body: settings,
			wantStatus: 201, wantBody: botJSON(f.bot),
			wantCall: createBotCall{p: p, s: wantSettings},
		},
		{
			name: "update a bot", method: "PUT", path: "/v1/bots/bot-1", body: settings,
			wantStatus: 200, wantBody: botJSON(f.bot),
			wantCall: updateBotCall{p: p, id: "bot-1", s: wantSettings},
		},
		{
			name: "archive a bot", method: "POST", path: "/v1/bots/bot-1/archive",
			wantStatus: 200, wantBody: botJSON(f.bot),
			wantCall: archiveBotCall{p: p, id: "bot-1"},
		},
		{
			name: "post a message", method: "POST", path: "/v1/bots/bot-1/messages",
			body:       map[string]any{"text": "내일 일정을 정리해 줘"},
			wantStatus: 201, wantBody: map[string]any{"task_id": "task-1"},
			wantCall: postMessageCall{p: p, bot: "bot-1", msg: port.ChatMessage{Text: "내일 일정을 정리해 줘"}},
		},
		{
			name: "stop a task", method: "POST", path: "/v1/tasks/task-1/stop",
			wantStatus: 204, wantCall: stopTaskCall{p: p, task: "task-1"},
		},
		{
			name: "decide an approval", method: "POST", path: "/v1/approvals/approval-1/decision",
			body:       map[string]any{"verdict": "allow_once"},
			wantStatus: 204,
			wantCall:   decideCall{p: p, id: "approval-1", d: port.ApprovalDecision{Verdict: port.VerdictAllowOnce}},
		},
		{
			name: "always allow with an edited scope", method: "POST", path: "/v1/approvals/approval-1/decision",
			body: map[string]any{"verdict": "always_allow", "scope": map[string]any{
				"tool": "browser", "target": map[string]any{"kind": "domain", "value": "shop.example.com"},
			}},
			wantStatus: 204,
			wantCall: decideCall{p: p, id: "approval-1", d: port.ApprovalDecision{
				Verdict: port.VerdictAlwaysAllow,
				Scope:   &port.RuleScope{Tool: "browser", Target: port.TargetPattern{Kind: port.TargetDomain, Value: "shop.example.com"}},
			}},
		},
		{
			name: "list rules", method: "GET", path: "/v1/rules", rules: []port.Rule{builtin, f.rule},
			wantStatus: 200, wantBody: map[string]any{"rules": []any{
				map[string]any{"id": "builtin-ask-gated", "kind": "ask_first", "scope": map[string]any{"effect": "gated"}, "builtin": true},
				ruleJSON,
			}},
			wantCall: listRulesCall{p: p},
		},
		{
			name: "create a rule", method: "POST", path: "/v1/rules", body: map[string]any{"kind": "allow", "scope": ruleScope},
			wantStatus: 201, wantBody: ruleJSON,
			wantCall: createRuleCall{p: p, in: ruleInput},
		},
		{
			name: "update a rule", method: "PUT", path: "/v1/rules/rule-1", body: map[string]any{"kind": "allow", "scope": ruleScope},
			wantStatus: 200, wantBody: ruleJSON,
			wantCall: updateRuleCall{p: p, id: "rule-1", in: ruleInput},
		},
		{
			name: "delete a rule", method: "DELETE", path: "/v1/rules/rule-1",
			wantStatus: 204, wantCall: deleteRuleCall{p: p, id: "rule-1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			f.bots, f.rules = tc.bots, tc.rules

			body := ""
			if tc.body != nil {
				body = jsonObject(t, tc.body)
			}

			r := newRequest(t, tc.method, tc.path, body)
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)

			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d; body %s", rec.Code, tc.wantStatus, rec.Body)
			}

			if !reflect.DeepEqual(got, tc.wantBody) {
				t.Errorf("body = %v\nwant %v", got, tc.wantBody)
			}

			if calls := f.fakeAgent.recorded(); !reflect.DeepEqual(calls, []any{tc.wantCall}) {
				t.Errorf("calls = %+v, want %+v", calls, tc.wantCall)
			}
		})
	}
}

// Every agent route answers a failed use case with the error contract, and
// runs no use case for a request without a valid bearer token.
func TestNew_botErrors(t *testing.T) {
	t.Parallel()

	routes := []struct{ method, path, body string }{
		{"GET", "/v1/models", ""},
		{"GET", "/v1/bots", ""},
		{"POST", "/v1/bots", `{"name":"Scout","avatar":"","model":{"provider":"xai","id":"grok-5"},"instructions":""}`},
		{"PUT", "/v1/bots/bot-1", `{"name":"Scout","avatar":"","model":{"provider":"xai","id":"grok-5"},"instructions":""}`},
		{"POST", "/v1/bots/bot-1/archive", ""},
		{"POST", "/v1/bots/bot-1/messages", `{"text":"hi"}`},
		{"POST", "/v1/tasks/task-1/stop", ""},
		{"POST", "/v1/approvals/approval-1/decision", `{"verdict":"deny"}`},
		{"GET", "/v1/images/sha256-avatar", ""},
		{"GET", "/v1/rules", ""},
		{"POST", "/v1/rules", `{"kind":"allow","scope":{"tool":"fetch"}}`},
		{"PUT", "/v1/rules/rule-1", `{"kind":"allow","scope":{"tool":"fetch"}}`},
		{"DELETE", "/v1/rules/rule-1", ""},
	}

	failures := []struct {
		err                 error
		wantStatus          int
		wantCode, wantField string
	}{
		{port.ErrNotFound, 404, "not_found", ""},
		{fmt.Errorf("archive: %w", port.ErrConflict), 409, "conflict", ""},
		{fmt.Errorf("rule: %w", port.ErrForbidden), 403, "forbidden", ""},
		{port.ErrExpired, 410, "expired", ""},
		{&port.InvalidError{Field: "model", Reason: "must be offered"}, 400, "invalid", "model"},
		{port.ErrUnavailable, 503, "unavailable", ""},
		{errors.New("disk on fire"), 500, "internal", ""},
	}

	for _, route := range routes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			t.Parallel()

			for _, fail := range failures {
				f := newFakeApp()
				f.fakeAgent.err = fail.err

				r := newRequest(t, route.method, route.path, route.body)
				r.Header.Set("Authorization", "Bearer "+f.accessToken)

				rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)

				if rec.Code != fail.wantStatus || got["code"] != fail.wantCode || (got["field"] != nil) != (fail.wantField != "") {
					t.Errorf("%v: answer %d %v, want %d %s %s", fail.err, rec.Code, got, fail.wantStatus, fail.wantCode, fail.wantField)
				}

				if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
					t.Errorf("%v: Cache-Control = %q, want no-store on an error", fail.err, cc)
				}
			}

			f := newFakeApp()
			r := newRequest(t, route.method, route.path, route.body)
			r.Header.Set("Authorization", "Bearer "+f.accessToken+"x")

			if rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r); rec.Code != 401 || got["code"] != "unauthenticated" {
				t.Errorf("a wrong token got %d %v, want 401 unauthenticated", rec.Code, got)
			}

			if calls := f.fakeAgent.recorded(); len(calls) != 0 {
				t.Errorf("calls = %+v, want none without authentication", calls)
			}
		})
	}
}

func TestNew_botRequestBodies(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, path, body, wantField string
	}{
		{"unknown bot field", "/v1/bots", `{"name":"Scout","model":{"provider":"xai","id":"grok-5"},"temperature":1}`, "body"},
		{"unknown model field", "/v1/bots", `{"name":"Scout","model":{"provider":"xai","id":"grok-5","tier":"pro"}}`, "body"},
		{"model as a string", "/v1/bots", `{"name":"Scout","model":"grok-5"}`, "model"},
		{"unknown message field", "/v1/bots/bot-1/messages", `{"text":"hi","images":[]}`, "body"},
		{"verdict as a bool", "/v1/approvals/approval-1/decision", `{"verdict":true}`, "verdict"},
		{"unknown rule field", "/v1/rules", `{"kind":"allow","scope":{"tool":"fetch"},"builtin":true}`, "body"},
		{"scope as a string", "/v1/rules", `{"kind":"allow","scope":"fetch"}`, "scope"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			r := newRequest(t, "POST", tc.path, tc.body)
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
			if rec.Code != 400 || got["code"] != "invalid" || got["field"] != tc.wantField {
				t.Errorf("answer %d %v, want 400 invalid %s", rec.Code, got, tc.wantField)
			}

			if calls := f.fakeAgent.recorded(); len(calls) != 0 {
				t.Errorf("calls = %+v, want none for a refused body", calls)
			}
		})
	}
}

// A path with several methods names all of them in Allow.
func TestNew_botWrongMethod(t *testing.T) {
	t.Parallel()

	cases := []struct{ method, path, wantAllow string }{
		{"DELETE", "/v1/bots", "GET, POST"},
		{"GET", "/v1/bots/bot-1", "PUT"},
		{"GET", "/v1/bots/bot-1/messages", "POST"},
		{"POST", "/v1/images/sha256-avatar", "GET"},
		{"POST", "/v1/rules/rule-1", "PUT, DELETE"},
	}

	for _, tc := range cases {
		f := newFakeApp()
		r := newRequest(t, tc.method, tc.path, "")
		r.Header.Set("Authorization", "Bearer "+f.accessToken)

		rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)

		if rec.Code != 400 || got["field"] != "method" || rec.Header().Get("Allow") != tc.wantAllow {
			t.Errorf("%s %s: %d %v Allow %q, want 400 method Allow %q",
				tc.method, tc.path, rec.Code, got, rec.Header().Get("Allow"), tc.wantAllow)
		}
	}
}

func TestNew_image(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	r := newRequest(t, "GET", "/v1/images/sha256-avatar", "")
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	rec := httptest.NewRecorder()
	newAgentHandler(t, f, discardLogs()).ServeHTTP(rec, r)

	wantHeader := map[string]string{
		"Content-Type":           "image/png",
		"Content-Length":         fmt.Sprint(len(f.image)),
		"Cache-Control":          "private, max-age=31536000, immutable",
		"X-Content-Type-Options": "nosniff",
	}
	for name, want := range wantHeader {
		if got := rec.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}

	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), f.image) {
		t.Errorf("answer %d %q, want 200 with the image", rec.Code, rec.Body)
	}

	if calls := f.fakeAgent.recorded(); !reflect.DeepEqual(calls, []any{imageCall{p: f.principal, ref: "sha256-avatar"}}) {
		t.Errorf("calls = %+v, want the image of the caller", calls)
	}
}

// dialEvents dials the events socket of bot-1 with query from the public
// origin. Call it inside a synctest bubble; the returned function closes the
// socket and stops the server.
func dialEvents(t *testing.T, f *fakeApp, query string, logger *slog.Logger) (*websocket.Conn, func()) {
	t.Helper()

	client, stop := serveOnPipes(newAgentHandler(t, f, logger))

	conn, resp, err := websocket.Dial(t.Context(), eventsURL+query, &websocket.DialOptions{
		HTTPClient: client,
		HTTPHeader: originHeader(publicOrigin),
	})
	if err != nil {
		stop()
		t.Fatalf("dial the events: %v (answer %+v)", err, resp)
	}

	return conn, func() {
		_ = conn.CloseNow()

		synctest.Wait()
		stop()
	}
}

func TestNew_events(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := newFakeApp()
		f.watchDone = make(chan error, 1)

		conn, stop := dialEvents(t, f, "?after=6", discardLogs())
		defer stop()

		sendAuth(t, conn, f.accessToken)

		want := []map[string]any{
			{
				"type": "event", "seq": 7.0, "id": "event-7", "kind": "message.posted", "kind_version": 1.0,
				"time":    "2026-12-02T08:01:00Z",
				"payload": map[string]any{"task_id": "task-1", "from": "user", "text": "안녕"},
			},
			{
				"type": "event", "seq": 9.0, "id": "event-9", "kind": "task.state_changed", "kind_version": 1.0,
				"time":    "2026-12-02T08:02:00Z",
				"payload": map[string]any{"task_id": "task-1", "from": "idle", "to": "thinking"},
			},
		}
		for _, w := range want {
			if got := readJSONFrame(t, conn); !reflect.DeepEqual(got, w) {
				t.Errorf("frame = %v\nwant %v", got, w)
			}
		}

		if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
			t.Fatalf("close: %v", err)
		}

		if err := <-f.watchDone; err == nil {
			t.Error("WatchBot went on after the client closed the socket")
		}

		if calls := f.fakeAgent.recorded(); !reflect.DeepEqual(calls, []any{watchBotCall{p: f.principal, w: port.BotCursor{Bot: "bot-1", After: 6}}}) {
			t.Errorf("calls = %+v, want one watch of bot-1 after 6", calls)
		}
	})
}

// The stream ends with an error frame and close status as the screen
// socket's do: a session that ends, a bot that is not the caller's, and a
// frame from the client after auth.
func TestNew_eventsEnd(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		end        func(t *testing.T, conn *websocket.Conn, f *fakeApp)
		err        error
		want       errorWant
		wantStatus websocket.StatusCode
	}{
		{
			name: "session ends",
			end: func(t *testing.T, conn *websocket.Conn, f *fakeApp) {
				readJSONFrame(t, conn)
				readJSONFrame(t, conn)
				f.fakeAgent.watchEnd <- fmt.Errorf("the session has ended: %w", port.ErrUnauthenticated)
			},
			want: errorWant{code: "unauthenticated"}, wantStatus: websocket.StatusPolicyViolation,
		},
		{
			name: "not the caller's bot", err: port.ErrNotFound,
			end:  func(*testing.T, *websocket.Conn, *fakeApp) {},
			want: errorWant{code: "not_found"}, wantStatus: websocket.StatusPolicyViolation,
		},
		{
			name: "storage down", err: fmt.Errorf("read events: %w", port.ErrUnavailable),
			end:  func(*testing.T, *websocket.Conn, *fakeApp) {},
			want: errorWant{code: "unavailable"}, wantStatus: websocket.StatusTryAgainLater,
		},
		{
			name: "a frame after auth",
			end: func(t *testing.T, conn *websocket.Conn, _ *fakeApp) {
				readJSONFrame(t, conn)
				readJSONFrame(t, conn)
				sendJSON(t, conn, map[string]any{"type": "ack", "seq": 9})
			},
			want: errorWant{code: "invalid", field: "frame"}, wantStatus: websocket.StatusPolicyViolation,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				f.fakeAgent.err = tc.err
				f.watchDone = make(chan error, 1)

				conn, stop := dialEvents(t, f, "", discardLogs())
				defer stop()

				sendAuth(t, conn, f.accessToken)
				tc.end(t, conn, f)
				wantError(t, conn, tc.want)
				wantClose(t, conn, tc.wantStatus)
				<-f.watchDone
			})
		})
	}
}

func TestNew_eventsHandshake(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, query string
		header      nethttp.Header
		wantStatus  int
		wantCode    string
		wantField   string
	}{
		{"negative after", "?after=-1", originHeader(publicOrigin), 400, "invalid", "after"},
		{"after not a number", "?after=7th", originHeader(publicOrigin), 400, "invalid", "after"},
		{"two afters", "?after=1&after=2", originHeader(publicOrigin), 400, "invalid", "after"},
		{"another origin", "", originHeader("https://evil.example"), 403, "forbidden", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			r := newRequest(t, "GET", "/v1/bots/bot-1/events"+tc.query, "")

			maps.Copy(r.Header, tc.header)

			rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
			if rec.Code != tc.wantStatus || got["code"] != tc.wantCode || (got["field"] != nil) != (tc.wantField != "") {
				t.Errorf("answer %d %v, want %d %s %s", rec.Code, got, tc.wantStatus, tc.wantCode, tc.wantField)
			}

			if calls := f.fakeAgent.recorded(); len(calls) != 0 {
				t.Errorf("calls = %+v, want none for a refused handshake", calls)
			}
		})
	}

	t.Run("a refused token", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			f := newFakeApp()

			conn, stop := dialEvents(t, f, "", discardLogs())
			defer stop()

			sendAuth(t, conn, f.accessToken+"x")
			wantError(t, conn, errorWant{replyTo: "auth", code: "unauthenticated"})
			wantClose(t, conn, websocket.StatusPolicyViolation)

			if calls := f.fakeAgent.recorded(); len(calls) != 0 {
				t.Errorf("calls = %+v, want none from a refused socket", calls)
			}
		})
	})
}

// A client that reads its events answers the pings, so its socket stays
// however long no event comes.
func TestNew_eventsKeepAlive(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := newFakeApp()
		f.events = nil
		closed := make(chan struct{})

		var reader sync.WaitGroup
		defer reader.Wait()

		conn, stop := dialEvents(t, f, "", discardLogs())
		defer stop()

		sendAuth(t, conn, f.accessToken)

		reader.Go(func() {
			defer close(closed)

			_, _ = closeStatus(conn)
		})

		time.Sleep(10 * pingInterval)
		synctest.Wait()

		select {
		case <-closed:
			t.Fatal("the server closed an events socket whose client answers its pings")
		default:
		}
	})
}

// A client that stops reading must not hold up its bot's events: the watch
// ends once a frame has waited 10 s to go out.
func TestNew_eventsSlowClient(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := newFakeApp()
		f.watchDone = make(chan error, 1)

		conn, stop := dialEvents(t, f, "", discardLogs())
		defer stop()

		sendAuth(t, conn, f.accessToken)

		time.Sleep(writeTimeout - time.Nanosecond)
		synctest.Wait()

		select {
		case err := <-f.watchDone:
			t.Fatalf("the watch ended with %v before a frame waited %v", err, writeTimeout)
		default:
		}

		time.Sleep(time.Nanosecond)
		synctest.Wait()

		select {
		case err := <-f.watchDone:
			if err == nil || errors.Is(err, context.Canceled) {
				t.Errorf("the watch ended with %v, want the failed send", err)
			}
		default:
			t.Fatalf("the watch of a client that has not read for %v goes on", writeTimeout)
		}
	})
}

// A client that closes its socket ends the watch, and the server logs no
// failure for it.
func TestNew_eventsClientCloses(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var logs lockedBuffer

		f := newFakeApp()
		f.watchDone = make(chan error, 1)

		conn, stop := dialEvents(t, f, "", slog.New(slog.NewJSONHandler(&logs, nil)))
		defer stop()

		sendAuth(t, conn, f.accessToken)
		readJSONFrame(t, conn)
		readJSONFrame(t, conn)

		if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
			t.Fatalf("close: %v", err)
		}

		<-f.watchDone
		synctest.Wait()

		out := logs.String()
		if len(logRecords(t, out, "request")) != 1 {
			t.Fatalf("the logs hold no line for the socket's request, so they prove nothing:\n%s", out)
		}

		if failed := logRecords(t, out, "request failed"); len(failed) != 0 {
			t.Errorf("a client that closed its socket was logged as a failure: %v", failed)
		}
	})
}

func TestNew_eventsMessageSize(t *testing.T) {
	t.Parallel()

	const maxEventsMessageBytes = 4 << 10

	cases := []struct {
		name   string
		size   int
		wantOK bool
	}{
		{"at the limit", maxEventsMessageBytes, true},
		{"a byte past the limit", maxEventsMessageBytes + 1, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()

				conn, stop := dialEvents(t, f, "", discardLogs())
				defer stop()

				// The token is padded with spaces, which no token holds, so an
				// accepted message proves only that the size passed.
				head := `{"type":"auth","access_token":"` + f.accessToken
				f.accessToken += strings.Repeat(" ", tc.size-len(head)-len(`"}`))
				sendAuth(t, conn, f.accessToken)

				if !tc.wantOK {
					wantClose(t, conn, websocket.StatusMessageTooBig)

					return
				}

				if frame := readJSONFrame(t, conn); frame["type"] != "event" {
					t.Errorf("first frame = %v, want an event", frame)
				}
			})
		})
	}
}
