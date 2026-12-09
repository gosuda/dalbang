package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeRoutines is a port.Routines and RoutineRuns whose answers each test
// sets. Every use case records its call.
type fakeRoutines struct {
	routine port.Routine
	keys    []port.WebhookKey
	run     port.RoutineRun
	// err fails every use case.
	err error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

type (
	createRoutineCall struct {
		bot port.BotID
		in  port.RoutineInput
	}
	historyCall struct {
		id    port.RoutineID
		limit int
	}
	fireWebhookCall struct {
		id   port.TriggerID
		key  string
		body []byte
	}
)

func newFakeRoutines() *fakeRoutines {
	created := time.Date(2026, 12, 9, 18, 30, 0, 0, seoul)

	return &fakeRoutines{
		routine: port.Routine{
			ID: "routine-1", Bot: "bot-1", Name: "Morning brief", Instructions: "Summarize the night.", Paused: port.PausedByBudget,
			Triggers: []port.Trigger{
				{ID: "trigger-1", Spec: port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: "0 9 * * 1-5", TimeZone: "Asia/Seoul"}},
				{ID: "trigger-2", Spec: port.WebhookTrigger{KeyHash: port.TokenHash{1}}},
				{ID: "trigger-3", Spec: port.PageWatchTrigger{URL: "https://shop.example.com", Every: 30 * time.Minute, Change: port.ChangeText}, Cursor: port.TriggerCursor{Value: "{}", CheckedAt: created}},
			},
			CreatedAt: created, UpdatedAt: created.Add(time.Hour),
		},
		keys: []port.WebhookKey{{Trigger: "trigger-2", Key: "the-key"}},
		run: port.RoutineRun{
			ID: "run-1", Routine: "routine-1", Trigger: "trigger-2", StartedAt: created, EndedAt: created.Add(time.Minute),
			Outcome: port.RunSkipped, Skip: port.SkippedForGap,
		},
	}
}

func (f *fakeRoutines) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeRoutines) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeRoutines) ListRoutines(context.Context, port.Principal, port.BotID) ([]port.Routine, error) {
	return []port.Routine{f.routine}, f.err
}

func (f *fakeRoutines) CreateRoutine(_ context.Context, _ port.Principal, bot port.BotID, in port.RoutineInput) (port.Routine, []port.WebhookKey, error) {
	f.record(createRoutineCall{bot, in})

	return f.routine, f.keys, f.err
}

func (f *fakeRoutines) UpdateRoutine(_ context.Context, _ port.Principal, id port.RoutineID, in port.RoutineInput) (port.Routine, []port.WebhookKey, error) {
	f.record(createRoutineCall{port.BotID(id), in})

	return f.routine, nil, f.err
}

func (f *fakeRoutines) DeleteRoutine(_ context.Context, _ port.Principal, id port.RoutineID) error {
	f.record(id)

	return f.err
}

func (f *fakeRoutines) TestRoutine(_ context.Context, _ port.Principal, id port.RoutineID) (port.RoutineRun, error) {
	f.record(id)

	return f.run, f.err
}

func (f *fakeRoutines) RoutineHistory(_ context.Context, _ port.Principal, id port.RoutineID, limit int) ([]port.RoutineRun, error) {
	f.record(historyCall{id, limit})

	return []port.RoutineRun{f.run}, f.err
}

func (f *fakeRoutines) FireWebhook(_ context.Context, id port.TriggerID, key string, body []byte) (port.RoutineRun, error) {
	f.record(fireWebhookCall{id, key, body})

	return f.run, f.err
}
