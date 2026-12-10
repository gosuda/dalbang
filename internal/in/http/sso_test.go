package http_test

import (
	"log/slog"
	nethttp "net/http"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestNew_ssoRoutes: each single sign-on route hands its use case what the
// request named, needs a session exactly where docs/api.md marks it, and
// answers as docs/api.md shows it; the provider never comes back with its
// secret.
func TestNew_ssoRoutes(t *testing.T) {
	t.Parallel()

	challenge := "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	providerIn := map[string]any{"issuer": "https://accounts.example.com", "client_id": "dalbang", "client_secret": "s3cret", "email_domain": "example.com"}

	cases := []struct {
		name, method, path string
		auth               bool
		body               map[string]any
		wantStatus         int
		wantCall           func(p port.Principal) any
		want               func(f *fakeApp) map[string]any
	}{
		{
			"set provider", "PUT", "/v1/teams/team-1/sso", true, providerIn, 200,
			func(p port.Principal) any {
				return setSSOProviderCall{p, "team-1", port.SSOProviderInput{Issuer: "https://accounts.example.com", ClientID: "dalbang", ClientSecret: "s3cret", EmailDomain: "example.com"}}
			},
			func(f *fakeApp) map[string]any {
				return map[string]any{
					"team_id": "team-1", "issuer": f.provider.Issuer, "client_id": f.provider.ClientID, "email_domain": f.provider.EmailDomain,
					"updated_at": f.provider.UpdatedAt.UTC().Format(time.RFC3339Nano),
				}
			},
		},
		{
			"remove provider", "DELETE", "/v1/teams/team-1/sso", true, nil, 204,
			func(p port.Principal) any { return removeSSOProviderCall{p, "team-1"} },
			func(*fakeApp) map[string]any { return nil },
		},
		{
			"start", "POST", "/v1/sso/start", false,
			map[string]any{"email": "bo@example.com", "client_challenge": challenge, "return_to": "app"},
			200,
			// httptest gives every request the peer 192.0.2.1, the client the start counts.
			func(port.Principal) any {
				return startSSOCall{start: port.SSOStart{
					Email: "bo@example.com", ClientChallenge: challenge, ReturnTo: port.SSOReturnApp, Client: netip.MustParseAddr("192.0.2.1"),
				}}
			},
			func(f *fakeApp) map[string]any { return map[string]any{"url": f.url} },
		},
		{
			"link", "POST", "/v1/sso/link", true,
			map[string]any{"client_challenge": challenge, "return_to": "web"},
			200,
			func(p port.Principal) any {
				return startSSOCall{p, port.SSOStart{ClientChallenge: challenge, ReturnTo: port.SSOReturnWeb}}
			},
			func(f *fakeApp) map[string]any { return map[string]any{"url": f.url} },
		},
		{
			"exchange", "POST", "/v1/sso/exchange", false,
			map[string]any{"code": "c0de", "verifier": "v3rifier"},
			201,
			func(port.Principal) any { return exchangeSSOCall{"c0de", "v3rifier"} },
			func(f *fakeApp) map[string]any {
				return map[string]any{
					"access_token": f.fakeSSO.session.AccessToken, "refresh_token": f.fakeSSO.session.RefreshToken,
					"access_expires_at":  f.fakeSSO.session.AccessExpiresAt.UTC().Format(time.RFC3339Nano),
					"refresh_expires_at": f.fakeSSO.session.RefreshExpiresAt.UTC().Format(time.RFC3339Nano),
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			f.fakeSSO.session = f.session

			body := ""
			if tc.body != nil {
				body = jsonObject(t, tc.body)
			}

			handler := newAgentHandler(t, f, slog.New(slog.DiscardHandler))

			if tc.auth {
				rec, _ := serve(t, handler, newRequest(t, tc.method, tc.path, body))
				if rec.Code != nethttp.StatusUnauthorized {
					t.Errorf("without a session: %d, want 401", rec.Code)
				}
			}

			r := newRequest(t, tc.method, tc.path, body)
			if tc.auth {
				r.Header.Set("Authorization", "Bearer "+f.accessToken)
			}

			rec, got := serve(t, handler, r)
			if want := tc.want(f); rec.Code != tc.wantStatus || !reflect.DeepEqual(got, want) {
				t.Errorf("answer %d %v, want %d %v", rec.Code, got, tc.wantStatus, want)
			}

			if calls := f.fakeSSO.recorded(); len(calls) != 1 || !reflect.DeepEqual(calls[0], tc.wantCall(f.principal)) {
				t.Errorf("the use cases got %+v, want %+v", calls, tc.wantCall(f.principal))
			}
		})
	}
}

// TestNew_ssoCallback_withoutSingleSignOn: a use case that returns no
// return answers with the error contract, never a redirect.
func TestNew_ssoCallback_withoutSingleSignOn(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	f.fakeSSO.url, f.fakeSSO.err = "", port.ErrUnavailable

	rec, got := serve(t, newAgentHandler(t, f, slog.New(slog.DiscardHandler)), newRequest(t, "GET", "/v1/sso/callback?state=st&code=c", ""))
	if rec.Code != nethttp.StatusServiceUnavailable || rec.Header().Get("Location") != "" || got["code"] != "unavailable" {
		t.Errorf("answer %d %v to %q, want 503 unavailable and no redirect", rec.Code, got, rec.Header().Get("Location"))
	}
}

// TestNew_ssoCallback: the provider's redirect needs no session, hands the
// use case its state and code, or no code when the provider sent an error,
// and answers 303 to where the use case says, failed or not.
func TestNew_ssoCallback(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, query, wantCode string
		err                   error
	}{
		{"completed", "?state=st&code=c0de", "c0de", nil},
		{"failed", "?state=st&code=c0de", "c0de", port.ErrExpired},
		{"refused by the provider", "?state=st&code=c0de&error=access_denied", "", port.ErrUnauthenticated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			f.fakeSSO.url = "https://dalbang.example/#sso_code=g"
			f.fakeSSO.err = tc.err

			rec, _ := serve(t, newAgentHandler(t, f, slog.New(slog.DiscardHandler)), newRequest(t, "GET", "/v1/sso/callback"+tc.query, ""))
			if rec.Code != nethttp.StatusSeeOther || rec.Header().Get("Location") != f.fakeSSO.url {
				t.Errorf("answer %d to %q, want 303 to %q", rec.Code, rec.Header().Get("Location"), f.fakeSSO.url)
			}

			if rec.Header().Get("Referrer-Policy") != "no-referrer" || rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("headers %v, want no-referrer and no-store", rec.Header())
			}

			if calls := f.fakeSSO.recorded(); len(calls) != 1 || calls[0] != (finishSSOCall{"st", tc.wantCode}) {
				t.Errorf("the use case got %+v, want state st and code %q", calls, tc.wantCode)
			}
		})
	}
}
