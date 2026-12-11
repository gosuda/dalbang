package http_test

import (
	"reflect"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestNew_noticeRoutes: the acknowledge and push subscription routes hand
// their use case the ID of their path and what their body says, and answer
// as docs/api.md writes it.
func TestNew_noticeRoutes(t *testing.T) {
	t.Parallel()

	ada := newFakeApp().principal
	subscription := `{"endpoint":"https://push.example.net/s/1","keys":{"p256dh":"BAA","auth":"AAA"}}`

	cases := []struct {
		name, method, path, body string
		wantStatus               int
		wantBody                 map[string]any
		wantCall                 any
	}{
		{"acknowledge", "POST", "/v1/attentions/att-1/acknowledge", "", 204, nil, acknowledgeCall{ada, "att-1"}},
		{
			"subscribe", "POST", "/v1/push-subscriptions", subscription, 201,
			map[string]any{"id": "sub-1", "created_at": time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)},
			subscribePushCall{ada, port.PushSubscriptionInput{Endpoint: "https://push.example.net/s/1", P256DH: "BAA", Auth: "AAA"}},
		},
		{"unsubscribe", "DELETE", "/v1/push-subscriptions/sub-1", "", 204, nil, unsubscribePushCall{ada, "sub-1"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			r := newRequest(t, tc.method, tc.path, tc.body)
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
			if rec.Code != tc.wantStatus || !reflect.DeepEqual(got, tc.wantBody) {
				t.Errorf("answer %d %v, want %d %v", rec.Code, got, tc.wantStatus, tc.wantBody)
			}

			if calls := f.fakeNotices.recorded(); len(calls) != 1 || calls[0] != tc.wantCall {
				t.Errorf("the use cases got %+v, want %+v", calls, tc.wantCall)
			}

			anonymous := newRequest(t, tc.method, tc.path, tc.body)
			if rec, _ := serve(t, newAgentHandler(t, f, discardLogs()), anonymous); rec.Code != 401 {
				t.Errorf("without a session: %d, want 401", rec.Code)
			}
		})
	}
}

func TestNew_noticeRefusals(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, method, path, body string
		err                      error
		status                   int
		code                     string
	}{
		{"acknowledge another's", "POST", "/v1/attentions/att-1/acknowledge", "", port.ErrNotFound, 404, "not_found"},
		{"subscribe at the cap", "POST", "/v1/push-subscriptions", `{"endpoint":"https://a.example/1","keys":{"p256dh":"x","auth":"y"}}`, port.ErrConflict, 409, "conflict"},
		{"subscribe without https", "POST", "/v1/push-subscriptions", `{"endpoint":"https://a.example/1","keys":{"p256dh":"x","auth":"y"}}`, port.ErrUnavailable, 503, "unavailable"},
		{"subscribe with expirationTime", "POST", "/v1/push-subscriptions", `{"endpoint":"https://a.example/1","expirationTime":null,"keys":{"p256dh":"x","auth":"y"}}`, nil, 400, "invalid"},
		{"unsubscribe another's", "DELETE", "/v1/push-subscriptions/sub-9", "", port.ErrNotFound, 404, "not_found"},
	} {
		f := newFakeApp()
		f.fakeNotices.err = tc.err
		r := newRequest(t, tc.method, tc.path, tc.body)
		r.Header.Set("Authorization", "Bearer "+f.accessToken)

		rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
		if rec.Code != tc.status || got["code"] != tc.code {
			t.Errorf("%s: %d %v, want %d %s", tc.name, rec.Code, got, tc.status, tc.code)
		}
	}
}

func TestNew_serverStatusNamesThePushKey(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	f.status = port.ServerStatus{Voice: port.Unavailable, Realtime: port.Unavailable, Disk: port.DiskOK, Push: port.Available, PushKey: "BPushKey", Email: port.EmailAvailable}
	r := newRequest(t, "GET", "/v1/server/status", "")
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
	want := map[string]any{"voice": "unavailable", "realtime": "unavailable", "disk": "ok", "push": "available", "push_key": "BPushKey", "email": "available"}

	if rec.Code != 200 || !reflect.DeepEqual(got, want) {
		t.Errorf("answer %d %v, want 200 %v", rec.Code, got, want)
	}
}
