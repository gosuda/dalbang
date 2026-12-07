package porttest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// created has nanoseconds, so a store that rounds times fails the checks.
var created = time.Date(2026, 12, 8, 9, 30, 15, 123456789, time.UTC)

func newHash() port.TokenHash {
	return sha256.Sum256([]byte(rand.Text()))
}

func newPasswordHash() port.PasswordHash {
	return port.PasswordHash("$argon2id$v=19$m=65536,t=3,p=4$" + rand.Text())
}

func newAccount(id port.AccountID, email string) port.Account {
	return port.Account{ID: id, Email: email, Name: "Name of " + string(id), Role: port.RoleMember, CreatedAt: created}
}

// addAccount stores a new account and returns it.
func addAccount(t *testing.T, repo port.Repo, id port.AccountID, email string) port.Account {
	t.Helper()

	a := newAccount(id, email)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateAccount(ctx, a, newPasswordHash())
	})

	return a
}

func newHashes() port.SessionHashes {
	return port.SessionHashes{
		AccessHash:       newHash(),
		AccessExpiresAt:  created.Add(15 * time.Minute),
		RefreshHash:      newHash(),
		RefreshExpiresAt: created.Add(30 * 24 * time.Hour),
	}
}

func newSession(id port.SessionID, account port.AccountID) port.SessionRecord {
	return port.SessionRecord{ID: id, AccountID: account, Current: newHashes()}
}

// addSession stores a session for a new account and returns it.
func addSession(t *testing.T, repo port.Repo) port.SessionRecord {
	t.Helper()

	s := newSession("ses-ada", addAccount(t, repo, "acc-ada", "ada@example.com").ID)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateSession(ctx, s)
	})

	return s
}

func newInvite(id port.InviteID, by port.AccountID, email string) port.InviteRecord {
	return port.InviteRecord{
		ID:        id,
		CodeHash:  newHash(),
		Email:     email,
		Role:      port.RoleMember,
		ExpiresAt: created.Add(7 * 24 * time.Hour),
		CreatedBy: by,
	}
}

// addInvite stores an invite from a new admin and returns it.
func addInvite(t *testing.T, repo port.Repo) port.InviteRecord {
	t.Helper()

	inv := newInvite("inv-grace", addAccount(t, repo, "acc-admin", "admin@example.com").ID, "grace@example.com")
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateInvite(ctx, inv)
	})

	return inv
}

// newEvent returns an event whose Seq is junk, since storage must ignore it.
func newEvent(id port.EventID, payload string) port.Event {
	return port.Event{
		Seq:         -7,
		ID:          id,
		Stream:      "account/acc-ada",
		Kind:        "test.happened",
		KindVersion: 1,
		Time:        created,
		Actor:       "account/acc-admin",
		Payload:     json.RawMessage(payload),
	}
}

func newEvents(n int) []port.Event {
	events := make([]port.Event, n)
	for i := range events {
		events[i] = newEvent(port.EventID(fmt.Sprintf("evt-%d", i)), fmt.Sprintf(`{"n": %d}`, i))
	}

	return events
}

// The equal functions compare in UTC, since a store may return times in
// another location and only the instant is part of the contract.

func equalAccount(t *testing.T, what string, got, want port.Account) {
	t.Helper()

	got.CreatedAt, want.CreatedAt = got.CreatedAt.UTC(), want.CreatedAt.UTC()
	equal(t, what, got, want)
}

func equalSession(t *testing.T, what string, got, want port.SessionRecord) {
	t.Helper()

	for _, s := range []*port.SessionRecord{&got, &want} {
		s.Current.AccessExpiresAt = s.Current.AccessExpiresAt.UTC()
		s.Current.RefreshExpiresAt = s.Current.RefreshExpiresAt.UTC()
	}
	equal(t, what, got, want)
}

func equalInvite(t *testing.T, what string, got, want port.InviteRecord) {
	t.Helper()

	got.ExpiresAt, want.ExpiresAt = got.ExpiresAt.UTC(), want.ExpiresAt.UTC()
	equal(t, what, got, want)
}
