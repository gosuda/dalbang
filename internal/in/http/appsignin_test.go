package http_test

import (
	"crypto/rand"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const loopbackRedirect = "http://127.0.0.1:51234/oauth/callback"

func TestNew_appSignInCodes(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	challenge := port.CodeVerifier(rand.Text() + rand.Text()).Challenge()
	r := newRequest(t, "POST", "/v1/app-sign-in/codes", jsonObject(t, map[string]any{"redirect_uri": loopbackRedirect, "code_challenge": challenge}))
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
	if rec.Code != 201 || !reflect.DeepEqual(got, map[string]any{"code": f.code}) {
		t.Errorf("answer %d %v, want 201 with the code", rec.Code, got)
	}

	want := authorizeAppCall{f.principal, port.AppAuthorization{Redirect: loopbackRedirect, Challenge: challenge}}
	if calls := f.fakeNotices.recorded(); len(calls) != 1 || calls[0] != want {
		t.Errorf("the use cases got %+v, want %+v", calls, want)
	}

	anonymous := newRequest(t, "POST", "/v1/app-sign-in/codes", jsonObject(t, map[string]any{"redirect_uri": loopbackRedirect, "code_challenge": challenge}))
	if rec, _ := serve(t, newAgentHandler(t, f, discardLogs()), anonymous); rec.Code != 401 {
		t.Errorf("codes without a session answered %d, want 401", rec.Code)
	}
}

func tokenRequest(t *testing.T, form string) (int, map[string]any, *fakeApp) {
	t.Helper()

	return tokenRequestAs(t, form, "application/x-www-form-urlencoded")
}

// tokenRequestAs posts body to the token endpoint as contentType.
func tokenRequestAs(t *testing.T, body, contentType string) (int, map[string]any, *fakeApp) {
	t.Helper()

	f := newFakeApp()
	r := newRequest(t, "POST", "/v1/app-sign-in/token", body)
	r.Header.Set("Content-Type", contentType)

	rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)

	if cc, pragma := rec.Header().Get("Cache-Control"), rec.Header().Get("Pragma"); cc != "no-store" || pragma != "no-cache" {
		t.Errorf("Cache-Control %q and Pragma %q, want no-store and no-cache (RFC 6749 section 5.1)", cc, pragma)
	}

	return rec.Code, got, f
}

func goodForm(verifier string) url.Values {
	return url.Values{
		"grant_type": {"authorization_code"}, "client_id": {"dalbang"}, "code": {"the-code"},
		"redirect_uri": {loopbackRedirect}, "code_verifier": {verifier},
	}
}

func TestNew_appSignInTokenSpeaksOAuth(t *testing.T) {
	t.Parallel()

	verifier := rand.Text() + rand.Text()
	form := goodForm(verifier)
	form.Set("nonce", "ignored")
	form.Set("scope", "openid")

	status, got, f := tokenRequest(t, form.Encode())
	if status != 200 {
		t.Fatalf("status %d, body %v, want 200", status, got)
	}

	wantTokenResponse(t, got, f.fakeNotices.session)

	want := exchangeAppCodeCall{port.AppCodeExchange{Code: "the-code", Verifier: port.CodeVerifier(verifier), Redirect: loopbackRedirect}}
	if calls := f.fakeNotices.recorded(); len(calls) != 1 || calls[0] != want {
		t.Errorf("the use cases got %+v, want %+v", calls, want)
	}
}

// wantTokenResponse checks that got is s as an access token response.
func wantTokenResponse(t *testing.T, got map[string]any, s port.Session) {
	t.Helper()

	if got["access_token"] != s.AccessToken || got["refresh_token"] != s.RefreshToken || got["token_type"] != "Bearer" ||
		got["access_expires_at"] != s.AccessExpiresAt.UTC().Format(time.RFC3339Nano) {
		t.Errorf("body %v, want the session as an access token response", got)
	}

	if in, ok := got["expires_in"].(float64); !ok || in < 3590 || in > 3600 {
		t.Errorf("expires_in %v, want the hour the access token lives", got["expires_in"])
	}
}

func TestNew_appSignInTokenErrors(t *testing.T) {
	t.Parallel()

	verifier := rand.Text() + rand.Text()
	with := func(change func(url.Values)) string {
		form := goodForm(verifier)
		change(form)

		return form.Encode()
	}

	form := "application/x-www-form-urlencoded"
	cases := []struct {
		name, body, contentType string
		status                  int
		code                    string
	}{
		{"no grant_type", with(func(v url.Values) { v.Del("grant_type") }), form, 400, "invalid_request"},
		{"refresh grant", with(func(v url.Values) { v.Set("grant_type", "refresh_token") }), form, 400, "unsupported_grant_type"},
		{"other client", with(func(v url.Values) { v.Set("client_id", "eve") }), form, 401, "invalid_client"},
		{"no client", with(func(v url.Values) { v.Del("client_id") }), form, 400, "invalid_request"},
		{"code twice", with(func(v url.Values) { v.Add("code", "other") }), form, 400, "invalid_request"},
		{"not a form", "{}", "application/json", 400, "invalid_request"},
	}

	for _, tc := range cases {
		status, got, f := tokenRequestAs(t, tc.body, tc.contentType)
		if status != tc.status || !reflect.DeepEqual(got, map[string]any{"error": tc.code}) {
			t.Errorf("%s: %d %v, want %d {error: %s}", tc.name, status, got, tc.status, tc.code)
		}

		if n := len(f.fakeNotices.recorded()); n != 0 {
			t.Errorf("%s: the exchange ran %d times", tc.name, n)
		}
	}
}

func TestNew_appSignInTokenReadsTheUseCase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{port.ErrUnauthenticated, 400, "invalid_grant"},
		{port.ErrExpired, 400, "invalid_grant"},
		{&port.InvalidError{Field: "code_verifier", Reason: "short"}, 400, "invalid_request"},
	} {
		f := newFakeApp()
		f.fakeNotices.err = tc.err
		r := newRequest(t, "POST", "/v1/app-sign-in/token", goodForm(rand.Text()+rand.Text()).Encode())
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
		if rec.Code != tc.status || !reflect.DeepEqual(got, map[string]any{"error": tc.code}) {
			t.Errorf("%v: %d %v, want %d {error: %s}", tc.err, rec.Code, got, tc.status, tc.code)
		}

		if strings.Contains(rec.Body.String(), "short") {
			t.Errorf("%v: the body %s carries the use case's words", tc.err, rec.Body)
		}
	}
}

// TestNew_appSignInPageIsTheWebApp: the system browser's sign-in page is the
// web client, whatever its query, with or without a session: the web
// client's router shows the approval of row 29.
func TestNew_appSignInPageIsTheWebApp(t *testing.T) {
	t.Parallel()

	query := url.Values{
		"response_type": {"code"}, "client_id": {"dalbang"}, "redirect_uri": {"org.gosuda.dalbang:/oauth/callback"},
		"code_challenge": {"x"}, "code_challenge_method": {"S256"}, "state": {"s"}, "nonce": {"n"},
	}
	r := newRequest(t, "GET", "/app-sign-in?"+query.Encode(), "")

	rec := httptest.NewRecorder()
	newHandler(t, newFakeApp()).ServeHTTP(rec, r)

	if rec.Code != 200 || rec.Body.String() != "site /app-sign-in" {
		t.Errorf("GET /app-sign-in answered %d %q, want the web client", rec.Code, rec.Body)
	}
}
