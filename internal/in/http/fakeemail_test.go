package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeEmail is the use cases that confirm an address, whose answers each test
// sets. Every use case records its call.
type fakeEmail struct {
	account port.Account
	email   string
	// err fails every use case.
	err error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

type (
	changeEmailCall struct {
		p   port.Principal
		req port.EmailChange
	}
	sendEmailConfirmationCall struct{ p port.Principal }
	confirmEmailCall          struct{ token string }
)

func newFakeEmail() *fakeEmail {
	return &fakeEmail{
		account: port.Account{
			ID: "account-ada", Email: "ada@lovelace.example", Name: "Ada", Role: port.RoleAdmin,
			CreatedAt: time.Date(2026, 12, 1, 18, 30, 0, 0, seoul),
		},
		email: "ada@lovelace.example",
	}
}

func (f *fakeEmail) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeEmail) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeEmail) ChangeEmail(_ context.Context, p port.Principal, req port.EmailChange) (port.Account, error) {
	f.record(changeEmailCall{p, req})

	return f.account, f.err
}

func (f *fakeEmail) SendEmailConfirmation(_ context.Context, p port.Principal) error {
	f.record(sendEmailConfirmationCall{p})

	return f.err
}

func (f *fakeEmail) ConfirmEmail(_ context.Context, token string) (string, error) {
	f.record(confirmEmailCall{token})

	return f.email, f.err
}
