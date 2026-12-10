package app

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var _ port.AppSignIn = (*App)(nil)

func (a *App) AuthorizeApp(ctx context.Context, p port.Principal, req port.AppAuthorization) (string, error) {
	if err := req.Validate(); err != nil {
		return "", fmt.Errorf("authorize app: %w", err)
	}

	code, h := newToken()
	rec := port.AppCodeRecord{Hash: h, Account: p.Account.ID, Redirect: req.Redirect, Challenge: req.Challenge, ExpiresAt: time.Now().Add(port.AppCodeLifetime)}

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateAppCode(ctx, rec)
	})
	if err != nil {
		return "", fmt.Errorf("authorize app: %w", err)
	}

	return code, nil
}

// ExchangeAppCode takes the code and, in the same transaction, starts the
// session when the exchange matches. A refused exchange returns nil from
// the transaction, so the take that spent the code commits, and fails after
// it, as a reused refresh token does.
func (a *App) ExchangeAppCode(ctx context.Context, ex port.AppCodeExchange) (port.Session, error) {
	if err := ex.Validate(); err != nil {
		return port.Session{}, fmt.Errorf("exchange app code: %w", err)
	}

	var (
		sess    port.Session
		refused error
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.TakeAppCode(ctx, hashToken(ex.Code))
		now := time.Now()

		switch {
		case errors.Is(err, port.ErrNotFound):
			refused = port.ErrUnauthenticated

			return nil
		case err != nil:
			return err
		case !now.Before(rec.ExpiresAt):
			refused = port.ErrExpired

			return nil
		case !sameChallenge(ex.Verifier.Challenge(), rec.Challenge) || ex.Redirect != rec.Redirect:
			refused = port.ErrUnauthenticated

			return nil
		}

		sess, err = startSession(ctx, tx, rec.Account, now)

		return err
	})

	switch {
	case err != nil:
		return port.Session{}, fmt.Errorf("exchange app code: %w", err)
	case refused != nil:
		return port.Session{}, fmt.Errorf("exchange app code: %w", refused)
	default:
		return sess, nil
	}
}

// sameChallenge compares in constant time, for the reason sameHash does.
func sameChallenge(a, b port.CodeChallenge) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
