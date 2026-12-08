package http_test

import (
	"errors"
	"fmt"
	"log/slog"
	nethttp "net/http"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/port"
)

// publicOrigin is where browsers reach the server under test.
const publicOrigin = "https://dalbang.example"

// newComputerHandler serves f, with c answering its computer use cases, at
// publicOrigin.
func newComputerHandler(t *testing.T, f *fakeApp, c *fakeComputer, logger *slog.Logger) nethttp.Handler {
	t.Helper()

	f.fakeComputer = c

	h, err := http.New(f, http.Config{PublicOrigin: publicOrigin}, testVersion, logger)
	if err != nil {
		t.Fatal(err)
	}

	return h
}

func discardLogs() *slog.Logger { return slog.New(slog.DiscardHandler) }

// computerRoutes are the lifecycle routes and the use case each one calls.
var computerRoutes = []struct {
	method, path, useCase string
}{
	{"GET", "/v1/computer", "status"},
	{"POST", "/v1/computer/wake", "wake"},
	{"POST", "/v1/computer/hibernate", "hibernate"},
	{"POST", "/v1/computer/reset", "reset"},
	{"POST", "/v1/computer/recover", "recover"},
}

func TestNew_computerRoutes(t *testing.T) {
	t.Parallel()

	failed := port.ComputerStatus{
		State:   port.StateFailed,
		Since:   time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC),
		Failure: &port.ComputerFailure{Cause: port.FailedBooting, Fix: "free memory on the host"},
	}

	cases := []struct {
		name     string
		status   port.ComputerStatus
		wantBody map[string]any
	}{
		{
			name:   "ready after a cold boot",
			status: newFakeComputer().status,
			wantBody: map[string]any{
				"state": "ready", "since": "2026-12-01T10:00:00Z", "detail": "cold_boot_fallback",
			},
		},
		{
			name:   "failed",
			status: failed,
			wantBody: map[string]any{
				"state": "failed", "since": "2026-12-01T11:00:00Z",
				"failure": map[string]any{"cause": "booting", "fix": "free memory on the host"},
			},
		},
		{
			name:     "absent",
			status:   port.ComputerStatus{State: port.StateAbsent},
			wantBody: map[string]any{"state": "absent"},
		},
	}

	for _, route := range computerRoutes {
		for _, tc := range cases {
			t.Run(route.useCase+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				f := newFakeApp()
				c := newFakeComputer()
				c.status = tc.status

				r := newRequest(t, route.method, route.path, "")
				r.Header.Set("Authorization", "Bearer "+f.accessToken)

				rec, got := serve(t, newComputerHandler(t, f, c, discardLogs()), r)

				if rec.Code != 200 {
					t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body)
				}

				if !reflect.DeepEqual(got, tc.wantBody) {
					t.Errorf("body = %v, want %v", got, tc.wantBody)
				}

				want := []any{computerCall{useCase: route.useCase, p: f.principal}}
				if calls := c.recorded(); !reflect.DeepEqual(calls, want) {
					t.Errorf("calls = %+v, want %+v", calls, want)
				}
			})
		}
	}
}

func TestNew_computerRouteErrors(t *testing.T) {
	t.Parallel()

	errs := []struct {
		err        error
		wantStatus int
		wantCode   string
	}{
		{port.ErrNotFound, 404, "not_found"},
		{&port.TransitionError{From: port.StateBooting, To: port.StateResetting}, 409, "conflict"},
		{port.ErrUnauthenticated, 401, "unauthenticated"},
		{port.ErrForbidden, 403, "forbidden"},
		{&port.InvalidError{Field: "state", Reason: "must be ready"}, 400, "invalid"},
		{port.ErrSetupClaimed, 409, "setup_claimed"},
		{port.ErrExpired, 410, "expired"},
		{port.ErrRateLimited, 429, "rate_limited"},
		{port.ErrUnavailable, 503, "unavailable"},
		{errors.New("gvx worker exited"), 500, "internal"},
	}

	for _, route := range computerRoutes {
		for _, tc := range errs {
			t.Run(route.useCase+" "+tc.wantCode, func(t *testing.T) {
				t.Parallel()

				f := newFakeApp()
				c := newFakeComputer()
				c.err = fmt.Errorf("%s computer: %w", route.useCase, tc.err)

				r := newRequest(t, route.method, route.path, "")
				r.Header.Set("Authorization", "Bearer "+f.accessToken)

				rec, got := serve(t, newComputerHandler(t, f, c, discardLogs()), r)

				if rec.Code != tc.wantStatus || got["code"] != tc.wantCode {
					t.Errorf("answer = %d %v, want %d with code %s", rec.Code, got, tc.wantStatus, tc.wantCode)
				}

				if got["request_id"] != rec.Header().Get("X-Request-Id") {
					t.Errorf("request_id = %v, want the X-Request-Id header", got["request_id"])
				}
			})
		}
	}
}

func TestNew_computerRoutesNeedAuthentication(t *testing.T) {
	t.Parallel()

	for _, route := range computerRoutes {
		t.Run(route.useCase, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			c := newFakeComputer()

			r := newRequest(t, route.method, route.path, "")
			r.Header.Set("Authorization", "Bearer "+f.accessToken+"x")

			rec, got := serve(t, newComputerHandler(t, f, c, discardLogs()), r)

			if rec.Code != 401 || got["code"] != "unauthenticated" {
				t.Errorf("answer = %d %v, want 401 unauthenticated", rec.Code, got)
			}

			if calls := c.recorded(); len(calls) != 0 {
				t.Errorf("calls = %+v, want none before authentication", calls)
			}
		})
	}
}

func TestNew_computerWrongMethod(t *testing.T) {
	t.Parallel()

	cases := []struct{ method, path, allow string }{
		{"POST", "/v1/computer", "GET"},
		{"GET", "/v1/computer/wake", "POST"},
		{"GET", "/v1/computer/hibernate", "POST"},
		{"DELETE", "/v1/computer/reset", "POST"},
		{"PUT", "/v1/computer/recover", "POST"},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			r := newRequest(t, tc.method, tc.path, "")
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newComputerHandler(t, f, newFakeComputer(), discardLogs()), r)

			if rec.Code != 400 || got["field"] != "method" || rec.Header().Get("Allow") != tc.allow {
				t.Errorf("answer = %d %v Allow %q, want 400 on field method, Allow %s",
					rec.Code, got, rec.Header().Get("Allow"), tc.allow)
			}
		})
	}
}

// A first wake provisions and boots, which takes longer than the server's
// 30 s write timeout. The answer must still arrive.
func TestNew_computerChangeOutlastsWriteTimeout(t *testing.T) {
	t.Parallel()

	for _, route := range computerRoutes {
		t.Run(route.useCase, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				c := newFakeComputer()
				c.changeTakes = 5 * time.Minute

				client, stop := serveOnPipes(newComputerHandler(t, f, c, discardLogs()))
				defer stop()

				r := newRequest(t, route.method, "http://dalbang.test"+route.path, "")
				r.RequestURI = ""
				r.Header.Set("Authorization", "Bearer "+f.accessToken)

				resp, err := client.Do(r)
				if err != nil {
					t.Fatalf("%s %s after %v: %v", route.method, route.path, c.changeTakes, err)
				}
				defer func() { _ = resp.Body.Close() }()

				if resp.StatusCode != 200 {
					t.Errorf("status = %d after %v, want 200", resp.StatusCode, c.changeTakes)
				}
			})
		})
	}
}
