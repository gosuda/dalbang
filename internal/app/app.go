// Package app holds dalbang's business decisions behind port.App: who may
// enroll, how passwords and tokens are kept, and how sessions live and end.
package app

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	accessLifetime  = time.Hour
	refreshLifetime = 30 * 24 * time.Hour
	inviteLifetime  = 7 * 24 * time.Hour
)

// App keeps its data in a port.Repo and its brute-force counters and
// argon2id slots in memory, so one App serves the whole process.
type App struct {
	repo       port.Repo
	signIns    *limiter
	setupTries *limiter
	passwords  passwords
	dummyHash  port.PasswordHash
}

var _ port.App = (*App)(nil)

// New returns an App on repo with empty brute-force counters.
func New(repo port.Repo) *App {
	return &App{
		repo:       repo,
		signIns:    newLimiter(),
		setupTries: newLimiter(),
		passwords:  newPasswords(),
		dummyHash:  encodePassword(make([]byte, saltBytes), make([]byte, keyBytes)),
	}
}

func (a *App) Ready(ctx context.Context) error {
	return a.repo.Ready(ctx)
}

// issueTokens returns a fresh pair of session tokens for the client and
// what storage keeps of them.
func issueTokens(now time.Time) (port.Session, port.SessionHashes) {
	access, accessHash := newToken()
	refresh, refreshHash := newToken()
	sess := port.Session{
		AccessToken:      access,
		AccessExpiresAt:  now.Add(accessLifetime),
		RefreshToken:     refresh,
		RefreshExpiresAt: now.Add(refreshLifetime),
	}

	return sess, port.SessionHashes{
		AccessHash:       accessHash,
		AccessExpiresAt:  sess.AccessExpiresAt,
		RefreshHash:      refreshHash,
		RefreshExpiresAt: sess.RefreshExpiresAt,
	}
}

// startSession stores a new session for account and logs its start.
func startSession(ctx context.Context, tx port.RepoTx, account port.AccountID, now time.Time) (port.Session, error) {
	sess, current := issueTokens(now)
	rec := port.SessionRecord{ID: port.SessionID(rand.Text()), AccountID: account, Current: current}

	if err := tx.CreateSession(ctx, rec); err != nil {
		return port.Session{}, err
	}

	started := fact{sessionStream(rec.ID), port.SessionStarted{SessionID: rec.ID, AccountID: account}}
	if err := appendEvents(ctx, tx, accountStream(account), started); err != nil {
		return port.Session{}, err
	}

	return sess, nil
}

// revoke ends session s for good and logs why.
func revoke(ctx context.Context, tx port.RepoTx, s port.SessionRecord, reason port.RevokeReason) error {
	if err := tx.RevokeSession(ctx, s.ID); err != nil {
		return err
	}

	revoked := fact{sessionStream(s.ID), port.SessionRevoked{SessionID: s.ID, Reason: reason}}

	return appendEvents(ctx, tx, accountStream(s.AccountID), revoked)
}

// fact is one event to log: what it is about and what happened.
type fact struct {
	stream  string
	payload port.EventPayload
}

// The event streams. An actor is named the way its stream is.
const instanceStream = "instance"

func accountStream(id port.AccountID) string { return "account/" + string(id) }
func sessionStream(id port.SessionID) string { return "session/" + string(id) }
func inviteStream(id port.InviteID) string   { return "invite/" + string(id) }

func appendEvents(ctx context.Context, tx port.RepoTx, actor string, facts ...fact) error {
	now := time.Now()
	events := make([]port.Event, len(facts))
	for i, f := range facts {
		events[i] = port.Event{ID: port.EventID(rand.Text()), Stream: f.stream, Time: now, Actor: actor}
		if err := events[i].SetPayload(f.payload); err != nil {
			return err
		}
	}

	return tx.AppendEvents(ctx, events...)
}

// sameHash compares in constant time, so the time taken says nothing about
// how much of a stored hash a guess matched.
func sameHash(a, b port.TokenHash) bool {
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// unauthenticatedIfMissing turns a lookup by credential that found nothing
// into ErrUnauthenticated, so a client never learns more than "not
// authenticated" about a token it holds.
func unauthenticatedIfMissing(err error) error {
	if errors.Is(err, port.ErrNotFound) {
		return port.ErrUnauthenticated
	}

	return err
}

// asciiLower folds ASCII letters only, the way storage matches emails, so a
// brute-force key or an invite check sees the same email storage does.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}

	return string(b)
}
