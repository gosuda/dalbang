package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// SignIn checks the password outside any transaction, since argon2id takes
// tens of milliseconds, and starts the session in a second one.
func (a *App) SignIn(ctx context.Context, creds port.Credentials) (port.Session, error) {
	if err := creds.Validate(); err != nil {
		return port.Session{}, fmt.Errorf("sign in: %w", err)
	}

	attempt, ok := a.signIns.admit(asciiLower(creds.Email))
	if !ok {
		return port.Session{}, fmt.Errorf("sign in: %w", port.ErrRateLimited)
	}

	account, err := a.checkPassword(ctx, creds)
	if err != nil {
		return port.Session{}, fmt.Errorf("sign in: %w", err)
	}

	a.signIns.succeeded(attempt)

	var sess port.Session

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		sess, err = startSession(ctx, tx, account, time.Now())

		return err
	})
	if err != nil {
		return port.Session{}, fmt.Errorf("sign in: %w", err)
	}

	return sess, nil
}

// checkPassword returns the account creds names when the password matches.
// An unknown email costs one verification against the dummy hash, as a wrong
// password does, so the time taken does not tell the two apart.
func (a *App) checkPassword(ctx context.Context, creds port.Credentials) (port.AccountID, error) {
	var (
		account port.Account
		stored  port.PasswordHash
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		account, stored, err = tx.AccountByEmail(ctx, creds.Email)

		return err
	})

	known := err == nil

	switch {
	case errors.Is(err, port.ErrNotFound):
		stored = a.dummyHash
	case err != nil:
		return "", err
	}

	match, err := a.passwords.verify(ctx, stored, creds.Password)
	if err != nil {
		return "", fmt.Errorf("account %s: %w", account.ID, err)
	}

	if !known || !match {
		return "", port.ErrUnauthenticated
	}

	return account.ID, nil
}

// Refresh decides and writes in one transaction, so two calls with one token
// cannot both rotate: the second finds the token rotated away.
func (a *App) Refresh(ctx context.Context, refreshToken string) (port.Session, error) {
	presented := hashToken(refreshToken)

	var (
		sess   port.Session
		id     port.SessionID
		reused bool
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.SessionByRefresh(ctx, presented)
		id = rec.ID
		now := time.Now()

		switch {
		case err != nil:
			return unauthenticatedIfMissing(err)
		case rec.Revoked:
			return port.ErrUnauthenticated
		case !sameHash(rec.Current.RefreshHash, presented):
			reused = true

			return revoke(ctx, tx, rec, port.RevokedByRefreshReuse)
		case !now.Before(rec.Current.RefreshExpiresAt):
			return port.ErrExpired
		}

		var next port.SessionHashes

		sess, next = issueTokens(now)

		return tx.RotateSession(ctx, rec.ID, next)
	})

	switch {
	case err != nil:
		return port.Session{}, fmt.Errorf("refresh: %w", err)
	case reused:
		a.lives.end(id)

		return port.Session{}, fmt.Errorf("refresh: reused token revoked its session: %w", port.ErrUnauthenticated)
	default:
		a.lives.bind(id, sess.RefreshExpiresAt)

		return sess, nil
	}
}

// SignOut revokes p's session and ends every use bound to it. A session p
// names but storage lacks is an
// internal fault, not a not_found for the client. When something else
// revoked the session after p was authenticated, SignOut fails with
// ErrUnauthenticated, the answer the client would get a moment later.
func (a *App) SignOut(ctx context.Context, p port.Principal) error {
	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return revoke(ctx, tx, port.SessionRecord{ID: p.SessionID, AccountID: p.Account.ID}, port.RevokedBySignOut)
	})

	switch {
	case errors.Is(err, port.ErrNotFound):
		return fmt.Errorf("sign out: session %s is not stored", p.SessionID)
	case errors.Is(err, port.ErrConflict):
		return fmt.Errorf("sign out: session %s was revoked before: %w", p.SessionID, port.ErrUnauthenticated)
	case err != nil:
		return fmt.Errorf("sign out: %w", err)
	default:
		a.lives.end(p.SessionID)

		return nil
	}
}

// Authenticate resolves accessToken and binds its session in a.lives until
// the session's refresh expiry, so the uses the principal starts end with
// the session. An account its session names but storage lacks is an
// internal fault, not a not_found for the client.
func (a *App) Authenticate(ctx context.Context, accessToken string) (port.Principal, error) {
	var (
		p     port.Principal
		until time.Time
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.SessionByAccess(ctx, hashToken(accessToken))

		switch {
		case err != nil:
			return unauthenticatedIfMissing(err)
		case rec.Revoked:
			return port.ErrUnauthenticated
		case !time.Now().Before(rec.Current.AccessExpiresAt):
			return port.ErrExpired
		}

		account, err := tx.Account(ctx, rec.AccountID)

		switch {
		case errors.Is(err, port.ErrNotFound):
			return fmt.Errorf("session %s names account %s, which is not stored", rec.ID, rec.AccountID)
		case err != nil:
			return err
		}

		p, until = port.Principal{Account: account, SessionID: rec.ID}, rec.Current.RefreshExpiresAt

		return nil
	})
	if err != nil {
		return port.Principal{}, fmt.Errorf("authenticate: %w", err)
	}

	a.lives.bind(p.SessionID, until)

	return p, nil
}
