package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// xLinking fails with ErrUnavailable on a server that links no X accounts:
// one without an X app, a public address for the redirect, or its vault,
// whose account keys seal the verifiers.
func (a *agent) xLinking() error {
	switch {
	case a.ch.X == nil, a.ch.XRedirectURI == "":
		return fmt.Errorf("the server's operator configured no X account: %w", port.ErrUnavailable)
	case a.keys.server == nil:
		return errNoVault
	default:
		return nil
	}
}

// StartXLink keeps the sign-in's state only as its hash and its verifier
// sealed to p's vault key, so storage alone completes no link.
func (a *agent) StartXLink(ctx context.Context, p port.Principal, bot port.BotID) (string, error) {
	if err := a.xLinking(); err != nil {
		return "", fmt.Errorf("start X link: %w", err)
	}

	state, verifier := rand.Text(), rand.Text()+rand.Text()

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := changeableBot(ctx, tx, p, bot); err != nil {
			return err
		}

		key, err := a.keys.account(ctx, tx, p.Account.ID)
		if err != nil {
			return err
		}

		sealed, err := seal([]byte(verifier), key.Recipient())
		if err != nil {
			return err
		}

		now := time.Now()
		if err := tx.DropXSignIns(ctx, p.Account.ID, now); err != nil {
			return err
		}

		return tx.CreateXSignIn(ctx, port.XSignIn{
			StateHash: hashToken(state), Account: p.Account.ID, Bot: bot, Verifier: sealed,
			RedirectURI: a.ch.XRedirectURI, ExpiresAt: now.Add(port.XSignInLifetime),
		})
	})
	if err != nil {
		return "", fmt.Errorf("start X link: %w", err)
	}

	return a.ch.X.XSignInURL(state, pkceChallenge(verifier), a.ch.XRedirectURI), nil
}

// pkceChallenge is the S256 code challenge of verifier (RFC 7636, 4.2).
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))

	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// FinishXLink trades the code outside any transaction, so a slow X holds
// no storage, and makes the channel in one that replaces the account's X
// channel, if it had one, with its waiting messages.
func (a *agent) FinishXLink(ctx context.Context, state, code string) (port.Channel, error) {
	if err := a.xLinking(); err != nil {
		return port.Channel{}, fmt.Errorf("finish X link: %w", err)
	}

	s, verifier, err := a.takeXSignIn(ctx, state)
	if err != nil {
		return port.Channel{}, fmt.Errorf("finish X link: %w", err)
	}

	user, err := a.ch.X.XLinkedUser(ctx, code, verifier, s.RedirectURI)

	switch {
	case errors.Is(err, port.ErrForbidden), errors.Is(err, port.ErrUnavailable):
		return port.Channel{}, fmt.Errorf("finish X link: %w", err)
	case err != nil:
		return port.Channel{}, fmt.Errorf("finish X link: %w: %w", port.ErrUnavailable, err)
	}

	spec := port.XChannel{UserID: user.ID, Username: user.Username}
	if err := spec.Validate(); err != nil {
		return port.Channel{}, fmt.Errorf("finish X link: X named an account in a shape it does not use: %w", port.ErrUnavailable)
	}

	c, err := a.linkX(ctx, s, spec)
	if err != nil {
		return port.Channel{}, fmt.Errorf("finish X link: %w", err)
	}

	return c, nil
}

// takeXSignIn takes the sign-in of state from storage, so a redirect
// completes it at most once, and opens its verifier. One past its expiry is
// taken too, and fails with ErrExpired.
func (a *agent) takeXSignIn(ctx context.Context, state string) (port.XSignIn, string, error) {
	var (
		s        port.XSignIn
		verifier string
		expired  bool
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		s, err = tx.TakeXSignIn(ctx, hashToken(state))
		if err != nil || !time.Now().Before(s.ExpiresAt) {
			expired = err == nil

			return err
		}

		key, err := a.keys.account(ctx, tx, s.Account)
		if err != nil {
			return err
		}

		plain, err := open(s.Verifier, key)
		verifier = string(plain)
		clear(plain)

		return err
	})

	switch {
	case err != nil:
		return port.XSignIn{}, "", err
	case expired:
		return port.XSignIn{}, "", fmt.Errorf("the X link lapsed: %w", port.ErrExpired)
	default:
		return s, verifier, nil
	}
}

// linkX makes spec the X channel of s's account, on s's bot, in place of
// the one the account had. A bot that is gone or no longer the account's
// fails with ErrNotFound, an archived one with ErrConflict, and an X user
// another account linked with ErrConflict.
func (a *agent) linkX(ctx context.Context, s port.XSignIn, spec port.XChannel) (port.Channel, error) {
	now := time.Now()
	rec := port.ChannelRecord{Owner: s.Account, Channel: port.Channel{
		ID: port.ChannelID(rand.Text()), Bot: s.Bot, Spec: spec, Enabled: true, State: port.ChannelReady, CreatedAt: now, UpdatedAt: now,
	}}

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		b, err := tx.Bot(ctx, s.Bot)

		switch {
		case err != nil:
			return err
		case b.Owner != s.Account:
			return fmt.Errorf("bot %s: %w", s.Bot, port.ErrNotFound)
		case b.Status == port.BotArchived:
			return errArchived
		}

		owned, err := tx.Channels(ctx, s.Account)
		if err != nil {
			return err
		}

		for _, old := range owned {
			if old.Channel.Spec.Kind() != port.ChannelX {
				continue
			}

			if err := tx.DeleteChannel(ctx, old.Channel.ID); err != nil {
				return err
			}
		}

		return tx.CreateChannel(ctx, rec)
	})

	return rec.Channel, err
}
