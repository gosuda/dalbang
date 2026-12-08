package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeVault is a port.Vault and SecureForms whose answers each test sets.
// Every use case records its call.
type fakeVault struct {
	item port.VaultItem
	// err fails every use case.
	err error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

type (
	createVaultItemCall struct {
		p  port.Principal
		in port.VaultItemInput
	}
	updateVaultItemCall struct {
		p  port.Principal
		id port.VaultItemID
		in port.VaultItemInput
	}
	deleteVaultItemCall struct {
		p  port.Principal
		id port.VaultItemID
	}
	answerFormCall struct {
		p  port.Principal
		id port.SecureFormID
		a  port.SecureFormAnswer
	}
	declineFormCall struct {
		p  port.Principal
		id port.SecureFormID
	}
)

func newFakeVault() *fakeVault {
	created := time.Date(2026, 12, 3, 9, 0, 0, 0, seoul)

	return &fakeVault{item: port.VaultItem{
		ID: "item-1", Owner: "account-ada", Name: "Shop login", Kind: port.VaultLogin,
		Origins: []port.Origin{"https://shop.example.com"}, Username: "ada@example.com",
		CreatedAt: created, UpdatedAt: created.Add(time.Hour),
	}}
}

func (f *fakeVault) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeVault) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeVault) ListVaultItems(context.Context, port.Principal) ([]port.VaultItem, error) {
	return []port.VaultItem{f.item}, f.err
}

func (f *fakeVault) CreateVaultItem(_ context.Context, p port.Principal, in port.VaultItemInput) (port.VaultItem, error) {
	f.record(createVaultItemCall{p, in})

	return f.item, f.err
}

func (f *fakeVault) UpdateVaultItem(_ context.Context, p port.Principal, id port.VaultItemID, in port.VaultItemInput) (port.VaultItem, error) {
	f.record(updateVaultItemCall{p, id, in})

	return f.item, f.err
}

func (f *fakeVault) DeleteVaultItem(_ context.Context, p port.Principal, id port.VaultItemID) error {
	f.record(deleteVaultItemCall{p, id})

	return f.err
}

func (f *fakeVault) AnswerSecureForm(_ context.Context, p port.Principal, id port.SecureFormID, a port.SecureFormAnswer) (port.VaultItem, error) {
	f.record(answerFormCall{p, id, a})

	return f.item, f.err
}

func (f *fakeVault) DeclineSecureForm(_ context.Context, p port.Principal, id port.SecureFormID) error {
	f.record(declineFormCall{p, id})

	return f.err
}
