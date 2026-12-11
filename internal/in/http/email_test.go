package http_test

import (
	"reflect"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestNew_emailRoutes: the routes that confirm an address hand their use
// case what their body says, and answer as docs/api.md writes it. Only the
// link's own route needs no session.
func TestNew_emailRoutes(t *testing.T) {
	t.Parallel()

	ada := newFakeApp().principal

	cases := []struct {
		name, method, path, body string
		session                  bool
		wantStatus               int
		wantBody                 map[string]any
		wantCall                 any
	}{
		{
			"change", "PUT", "/v1/me/email", `{"email":"ada@lovelace.example","password":"correct horse"}`, true, 200,
			map[string]any{
				"id": "account-ada", "email": "ada@lovelace.example", "name": "Ada", "role": "admin",
				"created_at": "2026-12-01T09:30:00Z",
			},
			changeEmailCall{ada, port.EmailChange{Email: "ada@lovelace.example", Password: "correct horse"}},
		},
		{"send", "POST", "/v1/email-confirmations", "", true, 204, nil, sendEmailConfirmationCall{ada}},
		{
			"confirm", "POST", "/v1/email-confirmations/confirm", `{"token":"a-token"}`, false, 200,
			map[string]any{"email": "ada@lovelace.example"},
			confirmEmailCall{"a-token"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			r := newRequest(t, tc.method, tc.path, tc.body)

			if tc.session {
				r.Header.Set("Authorization", "Bearer "+f.accessToken)
			}

			rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
			if rec.Code != tc.wantStatus || !reflect.DeepEqual(got, tc.wantBody) {
				t.Errorf("answer %d %v, want %d %v", rec.Code, got, tc.wantStatus, tc.wantBody)
			}

			if calls := f.fakeEmail.recorded(); len(calls) != 1 || calls[0] != tc.wantCall {
				t.Errorf("the use cases got %+v, want %+v", calls, tc.wantCall)
			}

			if !tc.session {
				return
			}

			anonymous := newRequest(t, tc.method, tc.path, tc.body)
			if rec, _ := serve(t, newAgentHandler(t, f, discardLogs()), anonymous); rec.Code != 401 {
				t.Errorf("without a session: %d, want 401", rec.Code)
			}
		})
	}
}

// TestNew_emailRefusals: each refusal of the use cases has its own code, and
// a body with a field the route does not know is refused before any use case.
func TestNew_emailRefusals(t *testing.T) {
	t.Parallel()

	const change = `{"email":"ada@lovelace.example","password":"correct horse"}`

	for _, tc := range []struct {
		name, method, path, body string
		session                  bool
		err                      error
		status                   int
		code                     string
	}{
		{"change with a wrong password", "PUT", "/v1/me/email", change, true, &port.InvalidError{Field: "password", Reason: "is not this account's password"}, 400, "invalid"},
		{"change to a taken address", "PUT", "/v1/me/email", change, true, port.ErrConflict, 409, "conflict"},
		{"change too often", "PUT", "/v1/me/email", change, true, port.ErrRateLimited, 429, "rate_limited"},
		{"change to an address a single sign-on owns", "PUT", "/v1/me/email", change, true, &port.SSODomainError{Issuer: "https://idp.example"}, 409, "sso_domain"},
		{"change with a field of its own", "PUT", "/v1/me/email", `{"email":"a@b.example","password":"x","confirmed":true}`, true, nil, 400, "invalid"},
		{"send for a confirmed address", "POST", "/v1/email-confirmations", "", true, port.ErrConflict, 409, "conflict"},
		{"send too often", "POST", "/v1/email-confirmations", "", true, port.ErrRateLimited, 429, "rate_limited"},
		{"send without a relay", "POST", "/v1/email-confirmations", "", true, port.ErrNoConfirmationMail, 503, "unavailable"},
		{"confirm an unknown link", "POST", "/v1/email-confirmations/confirm", `{"token":"a-token"}`, false, port.ErrNotFound, 404, "not_found"},
		{"confirm a lapsed link", "POST", "/v1/email-confirmations/confirm", `{"token":"a-token"}`, false, port.ErrExpired, 410, "expired"},
		{"confirm a link of another address", "POST", "/v1/email-confirmations/confirm", `{"token":"a-token"}`, false, port.ErrConflict, 409, "conflict"},
		{"confirm with a field of its own", "POST", "/v1/email-confirmations/confirm", `{"token":"a-token","email":"x@y.example"}`, false, nil, 400, "invalid"},
	} {
		f := newFakeApp()
		f.fakeEmail.err = tc.err
		r := newRequest(t, tc.method, tc.path, tc.body)

		if tc.session {
			r.Header.Set("Authorization", "Bearer "+f.accessToken)
		}

		rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
		if rec.Code != tc.status || got["code"] != tc.code {
			t.Errorf("%s: %d %v, want %d %s", tc.name, rec.Code, got, tc.status, tc.code)
		}

		if tc.err == nil && len(f.fakeEmail.recorded()) != 0 {
			t.Errorf("%s: a use case ran for a body the route refuses", tc.name)
		}
	}
}
