package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeSSO is a port.SSOProviders and SSOSignIn whose answers each test
// sets. Every use case records its call.
type fakeSSO struct {
	provider port.SSOProvider
	url      string
	session  port.Session
	// err fails every use case; FinishSSO still returns url beside it.
	err error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

type (
	setSSOProviderCall struct {
		p    port.Principal
		team port.TeamID
		in   port.SSOProviderInput
	}
	removeSSOProviderCall struct {
		p    port.Principal
		team port.TeamID
	}
	startSSOCall struct {
		p     port.Principal
		start port.SSOStart
	}
	finishSSOCall   struct{ state, code string }
	exchangeSSOCall struct{ code, verifier string }
)

func newFakeSSO() *fakeSSO {
	return &fakeSSO{
		provider: port.SSOProvider{
			Team: "team-1", Issuer: "https://accounts.example.com", ClientID: "dalbang",
			ClientSecret: port.Sealed("age-encryption.org/v1\nsealed"), EmailDomain: "example.com",
			UpdatedAt: time.Date(2026, 12, 10, 18, 30, 0, 0, seoul),
		},
		url: "https://accounts.example.com/authorize?state=s",
	}
}

func (f *fakeSSO) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeSSO) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeSSO) SetSSOProvider(_ context.Context, p port.Principal, team port.TeamID, in port.SSOProviderInput) (port.SSOProvider, error) {
	f.record(setSSOProviderCall{p, team, in})

	return f.provider, f.err
}

func (f *fakeSSO) RemoveSSOProvider(_ context.Context, p port.Principal, team port.TeamID) error {
	f.record(removeSSOProviderCall{p, team})

	return f.err
}

func (f *fakeSSO) StartSSO(_ context.Context, start port.SSOStart) (string, error) {
	f.record(startSSOCall{start: start})

	return f.url, f.err
}

func (f *fakeSSO) StartSSOLink(_ context.Context, p port.Principal, start port.SSOStart) (string, error) {
	f.record(startSSOCall{p, start})

	return f.url, f.err
}

func (f *fakeSSO) FinishSSO(_ context.Context, state, code string) (string, error) {
	f.record(finishSSOCall{state, code})

	return f.url, f.err
}

func (f *fakeSSO) ExchangeSSO(_ context.Context, code, verifier string) (port.Session, error) {
	f.record(exchangeSSOCall{code, verifier})

	return f.session, f.err
}
