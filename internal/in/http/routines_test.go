package http_test

import (
	"bytes"
	"crypto/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestNew_createRoutine: a routine input reaches the use case with each
// trigger as its kind's spec, and the answer shows the routine, each
// trigger's own fields, the webhook's endpoint, the page watch's last
// check, and the new keys, with every time in UTC.
func TestNew_createRoutine(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	body := `{"name":"Morning brief","instructions":"Summarize the night.","paused":true,"triggers":[
		{"kind":"schedule","syntax":"cron","rule":"0 9 * * 1-5","time_zone":"Asia/Seoul"},
		{"id":"trigger-2","kind":"webhook"},
		{"kind":"page_watch","url":"https://shop.example.com","every_minutes":30,"change":"appears","text":"sale"},
		{"kind":"email","mailbox_item":"item-1","host":"imap.example.com","port":993,"folder":"INBOX","from":"@corp.example.com","subject_contains":"invoice"}]}`

	r := newRequest(t, "POST", "/v1/bots/bot-1/routines", body)
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
	if rec.Code != 201 {
		t.Fatalf("create answered %d %s", rec.Code, rec.Body)
	}

	want := port.RoutineInput{Name: "Morning brief", Instructions: "Summarize the night.", Paused: true, Triggers: []port.TriggerInput{
		{Spec: port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: "0 9 * * 1-5", TimeZone: "Asia/Seoul"}},
		{ID: "trigger-2", Spec: port.WebhookTrigger{}},
		{Spec: port.PageWatchTrigger{URL: "https://shop.example.com", Every: 30 * time.Minute, Change: port.ChangeAppears, Text: "sale"}},
		{Spec: port.EmailTrigger{Mailbox: "item-1", Host: "imap.example.com", Port: 993, Folder: "INBOX", From: "@corp.example.com", SubjectContains: "invoice"}},
	}}

	if calls := f.fakeRoutines.recorded(); len(calls) != 1 || !reflect.DeepEqual(calls[0], createRoutineCall{"bot-1", want}) {
		t.Errorf("the use case got %+v, want %+v", calls, want)
	}

	created := f.fakeRoutines.routine.CreatedAt.UTC()
	wantBody := map[string]any{
		"routine": map[string]any{
			"id": "routine-1", "bot_id": "bot-1", "name": "Morning brief", "instructions": "Summarize the night.", "paused_by": "budget",
			"created_at": created.Format(time.RFC3339Nano), "updated_at": created.Add(time.Hour).Format(time.RFC3339Nano),
			"triggers": []any{
				map[string]any{"id": "trigger-1", "kind": "schedule", "syntax": "cron", "rule": "0 9 * * 1-5", "time_zone": "Asia/Seoul"},
				map[string]any{"id": "trigger-2", "kind": "webhook", "endpoint": "/v1/hooks/trigger-2"},
				map[string]any{
					"id": "trigger-3", "kind": "page_watch", "url": "https://shop.example.com", "every_minutes": float64(30), "change": "text",
					"checked_at": created.Format(time.RFC3339Nano),
				},
			},
		},
		"webhook_keys": []any{map[string]any{"trigger_id": "trigger-2", "key": "the-key"}},
	}

	if !reflect.DeepEqual(got, wantBody) {
		t.Errorf("create answered %v, want %v", got, wantBody)
	}
}

// TestNew_routineBodyErrors: a trigger with a field of another kind, an
// unknown kind, and a runs limit outside 1 to 100 are refused as invalid
// before any use case runs.
func TestNew_routineBodyErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		method, path, body, field string
	}{
		{"POST", "/v1/bots/bot-1/routines", `{"name":"R","instructions":"I","triggers":[{"kind":"webhook","url":"https://x.example.com"}]}`, "trigger"},
		{"PUT", "/v1/routines/routine-1", `{"name":"R","instructions":"I","triggers":[{"kind":"schedule","rule":"0 9 * * *","host":"x"}]}`, "trigger"},
		{"POST", "/v1/bots/bot-1/routines", `{"name":"R","instructions":"I","triggers":[{"kind":"sms"}]}`, "trigger.kind"},
		{"POST", "/v1/bots/bot-1/routines", `{"name":"R","instructions":"I","triggers":[{"kind":"webhook","endpoint":"/v1/hooks/x"}]}`, "trigger"},
		{"GET", "/v1/routines/routine-1/runs?limit=0", "", "limit"},
		{"GET", "/v1/routines/routine-1/runs?limit=101", "", "limit"},
		{"GET", "/v1/routines/routine-1/runs?limit=ten", "", "limit"},
	}

	for _, tc := range cases {
		f := newFakeApp()
		r := newRequest(t, tc.method, tc.path, tc.body)
		r.Header.Set("Authorization", "Bearer "+f.accessToken)

		rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
		if rec.Code != 400 || got["field"] != tc.field {
			t.Errorf("%s %s %s answered %d %v, want invalid %s", tc.method, tc.path, tc.body, rec.Code, got, tc.field)
		}

		if calls := f.fakeRoutines.recorded(); len(calls) != 0 {
			t.Errorf("a refused request reached the use case: %+v", calls)
		}
	}
}

// TestNew_routineRuns: the runs route passes the limit, 20 when absent, and
// answers each run with its fields, an ended one's end included.
func TestNew_routineRuns(t *testing.T) {
	t.Parallel()

	for path, limit := range map[string]int{"/v1/routines/routine-1/runs": 20, "/v1/routines/routine-1/runs?limit=100": 100} {
		f := newFakeApp()
		r := newRequest(t, "GET", path, "")
		r.Header.Set("Authorization", "Bearer "+f.accessToken)

		rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)

		run := f.fakeRoutines.run
		want := map[string]any{"runs": []any{map[string]any{
			"id": "run-1", "routine_id": "routine-1", "trigger_id": "trigger-2", "outcome": "skipped", "skip": "min_gap",
			"started_at": run.StartedAt.UTC().Format(time.RFC3339Nano), "ended_at": run.EndedAt.UTC().Format(time.RFC3339Nano),
		}}}

		if rec.Code != 200 || !reflect.DeepEqual(got, want) {
			t.Errorf("GET %s answered %d %v, want %v", path, rec.Code, got, want)
		}

		if calls := f.fakeRoutines.recorded(); len(calls) != 1 || calls[0] != (historyCall{"routine-1", limit}) {
			t.Errorf("GET %s called %+v, want limit %d", path, calls, limit)
		}
	}
}

// TestNew_fireWebhook: a webhook needs no session and no API header, takes
// its trigger's key as a Bearer token and any bytes up to 64 KiB, which
// reach the use case unchanged, and answers 202 with the run.
func TestNew_fireWebhook(t *testing.T) {
	t.Parallel()

	key := rand.Text()
	body := append([]byte{0xff, 0x00}, bytes.Repeat([]byte("x"), 64<<10-2)...)

	f := newFakeApp()
	r := newRequest(t, "POST", "/v1/hooks/trigger-2", string(body))
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("Authorization", "Bearer "+key)

	rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)
	if want := map[string]any{"run_id": "run-1", "outcome": "skipped", "skip": "min_gap"}; rec.Code != 202 || !reflect.DeepEqual(got, want) {
		t.Errorf("the webhook answered %d %v, want 202 %v", rec.Code, got, want)
	}

	want := fireWebhookCall{"trigger-2", key, body}
	if calls := f.fakeRoutines.recorded(); len(calls) != 1 || !reflect.DeepEqual(calls[0], want) {
		t.Errorf("the use case got %d calls, want one with the trigger, the key and the body", len(calls))
	}
}

// TestNew_fireWebhookRefusals: a webhook without a key, or with a body over
// 64 KiB, reaches no use case.
func TestNew_fireWebhookRefusals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, auth, body string
		want             int
	}{
		{"no key", "", "{}", 401},
		{"another scheme", "Basic " + rand.Text(), "{}", 401},
		{"a long body", "Bearer " + rand.Text(), strings.Repeat("x", 64<<10+1), 400},
	}

	for _, tc := range cases {
		f := newFakeApp()
		r := newRequest(t, "POST", "/v1/hooks/trigger-2", tc.body)
		r.Header.Set("Authorization", tc.auth)

		if rec, _ := serve(t, newAgentHandler(t, f, discardLogs()), r); rec.Code != tc.want || len(f.fakeRoutines.recorded()) != 0 {
			t.Errorf("%s answered %d and reached the use case %d times, want %d and none", tc.name, rec.Code, len(f.fakeRoutines.recorded()), tc.want)
		}
	}
}
