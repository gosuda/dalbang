package http_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	nethttp "net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/port"
)

const testVersion = "v0.0.0-test"

// testBuild has a site that stands in for the web client: it names the
// path it was asked for.
var testBuild = http.Build{
	Version: testVersion,
	Site: nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		_, _ = io.WriteString(w, "site "+r.URL.Path)
	}),
}

func newHandler(t *testing.T, f *fakeApp) nethttp.Handler {
	t.Helper()

	h, err := http.New(f, http.Config{}, testBuild, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	return h
}

// newRequest builds a request that sends body as JSON when body is not
// empty.
func newRequest(t *testing.T, method, path, body string) *nethttp.Request {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}

	return r
}

func serve(t *testing.T, h nethttp.Handler, r *nethttp.Request) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)

	if rec.Body.Len() == 0 {
		return rec, nil
	}

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s %s: response body %q is not a JSON object: %v", r.Method, r.URL.Path, rec.Body, err)
	}

	return rec, body
}

func jsonObject(t *testing.T, fields map[string]any) string {
	t.Helper()

	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func sessionJSON(s port.Session) map[string]any {
	return map[string]any{
		"access_token":       s.AccessToken,
		"access_expires_at":  s.AccessExpiresAt.UTC().Format(time.RFC3339Nano),
		"refresh_token":      s.RefreshToken,
		"refresh_expires_at": s.RefreshExpiresAt.UTC().Format(time.RFC3339Nano),
	}
}

func TestNew_routes(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	password := rand.Text()

	cases := []struct {
		name         string
		method, path string
		body         map[string]any
		bearer       bool
		wantStatus   int
		wantBody     map[string]any
		wantCall     any
	}{
		{
			name: "liveness", method: "GET", path: "/healthz",
			wantStatus: 200, wantBody: map[string]any{"status": "ok"},
		},
		{
			name: "readiness", method: "GET", path: "/readyz",
			wantStatus: 200, wantBody: map[string]any{"status": "ok"}, wantCall: readyCall{},
		},
		{
			name: "version", method: "GET", path: "/v1/version",
			wantStatus: 200, wantBody: map[string]any{"server": testVersion, "api": float64(1)},
		},
		{
			name: "setup", method: "POST", path: "/v1/setup",
			body:       map[string]any{"token": "setup-token", "email": "ada@example.com", "name": "Ada", "password": password},
			wantStatus: 201, wantBody: sessionJSON(f.session),
			wantCall: port.SetupClaim{Token: "setup-token", Email: "ada@example.com", Name: "Ada", Password: password},
		},
		{
			name: "sign in", method: "POST", path: "/v1/sessions",
			body:       map[string]any{"email": "ada@example.com", "password": password},
			wantStatus: 201, wantBody: sessionJSON(f.session),
			wantCall: port.Credentials{Email: "ada@example.com", Password: password},
		},
		{
			name: "refresh", method: "POST", path: "/v1/sessions/refresh",
			body:       map[string]any{"refresh_token": "old-refresh-token"},
			wantStatus: 200, wantBody: sessionJSON(f.session),
			wantCall: refreshCall{refreshToken: "old-refresh-token"},
		},
		{
			name: "sign out", method: "DELETE", path: "/v1/sessions/current", bearer: true,
			wantStatus: 204, wantCall: signOutCall{p: f.principal},
		},
		{
			name: "me", method: "GET", path: "/v1/me", bearer: true,
			wantStatus: 200, wantBody: map[string]any{
				"id":         "account-ada",
				"email":      "ada@example.com",
				"name":       "Ada",
				"role":       "admin",
				"created_at": f.principal.Account.CreatedAt.UTC().Format(time.RFC3339Nano),
			},
		},
		{
			name: "create invite", method: "POST", path: "/v1/invites", bearer: true,
			body:       map[string]any{"email": "bo@example.com", "role": "member"},
			wantStatus: 201, wantBody: map[string]any{
				"id":         "invite-bo",
				"code":       f.invite.Code,
				"email":      "bo@example.com",
				"role":       "member",
				"expires_at": f.invite.ExpiresAt.UTC().Format(time.RFC3339Nano),
				"created_by": "account-ada",
			},
			wantCall: createInviteCall{by: f.principal, req: port.InviteRequest{Email: "bo@example.com", Role: port.RoleMember}},
		},
		{
			name: "accept invite", method: "POST", path: "/v1/invites/accept",
			body:       map[string]any{"code": "invite-code", "email": "bo@example.com", "name": "Bo", "password": password},
			wantStatus: 201, wantBody: sessionJSON(f.session),
			wantCall: port.InviteAcceptance{Code: "invite-code", Email: "bo@example.com", Name: "Bo", Password: password},
		},
		{
			name: "usage", method: "GET", path: "/v1/usage", bearer: true,
			wantStatus: 200, wantBody: map[string]any{
				"from": "2026-12-01T00:00:00Z", "to": "2027-01-01T00:00:00Z",
				"tokens": map[string]any{"input": float64(120450), "cached_input": float64(110000), "output": float64(8120)},
				"budget": float64(5000000), "reached": true,
			},
			wantCall: usageCall{p: f.principal},
		},
		{
			name: "server, without a session", method: "GET", path: "/v1/server",
			wantStatus: 200, wantBody: map[string]any{"setup_claimed": true},
			wantCall: setupClaimedCall{},
		},
		{
			name: "server status", method: "GET", path: "/v1/server/status", bearer: true,
			wantStatus: 200, wantBody: map[string]any{"voice": "available", "realtime": "unavailable", "disk": "nearly_full", "push": "unavailable", "email": "unavailable"},
			wantCall: serverStatusCall{p: f.principal},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fake := *f
			fake.calls = nil

			var body string
			if tc.body != nil {
				body = jsonObject(t, tc.body)
			}

			r := newRequest(t, tc.method, tc.path, body)
			if tc.bearer {
				r.Header.Set("Authorization", "Bearer "+f.accessToken)
			}

			rec, got := serve(t, newHandler(t, &fake), r)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.wantStatus, rec.Body)
			}

			if !reflect.DeepEqual(got, tc.wantBody) {
				t.Errorf("body = %v, want %v", got, tc.wantBody)
			}

			if cc := rec.Header().Get("Cache-Control"); tc.wantBody != nil && cc != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store: a cached answer would keep its tokens", cc)
			}

			var wantCalls []any
			if tc.wantCall != nil {
				wantCalls = []any{tc.wantCall}
			}

			if !reflect.DeepEqual(fake.calls, wantCalls) {
				t.Errorf("app calls = %+v, want %+v", fake.calls, wantCalls)
			}
		})
	}
}

func TestNew_errorContract(t *testing.T) {
	t.Parallel()

	const wrapping = "account row 42 in table accounts"

	cases := []struct {
		err         error
		wantStatus  int
		wantCode    string
		wantMessage string
		wantField   string
	}{
		{port.ErrNotFound, 404, "not_found", "not found", ""},
		{port.ErrConflict, 409, "conflict", "conflicts with existing data", ""},
		{port.ErrUnauthenticated, 401, "unauthenticated", "not authenticated", ""},
		{port.ErrForbidden, 403, "forbidden", "not allowed", ""},
		{&port.InvalidError{Field: "email", Reason: "must be a bare address"}, 400, "invalid", "email: must be a bare address", "email"},
		{port.ErrSetupClaimed, 409, "setup_claimed", "this instance is already set up", ""},
		{port.ErrExpired, 410, "expired", "expired", ""},
		{port.ErrRateLimited, 429, "rate_limited", "too many requests", ""},
		{port.ErrUnavailable, 503, "unavailable", "temporarily unavailable", ""},
		{errors.New("disk full"), 500, "internal", "internal error", ""},
	}

	for _, tc := range cases {
		t.Run(tc.wantCode, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			f.err = fmt.Errorf("%s: %w", wrapping, tc.err)

			body := jsonObject(t, map[string]any{"email": "ada@example.com", "password": "secret"})
			rec, got := serve(t, newHandler(t, f), newRequest(t, "POST", "/v1/sessions", body))

			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}

			want := map[string]any{"code": tc.wantCode, "message": tc.wantMessage, "request_id": rec.Header().Get("X-Request-Id")}
			if tc.wantField != "" {
				want["field"] = tc.wantField
			}

			if !reflect.DeepEqual(got, want) {
				t.Errorf("body = %v, want %v", got, want)
			}

			if strings.Contains(rec.Body.String(), wrapping) {
				t.Errorf("body %s leaks the text wrapped around the port error", rec.Body)
			}

			wantChallenge := ""
			if tc.wantStatus == 401 {
				wantChallenge = "Bearer"
			}

			if got := rec.Header().Get("WWW-Authenticate"); got != wantChallenge {
				t.Errorf("WWW-Authenticate = %q, want %q", got, wantChallenge)
			}
		})
	}
}

func TestNew_readinessFailure(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	f.err = fmt.Errorf("ping storage: %w", port.ErrUnavailable)

	rec, got := serve(t, newHandler(t, f), newRequest(t, "GET", "/readyz", ""))
	if rec.Code != 503 || got["code"] != "unavailable" {
		t.Errorf("GET /readyz = %d %v, want 503 with code unavailable", rec.Code, got)
	}
}

func TestNew_unknownRoutesAndMethods(t *testing.T) {
	t.Parallel()

	cases := []struct {
		method, path string
		wantStatus   int
		wantCode     string
		wantAllow    string
	}{
		{"GET", "/v1/nowhere", 404, "not_found", ""},
		{"POST", "/v1/nowhere", 404, "not_found", ""},
		{"POST", "/nowhere", 400, "invalid", "GET, HEAD"},
		{"GET", "/v1/me/", 404, "not_found", ""},
		{"PUT", "/v1/me", 400, "invalid", "GET"},
		{"GET", "/v1/sessions", 400, "invalid", "POST"},
		{"POST", "/healthz", 400, "invalid", "GET"},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			r := newRequest(t, tc.method, tc.path, "")
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newHandler(t, f), r)

			if rec.Code != tc.wantStatus || got["code"] != tc.wantCode {
				t.Errorf("status %d code %v, want %d %s", rec.Code, got["code"], tc.wantStatus, tc.wantCode)
			}

			if tc.wantAllow != "" && got["field"] != "method" {
				t.Errorf("field = %v, want method", got["field"])
			}

			if allow := rec.Header().Get("Allow"); allow != tc.wantAllow {
				t.Errorf("Allow = %q, want %q", allow, tc.wantAllow)
			}

			if got["request_id"] == "" || got["request_id"] != rec.Header().Get("X-Request-Id") {
				t.Errorf("request_id = %v, want the X-Request-Id header", got["request_id"])
			}
		})
	}
}

// TestNew_siteTakesWhatTheAPILeaves checks that the routes and the /v1/
// tree keep priority, and that every other GET or HEAD reaches the site.
func TestNew_siteTakesWhatTheAPILeaves(t *testing.T) {
	t.Parallel()

	cases := []struct {
		method, path string
		wantBody     string
	}{
		{"GET", "/", "site /"},
		{"GET", "/bots/42", "site /bots/42"},
		{"GET", "/main.dart.js", "site /main.dart.js"},
		{"HEAD", "/", "site /"},
		{"GET", "/healthz", `{"status":"ok"}`},
		{"GET", "/v1/version", `{"server":"` + testVersion + `","api":1}`},
		{"GET", "/v1/", `"code":"not_found"`},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			newHandler(t, newFakeApp()).ServeHTTP(rec, newRequest(t, tc.method, tc.path, ""))

			if body := rec.Body.String(); !strings.Contains(body, tc.wantBody) {
				t.Errorf("%s %s = %d %q, want a body holding %q", tc.method, tc.path, rec.Code, body, tc.wantBody)
			}
		})
	}
}

func TestNew_apiVersionHeader(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		path       string
		values     []string
		wantStatus int
	}{
		{"absent means version 1", "/v1/version", nil, 200},
		{"version 1", "/v1/version", []string{"1"}, 200},
		{"newer client", "/v1/version", []string{"2"}, 400},
		{"older client", "/v1/version", []string{"0"}, 400},
		{"not a number", "/v1/version", []string{"one"}, 400},
		{"repeated", "/v1/version", []string{"1", "1"}, 400},
		{"older client on a removed route", "/v1/retired", []string{"0"}, 400},
		{"probes are not versioned", "/healthz", []string{"2"}, 200},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRequest(t, "GET", tc.path, "")
			for _, v := range tc.values {
				r.Header.Add("Dalbang-Api", v)
			}

			rec, got := serve(t, newHandler(t, newFakeApp()), r)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.wantStatus, rec.Body)
			}

			if tc.wantStatus == 400 && (got["code"] != "invalid" || got["field"] != "api") {
				t.Errorf("body = %v, want code invalid with field api", got)
			}
		})
	}
}

func TestNew_bearerAuthentication(t *testing.T) {
	t.Parallel()

	f := newFakeApp()

	cases := []struct {
		name          string
		authorization []string
		authErr       error
		wantStatus    int
		wantCode      string
	}{
		{"no header", nil, nil, 401, "unauthenticated"},
		{"basic scheme", []string{"Basic " + f.accessToken}, nil, 401, "unauthenticated"},
		{"no token", []string{"Bearer "}, nil, 401, "unauthenticated"},
		{"bare token", []string{f.accessToken}, nil, 401, "unauthenticated"},
		{"unknown token", []string{"Bearer " + rand.Text()}, nil, 401, "unauthenticated"},
		{"two headers", []string{"Bearer " + f.accessToken, "Bearer " + f.accessToken}, nil, 401, "unauthenticated"},
		{"expired token", []string{"Bearer " + f.accessToken}, port.ErrExpired, 410, "expired"},
		{"valid token", []string{"Bearer " + f.accessToken}, nil, 200, ""},
		{"scheme in lower case", []string{"bearer " + f.accessToken}, nil, 200, ""},
		{"extra spaces", []string{"Bearer   " + f.accessToken}, nil, 200, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fake := *f
			fake.authErr = tc.authErr

			r := newRequest(t, "GET", "/v1/me", "")
			for _, v := range tc.authorization {
				r.Header.Add("Authorization", v)
			}

			rec, got := serve(t, newHandler(t, &fake), r)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.wantStatus, rec.Body)
			}

			if tc.wantCode != "" && got["code"] != tc.wantCode {
				t.Errorf("code = %v, want %s", got["code"], tc.wantCode)
			}

			if tc.wantStatus == 200 && got["id"] != string(f.principal.Account.ID) {
				t.Errorf("GET /v1/me = %v, want the account of the token", got)
			}

			if tc.wantStatus == 401 && rec.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Errorf("WWW-Authenticate = %q, want Bearer", rec.Header().Get("WWW-Authenticate"))
			}
		})
	}
}

func TestNew_requestBody(t *testing.T) {
	t.Parallel()

	const limit = 1 << 20

	signIn := `{"email":"ada@example.com","password":"secret"}`
	// padded is a sign-in body of exactly n bytes, its bulk inside a value
	// or after the object.
	padded := func(n int, inside bool) string {
		if inside {
			head := `{"email":"ada@example.com","password":"`
			return head + strings.Repeat("p", n-len(head)-len(`"}`)) + `"}`
		}

		return signIn + strings.Repeat(" ", n-len(signIn))
	}

	cases := []struct {
		name        string
		contentType string
		body        string
		wantField   string
	}{
		{"sign in", "application/json", signIn, ""},
		{"charset parameter", "application/json; charset=utf-8", signIn, ""},
		{"exactly 1 MiB in a value", "application/json", padded(limit, true), ""},
		{"exactly 1 MiB with trailing space", "application/json", padded(limit, false), ""},
		{"1 MiB and a byte in a value", "application/json", padded(limit+1, true), "body"},
		{"1 MiB and a byte with trailing space", "application/json", padded(limit+1, false), "body"},
		{"no content type", "", signIn, "content_type"},
		{"text", "text/plain", signIn, "content_type"},
		{"form", "application/x-www-form-urlencoded", "email=ada%40example.com&password=secret", "content_type"},
		{"unknown field", "application/json", `{"email":"ada@example.com","password":"secret","role":"admin"}`, "body"},
		{"two objects", "application/json", signIn + signIn, "body"},
		{"trailing garbage", "application/json", signIn + "x", "body"},
		{"empty", "application/json", "", "body"},
		{"array", "application/json", "[]", "body"},
		{"truncated", "application/json", signIn[:20], "body"},
		{"wrong type", "application/json", `{"email":5,"password":"secret"}`, "email"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			r := httptest.NewRequestWithContext(t.Context(), "POST", "/v1/sessions", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.contentType)

			rec, got := serve(t, newHandler(t, f), r)

			if tc.wantField == "" {
				if rec.Code != 201 || len(f.calls) != 1 {
					t.Errorf("status = %d with %d app calls, want 201 with 1; body %s", rec.Code, len(f.calls), rec.Body)
				}

				return
			}

			if rec.Code != 400 || got["code"] != "invalid" || got["field"] != tc.wantField {
				t.Errorf("answer = %d %v, want 400 invalid with field %s", rec.Code, got, tc.wantField)
			}

			if len(f.calls) != 0 {
				t.Errorf("the app was called with %+v, want no call", f.calls)
			}
		})
	}
}

func TestNew_requestID(t *testing.T) {
	t.Parallel()

	h := newHandler(t, newFakeApp())
	seen := map[string]bool{}

	for range 3 {
		r := newRequest(t, "GET", "/v1/me", "")
		r.Header.Set("X-Request-Id", "chosen-by-client")

		rec, got := serve(t, h, r)
		id := rec.Header().Get("X-Request-Id")

		switch {
		case len(id) < 20:
			t.Errorf("X-Request-Id = %q, want a random ID", id)
		case id == "chosen-by-client":
			t.Error("the server took the request ID the client sent")
		case seen[id]:
			t.Errorf("request ID %q was given twice", id)
		case got["request_id"] != id:
			t.Errorf("body request_id = %v, want the header %q", got["request_id"], id)
		}

		seen[id] = true
	}
}

// secretRequest is a request that carries secrets, answered by an app that
// fails with failWith.
type secretRequest struct {
	method, path string
	body         map[string]any
	failWith     error
}

// TestNew_logsNoSecrets drives every route that carries a secret, through
// success and failure, and scans the log for each secret.
func TestNew_logsNoSecrets(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	f := newFakeApp()
	h, err := http.New(f, http.Config{}, testBuild, slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}

	password, setupToken, refreshToken, inviteCode, query := rand.Text(), rand.Text(), rand.Text(), rand.Text(), rand.Text()
	secrets := map[string]string{
		"password": password, "setup token": setupToken, "refresh token": refreshToken,
		"invite code": inviteCode, "query string": query, "access token": f.accessToken,
		"issued access token": f.session.AccessToken, "issued refresh token": f.session.RefreshToken,
		"issued invite code": f.invite.Code, "Authorization header": "Bearer",
	}

	broken := errors.New("storage broke")
	signIn := map[string]any{"email": "ada@example.com", "password": password}
	accept := map[string]any{"code": inviteCode, "email": "bo@example.com", "name": "Bo", "password": password}
	refresh := map[string]any{"refresh_token": refreshToken}

	ids := sendAll(t, h, f, []secretRequest{
		{"POST", "/v1/setup", map[string]any{"token": setupToken, "email": "ada@example.com", "name": "Ada", "password": password}, nil},
		{"POST", "/v1/sessions", signIn, nil},
		{"POST", "/v1/sessions", signIn, port.ErrUnauthenticated},
		{"POST", "/v1/sessions", signIn, broken},
		{"POST", "/v1/sessions", map[string]any{"email": "ada@example.com", "password": password, "otp": password}, nil},
		{"POST", "/v1/sessions/refresh", refresh, nil},
		{"POST", "/v1/sessions/refresh", refresh, broken},
		{"GET", "/v1/me", nil, nil},
		{"GET", "/v1/me?token=" + query, nil, nil},
		{"POST", "/v1/invites", map[string]any{"email": "bo@example.com", "role": "member"}, nil},
		{"POST", "/v1/invites/accept", accept, nil},
		{"POST", "/v1/invites/accept", accept, broken},
		{"DELETE", "/v1/sessions/current", nil, nil},
	})

	for name, secret := range secrets {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log holds the %s", name)
		}
	}

	checkFailureLogs(t, logs.String(), []string{ids[3], ids[6], ids[11]}, broken)

	access := logRecords(t, logs.String(), "request")
	if len(access) != len(ids) {
		t.Fatalf("%d access log lines, want one per request (%d)", len(access), len(ids))
	}

	want := map[string]any{"method": "POST", "route": "POST /v1/setup", "status": float64(201), "request_id": ids[0]}
	for key, value := range want {
		if access[0][key] != value {
			t.Errorf("access log %s = %v, want %v", key, access[0][key], value)
		}
	}

	if _, ok := access[0]["duration"].(float64); !ok {
		t.Errorf("access log duration = %v, want a number", access[0]["duration"])
	}
}

// checkFailureLogs requires a "request failed" record that carries cause for
// each request ID in ids.
func checkFailureLogs(t *testing.T, log string, ids []string, cause error) {
	t.Helper()

	failures := map[any]any{}
	for _, record := range logRecords(t, log, "request failed") {
		failures[record["request_id"]] = record["error"]
	}

	for _, id := range ids {
		if got, _ := failures[id].(string); !strings.Contains(got, cause.Error()) {
			t.Errorf("failure log of request %s = %v, want its cause %q", id, failures[id], cause)
		}
	}
}

// sendAll sends each request with the access token of f, both as the bearer
// token and in a cookie, and returns the request IDs of the answers.
func sendAll(t *testing.T, h nethttp.Handler, f *fakeApp, requests []secretRequest) []string {
	t.Helper()

	ids := make([]string, 0, len(requests))

	for _, req := range requests {
		f.err = req.failWith

		var body string
		if req.body != nil {
			body = jsonObject(t, req.body)
		}

		r := newRequest(t, req.method, req.path, body)
		r.Header.Set("Authorization", "Bearer "+f.accessToken)
		r.Header.Set("Cookie", "session="+f.accessToken)

		rec, _ := serve(t, h, r)
		ids = append(ids, rec.Header().Get("X-Request-Id"))
	}

	return ids
}

// logRecords returns the records of a JSON log whose message is msg.
func logRecords(t *testing.T, log, msg string) []map[string]any {
	t.Helper()

	var records []map[string]any

	for line := range strings.Lines(log) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}

		if record["msg"] == msg {
			records = append(records, record)
		}
	}

	return records
}
