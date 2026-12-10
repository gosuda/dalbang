package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeMemory is a port.Memory whose answers each test sets. Every use case
// records its call.
type fakeMemory struct {
	entry port.MemoryEntry
	// err fails every use case.
	err error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

type (
	listMemoryCall struct {
		p   port.Principal
		bot port.BotID
	}
	editMemoryCall struct {
		p  port.Principal
		id port.MemoryEntryID
		in port.MemoryInput
	}
	decideMemoryCall struct {
		p       port.Principal
		id      port.MemoryEntryID
		approve bool
	}
	deleteMemoryCall struct {
		p  port.Principal
		id port.MemoryEntryID
	}
)

func newFakeMemory() *fakeMemory {
	created := time.Date(2026, 12, 9, 18, 30, 0, 0, seoul)

	return &fakeMemory{entry: port.MemoryEntry{
		ID: "entry-1", Bot: "bot-1", Kind: port.MemoryPreference, Text: "Write reports in Korean.",
		Source:     port.MemorySource{Kind: port.SourceToolCall, Task: "task-1", Call: "call-1"},
		ProposedBy: "account-ada", State: port.MemoryActive, Untrusted: true,
		CreatedAt: created, UpdatedAt: created.Add(time.Minute),
	}}
}

func (f *fakeMemory) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeMemory) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeMemory) ListMemory(_ context.Context, p port.Principal, bot port.BotID) ([]port.MemoryEntry, error) {
	f.record(listMemoryCall{p, bot})

	return []port.MemoryEntry{f.entry}, f.err
}

func (f *fakeMemory) EditMemoryEntry(_ context.Context, p port.Principal, id port.MemoryEntryID, in port.MemoryInput) (port.MemoryEntry, error) {
	f.record(editMemoryCall{p, id, in})

	return f.entry, f.err
}

func (f *fakeMemory) DecideMemoryEntry(_ context.Context, p port.Principal, id port.MemoryEntryID, approve bool) (port.MemoryEntry, error) {
	f.record(decideMemoryCall{p, id, approve})

	return f.entry, f.err
}

func (f *fakeMemory) DeleteMemoryEntry(_ context.Context, p port.Principal, id port.MemoryEntryID) error {
	f.record(deleteMemoryCall{p, id})

	return f.err
}
