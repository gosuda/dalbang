package http_test

import (
	"context"
	"crypto/rand"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeNotices is the app sign-in, Web Push and attention use cases, whose
// answers each test sets. Every use case records its call.
type fakeNotices struct {
	code    string
	session port.Session
	sub     port.PushSubscription
	// err fails every use case.
	err error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

type (
	authorizeAppCall struct {
		p   port.Principal
		req port.AppAuthorization
	}
	exchangeAppCodeCall struct{ ex port.AppCodeExchange }
	acknowledgeCall     struct {
		p  port.Principal
		id port.AttentionID
	}
	subscribePushCall struct {
		p  port.Principal
		in port.PushSubscriptionInput
	}
	unsubscribePushCall struct {
		p  port.Principal
		id port.PushSubscriptionID
	}
)

func newFakeNotices() *fakeNotices {
	return &fakeNotices{
		code: rand.Text(),
		session: port.Session{
			AccessToken: rand.Text(), AccessExpiresAt: time.Now().Add(time.Hour).In(seoul),
			RefreshToken: rand.Text(), RefreshExpiresAt: time.Now().Add(30 * 24 * time.Hour).In(seoul),
		},
		sub: port.PushSubscription{ID: "sub-1", CreatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, seoul)},
	}
}

func (f *fakeNotices) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeNotices) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeNotices) AuthorizeApp(_ context.Context, p port.Principal, req port.AppAuthorization) (string, error) {
	f.record(authorizeAppCall{p, req})

	return f.code, f.err
}

func (f *fakeNotices) ExchangeAppCode(_ context.Context, ex port.AppCodeExchange) (port.Session, error) {
	f.record(exchangeAppCodeCall{ex})

	return f.session, f.err
}

func (f *fakeNotices) AcknowledgeAttention(_ context.Context, p port.Principal, id port.AttentionID) error {
	f.record(acknowledgeCall{p, id})

	return f.err
}

func (f *fakeNotices) SubscribePush(_ context.Context, p port.Principal, in port.PushSubscriptionInput) (port.PushSubscription, error) {
	f.record(subscribePushCall{p, in})

	return f.sub, f.err
}

func (f *fakeNotices) UnsubscribePush(_ context.Context, p port.Principal, id port.PushSubscriptionID) error {
	f.record(unsubscribePushCall{p, id})

	return f.err
}
