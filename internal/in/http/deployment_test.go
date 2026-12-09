package http_test

import (
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// sessionRoutes are the deployment routes that answer only a signed-in
// account, since they tell its usage and the server's state.
var sessionRoutes = []string{"/v1/usage"}

// TestNew_deploymentRoutesNeedASession: without a valid bearer token the
// routes answer 401 and never reach the use case, and a failing use case
// answers with its code, not with a zero body that reads as no usage.
func TestNew_deploymentRoutesNeedASession(t *testing.T) {
	t.Parallel()

	for _, path := range sessionRoutes {
		f := newFakeApp()

		for _, bearer := range []string{"", "Bearer " + f.accessToken + "x"} {
			r := newRequest(t, "GET", path, "")
			if bearer != "" {
				r.Header.Set("Authorization", bearer)
			}

			if rec, got := serve(t, newHandler(t, f), r); rec.Code != 401 || got["code"] != "unauthenticated" {
				t.Errorf("GET %s with %q: %d %v, want 401 unauthenticated", path, bearer, rec.Code, got)
			}
		}

		if len(f.calls) != 0 {
			t.Errorf("GET %s: calls %+v without a session, want none", path, f.calls)
		}

		f.err = port.ErrUnavailable
		r := newRequest(t, "GET", path, "")
		r.Header.Set("Authorization", "Bearer "+f.accessToken)

		if rec, got := serve(t, newHandler(t, f), r); rec.Code != 503 || got["code"] != "unavailable" {
			t.Errorf("GET %s while storage is down: %d %v, want 503 unavailable", path, rec.Code, got)
		}
	}
}
