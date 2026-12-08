package http_test

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeAgent is a port.Bots, Chat, Approvals, Models and Images whose answers
// each test sets. Every use case records its call.
type fakeAgent struct {
	bot    port.Bot
	bots   []port.Bot
	offers []port.ModelOffer
	task   port.TaskID
	image  []byte
	rule   port.Rule
	rules  []port.Rule
	// err fails every use case.
	err error

	// WatchBot sends events, then returns what watchEnd gives it, or the
	// cause of ctx; it sends what it returned to watchDone when that is set.
	events    []port.Event
	watchEnd  chan error
	watchDone chan error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

type (
	listModelsCall struct{ p port.Principal }
	listBotsCall   struct{ p port.Principal }
	createBotCall  struct {
		p port.Principal
		s port.BotSettings
	}
	updateBotCall struct {
		p  port.Principal
		id port.BotID
		s  port.BotSettings
	}
	archiveBotCall struct {
		p  port.Principal
		id port.BotID
	}
	postMessageCall struct {
		p   port.Principal
		bot port.BotID
		msg port.ChatMessage
	}
	watchBotCall struct {
		p port.Principal
		w port.BotCursor
	}
	stopTaskCall struct {
		p    port.Principal
		task port.TaskID
	}
	decideCall struct {
		p  port.Principal
		id port.ApprovalID
		d  port.ApprovalDecision
	}
	imageCall struct {
		p   port.Principal
		ref port.BlobRef
	}
	listRulesCall  struct{ p port.Principal }
	createRuleCall struct {
		p  port.Principal
		in port.RuleInput
	}
	updateRuleCall struct {
		p  port.Principal
		id port.RuleID
		in port.RuleInput
	}
	deleteRuleCall struct {
		p  port.Principal
		id port.RuleID
	}
)

func newFakeAgent() *fakeAgent {
	created := time.Date(2026, 12, 2, 17, 0, 0, 0, seoul)

	return &fakeAgent{
		bot: port.Bot{
			ID:           "bot-1",
			Owner:        "account-ada",
			Name:         "Scout",
			Avatar:       "sha256-avatar",
			Model:        port.ModelRef{Provider: "anthropic", ID: "claude-opus-5-5"},
			Instructions: "Answer in Korean.",
			Status:       port.BotActive,
			CreatedAt:    created,
		},
		offers: []port.ModelOffer{
			{Model: port.ModelRef{Provider: "xai", ID: "grok-5"}, ImageInput: true, Computer: true, Search: port.SearchSources{Web: true, X: true}},
			{Model: port.ModelRef{Provider: "openai", ID: "gpt-6-mini"}},
		},
		task: "task-1",
		rule: port.Rule{
			ID: "rule-1", Kind: port.RuleAllow,
			Scope: port.RuleScope{Tool: "fetch", Target: port.TargetPattern{Kind: port.TargetDomain, Value: "example.com"}},
		},
		image: []byte("\x89PNG\r\n\x1a\n image"),
		events: []port.Event{
			{
				Seq: 7, ID: "event-7", Stream: "bot/bot-1", Kind: port.KindMessagePosted, KindVersion: 1,
				Time: created.Add(time.Minute), Actor: "session/session-ada",
				Payload: json.RawMessage(`{"task_id":"task-1","from":"user","text":"안녕"}`),
			},
			{
				Seq: 9, ID: "event-9", Stream: "bot/bot-1", Kind: port.KindTaskStateChanged, KindVersion: 1,
				Time: created.Add(2 * time.Minute), Actor: "bot/bot-1",
				Payload: json.RawMessage(`{"task_id":"task-1","from":"idle","to":"thinking"}`),
			},
		},
		watchEnd: make(chan error),
	}
}

func (f *fakeAgent) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeAgent) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeAgent) ListModels(_ context.Context, p port.Principal) ([]port.ModelOffer, error) {
	f.record(listModelsCall{p: p})

	return f.offers, f.err
}

func (f *fakeAgent) CreateBot(_ context.Context, p port.Principal, s port.BotSettings) (port.Bot, error) {
	f.record(createBotCall{p: p, s: s})

	return f.bot, f.err
}

func (f *fakeAgent) ListBots(_ context.Context, p port.Principal) ([]port.Bot, error) {
	f.record(listBotsCall{p: p})

	return f.bots, f.err
}

func (f *fakeAgent) UpdateBot(_ context.Context, p port.Principal, id port.BotID, s port.BotSettings) (port.Bot, error) {
	f.record(updateBotCall{p: p, id: id, s: s})

	return f.bot, f.err
}

func (f *fakeAgent) ArchiveBot(_ context.Context, p port.Principal, id port.BotID) (port.Bot, error) {
	f.record(archiveBotCall{p: p, id: id})

	return f.bot, f.err
}

func (f *fakeAgent) PostMessage(_ context.Context, p port.Principal, bot port.BotID, msg port.ChatMessage) (port.TaskID, error) {
	f.record(postMessageCall{p: p, bot: bot, msg: msg})

	return f.task, f.err
}

func (f *fakeAgent) WatchBot(ctx context.Context, p port.Principal, w port.BotCursor, send func(port.Event) error) error {
	f.record(watchBotCall{p: p, w: w})

	err := f.watch(ctx, send)
	if f.watchDone != nil {
		f.watchDone <- err
	}

	return err
}

func (f *fakeAgent) watch(ctx context.Context, send func(port.Event) error) error {
	if f.err != nil {
		return f.err
	}

	for _, e := range f.events {
		if err := send(e); err != nil {
			return err
		}
	}

	select {
	case err := <-f.watchEnd:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (f *fakeAgent) StopTask(_ context.Context, p port.Principal, task port.TaskID) error {
	f.record(stopTaskCall{p: p, task: task})

	return f.err
}

func (f *fakeAgent) DecideApproval(_ context.Context, p port.Principal, id port.ApprovalID, d port.ApprovalDecision) error {
	f.record(decideCall{p: p, id: id, d: d})

	return f.err
}

func (f *fakeAgent) Image(_ context.Context, p port.Principal, ref port.BlobRef) ([]byte, error) {
	f.record(imageCall{p: p, ref: ref})

	return f.image, f.err
}

func (f *fakeAgent) ListRules(_ context.Context, p port.Principal) ([]port.Rule, error) {
	f.record(listRulesCall{p: p})

	return f.rules, f.err
}

func (f *fakeAgent) CreateRule(_ context.Context, p port.Principal, in port.RuleInput) (port.Rule, error) {
	f.record(createRuleCall{p: p, in: in})

	return f.rule, f.err
}

func (f *fakeAgent) UpdateRule(_ context.Context, p port.Principal, id port.RuleID, in port.RuleInput) (port.Rule, error) {
	f.record(updateRuleCall{p: p, id: id, in: in})

	return f.rule, f.err
}

func (f *fakeAgent) DeleteRule(_ context.Context, p port.Principal, id port.RuleID) error {
	f.record(deleteRuleCall{p: p, id: id})

	return f.err
}
