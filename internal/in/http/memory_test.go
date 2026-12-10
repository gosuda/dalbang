package http_test

import (
	"reflect"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// entryJSON is e as docs/api.md writes a memory entry answer.
func entryJSON(e port.MemoryEntry) map[string]any {
	return map[string]any{
		"id": string(e.ID), "bot_id": string(e.Bot), "kind": string(e.Kind), "text": e.Text,
		"source":      map[string]any{"kind": string(e.Source.Kind), "task_id": string(e.Source.Task), "call_id": string(e.Source.Call)},
		"proposed_by": string(e.ProposedBy), "state": string(e.State), "untrusted": true,
		"created_at": e.CreatedAt.UTC().Format(time.RFC3339Nano), "updated_at": e.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

// TestNew_memoryRoutes: each memory route hands its use case the bot or
// entry of its path and what its body says, and answers as docs/api.md
// writes it.
func TestNew_memoryRoutes(t *testing.T) {
	t.Parallel()

	ada := newFakeApp().principal

	cases := []struct {
		name, method, path, body string
		wantStatus               int
		wantCall                 any
		wantList                 bool
	}{
		{"list", "GET", "/v1/bots/bot-1/memory", "", 200, listMemoryCall{ada, "bot-1"}, true},
		{
			"edit", "PUT", "/v1/memory/entry-1", `{"kind":"rule","text":"Never pay."}`, 200,
			editMemoryCall{ada, "entry-1", port.MemoryInput{Kind: port.MemoryRule, Text: "Never pay."}},
			false,
		},
		{"approve", "POST", "/v1/memory/entry-1/decision", `{"verdict":"approve"}`, 200, decideMemoryCall{ada, "entry-1", true}, false},
		{"reject", "POST", "/v1/memory/entry-1/decision", `{"verdict":"reject"}`, 200, decideMemoryCall{ada, "entry-1", false}, false},
		{"delete", "DELETE", "/v1/memory/entry-1", "", 204, deleteMemoryCall{ada, "entry-1"}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			r := newRequest(t, tc.method, tc.path, tc.body)
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)

			want := map[string]any(nil)
			switch {
			case tc.wantList:
				want = map[string]any{"entries": []any{entryJSON(f.entry)}}
			case tc.wantStatus != 204:
				want = entryJSON(f.entry)
			}

			if rec.Code != tc.wantStatus || !reflect.DeepEqual(got, want) {
				t.Errorf("answer %d %v, want %d %v", rec.Code, got, tc.wantStatus, want)
			}

			if calls := f.fakeMemory.recorded(); len(calls) != 1 || calls[0] != tc.wantCall {
				t.Errorf("the use cases got %+v, want %+v", calls, tc.wantCall)
			}
		})
	}
}

// TestNew_memoryRefusals: a verdict other than approve or reject is refused
// before any use case runs, and the use cases' not_found and conflict reach
// the client with their statuses.
func TestNew_memoryRefusals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, method, path, body string
		err                      error
		wantStatus               int
		wantCode, wantField      string
		wantCalls                int
	}{
		{"unknown verdict", "POST", "/v1/memory/entry-1/decision", `{"verdict":"allow_once"}`, nil, 400, "invalid", "verdict", 0},
		{"decided entry", "POST", "/v1/memory/entry-1/decision", `{"verdict":"approve"}`, port.ErrConflict, 409, "conflict", "", 1},
		{"archived bot", "PUT", "/v1/memory/entry-1", `{"kind":"fact","text":"x"}`, port.ErrConflict, 409, "conflict", "", 1},
		{"another's bot", "GET", "/v1/bots/bot-2/memory", "", port.ErrNotFound, 404, "not_found", "", 1},
		{"unknown entry", "DELETE", "/v1/memory/entry-9", "", port.ErrNotFound, 404, "not_found", "", 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			f.fakeMemory.err = tc.err
			r := newRequest(t, tc.method, tc.path, tc.body)
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newAgentHandler(t, f, discardLogs()), r)

			if field, _ := got["field"].(string); rec.Code != tc.wantStatus || got["code"] != tc.wantCode || field != tc.wantField {
				t.Errorf("answer %d %v, want %d %s field %q", rec.Code, got, tc.wantStatus, tc.wantCode, tc.wantField)
			}

			if calls := f.fakeMemory.recorded(); len(calls) != tc.wantCalls {
				t.Errorf("the use cases got %+v, want %d calls", calls, tc.wantCalls)
			}
		})
	}
}
