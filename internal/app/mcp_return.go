package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"filippo.io/age"

	"gosuda.org/dalbang/internal/port"
)

// The return of an OAuth sign-in has two steps, each a one-time take from
// storage: the redirect lands the sign-in and parks its code, and the
// owner's client finishes the landing with its handoff.

// LandMCPSignIn lands the sign-in whose state parameter is state, the one
// time its redirect can: it takes the sign-in from storage and parks code,
// sealed to its owner's vault key, with the hash of a new handoff secret.
// The redirect carries no session, and the state is no secret from whoever
// started the sign-in, so this finishes nothing: only a finish that holds
// the secret, from the owner's session, exchanges the parked code. A
// sign-in past its expiry is taken too, parks nothing and fails with
// ErrExpired.
func (a *agent) LandMCPSignIn(ctx context.Context, state string, code port.Secret) (port.MCPHandoff, port.MCPReturn, error) {
	if err := errors.Join(a.serving(), checkLanding(state, code)); err != nil {
		return port.MCPHandoff{}, "", fmt.Errorf("land MCP sign-in: %w", err)
	}

	secret, secretHash := newToken()

	var ret port.MCPReturn

	// refused is why a sign-in that was taken parks nothing; the take
	// stands.
	var refused error

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		s, err := tx.TakeMCPSignIn(ctx, hashToken(state))
		if err != nil {
			return err
		}

		ret = s.Return

		var rec port.MCPServerRecord

		if rec, err = tx.MCPServer(ctx, s.Server); err != nil {
			return err
		}

		if refused = landingRefusal(rec, s); refused == nil {
			key, err := a.keys.account(ctx, tx, rec.Owner)
			if err != nil {
				return err
			}

			l, err := parked(s, code, secretHash, key)
			if err != nil {
				return err
			}

			return tx.ParkMCPLanding(ctx, l)
		}

		return nil
	})
	if err = cmp.Or(err, refused); err != nil {
		return port.MCPHandoff{}, "", fmt.Errorf("land MCP sign-in: %w", err)
	}

	return port.MCPHandoff{State: state, Secret: port.NewSecret([]byte(secret))}, ret, nil
}

// landingRefusal says why the redirect of sign-in s to rec's server parks
// nothing, or nil.
func landingRefusal(rec port.MCPServerRecord, s port.MCPSignIn) error {
	switch {
	case !time.Now().Before(s.ExpiresAt):
		return fmt.Errorf("the sign-in lapsed: %w", port.ErrExpired)
	case rec.OAuth == nil:
		return fmt.Errorf("the server's sign-in was dropped: %w", port.ErrNotFound)
	default:
		return nil
	}
}

// parked is the landing of sign-in s: s's verifier, the code sealed to key
// and the hash of the handoff secret. The sign-in's expiry stays, so landing
// does not extend it.
func parked(s port.MCPSignIn, code port.Secret, handoff port.TokenHash, key *age.HybridIdentity) (port.MCPLanding, error) {
	l := port.MCPLanding{
		StateHash: s.StateHash, Server: s.Server, Verifier: s.Verifier, RedirectURI: s.RedirectURI,
		Handoff: handoff, ExpiresAt: s.ExpiresAt,
	}

	err := code.Use(func(v []byte) error {
		var err error

		l.Code, err = seal(v, key.Recipient())

		return err
	})

	return l, err
}

// checkLanding refuses a redirect that brings no state, or a code that is
// empty or too long to park, before any transaction: no sign-in's redirect
// is one.
func checkLanding(state string, code port.Secret) error {
	var codeBytes int

	_ = code.Use(func(v []byte) error {
		codeBytes = len(v)

		return nil
	})

	switch {
	case state == "":
		return &port.InvalidError{Field: "state", Reason: "must be the state of a sign-in"}
	case codeBytes == 0 || codeBytes > maxCodeBytes:
		return &port.InvalidError{Field: "code", Reason: fmt.Sprintf("must be 1 to %d bytes", maxCodeBytes)}
	default:
		return nil
	}
}

// FinishMCPSignIn completes p's landed sign-in with h: it exchanges the
// parked code for tokens at the authorization server the sign-in's client
// was registered with, seals them and connects the server.
func (a *agent) FinishMCPSignIn(ctx context.Context, p port.Principal, h port.MCPHandoff) (port.MCPServer, error) {
	if err := a.serving(); err != nil {
		return port.MCPServer{}, fmt.Errorf("finish MCP sign-in: %w", err)
	}

	in, err := a.takeLanding(ctx, p, h)
	if err != nil {
		return port.MCPServer{}, fmt.Errorf("finish MCP sign-in: %w", err)
	}

	tokens, err := a.exchange(ctx, in)
	if err == nil {
		err = a.storeTokens(ctx, in.rec, tokens)
	}

	if err != nil {
		return port.MCPServer{}, fmt.Errorf("finish MCP sign-in: %w", err)
	}

	conn, err := a.connect(ctx, in.rec, port.MCPReturnWeb)

	return conn.Server, err
}

// signIn is a landed sign-in taken from storage, opened, with its server.
type signIn struct {
	rec  port.MCPServerRecord
	req  port.MCPAuthorization
	code port.Secret
}

// takeLanding takes the landing of h's state from storage, so a handoff
// finishes it at most once, and opens it. A landing that p cannot finish is
// taken too, and fails as refusal says.
func (a *agent) takeLanding(ctx context.Context, p port.Principal, h port.MCPHandoff) (signIn, error) {
	var in signIn

	// refused is why a landing that was taken cannot be finished; the take
	// stands.
	var refused error

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		l, err := tx.TakeMCPLanding(ctx, hashToken(h.State))
		if err != nil {
			return err
		}

		if in.rec, err = tx.MCPServer(ctx, l.Server); err != nil {
			return err
		}

		if refused = refusal(in.rec, l, p, h); refused != nil {
			return nil
		}

		key, err := a.keys.account(ctx, tx, in.rec.Owner)
		if err != nil {
			return err
		}

		verifier, err := open(l.Verifier, key)
		if err != nil {
			return err
		}
		defer clear(verifier)

		code, err := open(l.Code, key)
		if err != nil {
			return err
		}
		defer clear(code)

		in.code = port.NewSecret(code)
		in.req = port.MCPAuthorization{State: h.State, Verifier: string(verifier), RedirectURI: l.RedirectURI}
		in.req.Client, err = openClient(in.rec.OAuth, key)

		return err
	})
	if err = cmp.Or(err, refused); err != nil {
		return signIn{}, err
	}

	return in, nil
}

// refusal says why p cannot finish landing l of rec's server with h, or nil.
// A landing is finished by the owner's session with the handoff secret: the
// state alone finishes nothing, since whoever started the sign-in knows it,
// and another account's session would bind its authorization to the owner's
// server. A try that fails any of these spends the landing, so the code it
// holds completes nothing later, and is told not found before expired, so it
// learns nothing of the sign-in.
func refusal(rec port.MCPServerRecord, l port.MCPLanding, p port.Principal, h port.MCPHandoff) error {
	switch {
	case rec.Owner != p.Account.ID:
		return fmt.Errorf("the sign-in is another account's: %w", port.ErrNotFound)
	case !holdsSecret(h.Secret, l.Handoff):
		return fmt.Errorf("the handoff secret is not the sign-in's: %w", port.ErrNotFound)
	case !time.Now().Before(l.ExpiresAt):
		return fmt.Errorf("the sign-in lapsed: %w", port.ErrExpired)
	case rec.OAuth == nil:
		return fmt.Errorf("the server's sign-in was dropped: %w", port.ErrNotFound)
	default:
		return nil
	}
}

// holdsSecret reports whether secret is the one whose hash is want, in time
// that does not depend on where they differ.
func holdsSecret(secret port.Secret, want port.TokenHash) bool {
	var held bool

	_ = secret.Use(func(v []byte) error {
		held = sameHash(hashToken(string(v)), want)

		return nil
	})

	return held
}

// exchange trades the parked code of in for tokens at the authorization
// server of in's server, which must be the one its client was registered
// with. A code the authorization server refuses, or tokens too short to
// mask, fail with ErrForbidden.
func (a *agent) exchange(ctx context.Context, in signIn) (port.MCPTokens, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	as, err := a.mcp.OAuth.DiscoverMCPAuth(ctx, in.rec.Server.Transport.URL)
	if err != nil {
		return port.MCPTokens{}, fmt.Errorf("%w: %w", port.ErrUnavailable, err)
	}

	if as.Issuer != in.rec.OAuth.Issuer {
		return port.MCPTokens{}, fmt.Errorf("the server's authorization server changed to %s: %w", as.Issuer, port.ErrForbidden)
	}

	in.req.AuthServer = as

	var tokens port.MCPTokens

	err = in.code.Use(func(code []byte) error {
		var err error

		tokens, err = a.mcp.OAuth.ExchangeMCPCode(ctx, in.req, string(code))

		return err
	})

	if err == nil {
		err = issuedMaskable(tokens)
	}

	switch {
	case errors.Is(err, port.ErrMCPGrantRefused), errors.Is(err, errUnmaskable):
		return port.MCPTokens{}, fmt.Errorf("%w: %w", port.ErrForbidden, err)
	case err != nil:
		return port.MCPTokens{}, fmt.Errorf("%w: %w", port.ErrUnavailable, err)
	default:
		return tokens, nil
	}
}
