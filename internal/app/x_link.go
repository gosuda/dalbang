package app

import (
	"cmp"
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
func (a *agent) StartXLink(ctx context.Context, p port.Principal, bot port.BotID, ret port.XReturn) (string, error) {
	if err := errors.Join(a.xLinking(), ret.Validate()); err != nil {
		return "", fmt.Errorf("start X link: %w", err)
	}

	state, verifier := rand.Text(), rand.Text()+rand.Text()

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := holdsChannel(ctx, tx, p, bot); err != nil {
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
			RedirectURI: a.ch.XRedirectURI, Return: ret, ExpiresAt: now.Add(port.XSignInLifetime),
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

// LandXLink trades the code outside any transaction, so a slow X holds no
// storage, and at once, since X's code lapses within seconds. It finishes
// nothing: the state is no secret from whoever started the link, so only a
// finish that holds the handoff secret, from that account's session, makes
// the channel.
func (a *agent) LandXLink(ctx context.Context, state string, code port.Secret) (port.XHandoff, port.XReturn, error) {
	if err := errors.Join(a.xLinking(), checkLanding(state, code)); err != nil {
		return port.XHandoff{}, "", fmt.Errorf("land X link: %w", err)
	}

	s, verifier, err := a.takeXSignIn(ctx, state)
	if err != nil {
		return port.XHandoff{}, "", fmt.Errorf("land X link: %w", err)
	}

	var user port.XUser

	err = code.Use(func(code []byte) error {
		var err error

		user, err = a.ch.X.XLinkedUser(ctx, string(code), verifier, s.RedirectURI)

		return err
	})

	switch {
	case errors.Is(err, port.ErrForbidden), errors.Is(err, port.ErrUnavailable):
		return port.XHandoff{}, "", fmt.Errorf("land X link: %w", err)
	case err != nil:
		return port.XHandoff{}, "", fmt.Errorf("land X link: %w: %w", port.ErrUnavailable, err)
	}

	if err := (port.XChannel{UserID: user.ID, Username: user.Username}).Validate(); err != nil {
		return port.XHandoff{}, "", fmt.Errorf("land X link: X named an account in a shape it does not use: %w", port.ErrUnavailable)
	}

	secret, secretHash := newToken()

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return tx.ParkXLanding(ctx, port.XLanding{
			StateHash: s.StateHash, Account: s.Account, Bot: s.Bot, User: user, Handoff: secretHash, ExpiresAt: s.ExpiresAt,
		})
	})
	if err != nil {
		return port.XHandoff{}, "", fmt.Errorf("land X link: %w", err)
	}

	return port.XHandoff{State: state, Secret: port.NewSecret([]byte(secret))}, s.Return, nil
}

// FinishXLink makes the channel in one transaction that replaces the
// account's X channel, if it had one, with its waiting messages.
func (a *agent) FinishXLink(ctx context.Context, p port.Principal, h port.XHandoff) (port.Channel, error) {
	if err := a.xLinking(); err != nil {
		return port.Channel{}, fmt.Errorf("finish X link: %w", err)
	}

	l, err := a.takeXLanding(ctx, p, h)
	if err != nil {
		return port.Channel{}, fmt.Errorf("finish X link: %w", err)
	}

	c, err := a.linkX(ctx, l)
	if err != nil {
		return port.Channel{}, fmt.Errorf("finish X link: %w", err)
	}

	return c, nil
}

// takeXLanding takes the landing of h's state from storage, so a handoff
// finishes it at most once. A landing that p cannot finish is taken too, and
// fails as xLandingRefusal says.
func (a *agent) takeXLanding(ctx context.Context, p port.Principal, h port.XHandoff) (port.XLanding, error) {
	var l port.XLanding

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		l, err = tx.TakeXLanding(ctx, hashToken(h.State))

		return err
	})
	if err = cmp.Or(err, xLandingRefusal(l, p, h)); err != nil {
		return port.XLanding{}, err
	}

	return l, nil
}

// xLandingRefusal says why p cannot finish landing l with h, or nil. A
// landing is finished by the session of the account that started the link,
// with the handoff secret: the state alone finishes nothing, since whoever
// started the link knows it, and another account's session would bind the X
// account to a bot of the starter's. A try that fails is told not found
// before expired, so it learns nothing of the link.
func xLandingRefusal(l port.XLanding, p port.Principal, h port.XHandoff) error {
	switch {
	case l.Account != p.Account.ID:
		return fmt.Errorf("the X link is another account's: %w", port.ErrNotFound)
	case !holdsSecret(h.Secret, l.Handoff):
		return fmt.Errorf("the handoff secret is not the X link's: %w", port.ErrNotFound)
	case !time.Now().Before(l.ExpiresAt):
		return fmt.Errorf("the X link lapsed: %w", port.ErrExpired)
	default:
		return nil
	}
}

// takeXSignIn takes the sign-in of state from storage, so a redirect
// lands it at most once, and opens its verifier. One past its expiry is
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

// linkX makes the X account of landing l the X channel of l's account, on
// l's bot, in place of the one the account had. A bot that is gone or no
// longer the account's fails with ErrNotFound, an archived one with
// ErrConflict, and an X user another account linked with ErrConflict.
func (a *agent) linkX(ctx context.Context, l port.XLanding) (port.Channel, error) {
	now := time.Now()
	rec := port.ChannelRecord{Owner: l.Account, Channel: port.Channel{
		ID: port.ChannelID(rand.Text()), Bot: l.Bot, Spec: port.XChannel{UserID: l.User.ID, Username: l.User.Username}, Enabled: true, State: port.ChannelReady, CreatedAt: now, UpdatedAt: now,
	}}

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		b, err := tx.Bot(ctx, l.Bot)

		switch {
		case err != nil:
			return err
		case b.Owner != l.Account:
			return fmt.Errorf("bot %s: %w", l.Bot, port.ErrNotFound)
		case b.Status == port.BotArchived:
			return errArchived
		}

		owned, err := tx.Channels(ctx, l.Account)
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
