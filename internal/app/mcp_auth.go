package app

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"filippo.io/age"
	"golang.org/x/sync/semaphore"

	"gosuda.org/dalbang/internal/port"
)

// mcpLink is the agent's MCP: the client, and a slot per server that
// refreshes its tokens one at a time, since a refresh token rotates.
type mcpLink struct {
	MCP

	mu sync.Mutex
	// +checklocks:mu
	refreshing map[port.MCPServerID]*semaphore.Weighted
	// waiting holds the questions MCP servers asked that wait for answers.
	// +checklocks:mu
	waiting map[port.MCPElicitationID]*waitingQuestion
}

// refreshSlot returns the slot of server id, which one refresh holds at a
// time.
func (l *mcpLink) refreshSlot(id port.MCPServerID) *semaphore.Weighted {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.refreshing == nil {
		l.refreshing = map[port.MCPServerID]*semaphore.Weighted{}
	}

	slot, ok := l.refreshing[id]
	if !ok {
		slot = semaphore.NewWeighted(1)
		l.refreshing[id] = slot
	}

	return slot
}

// FinishMCPSignIn completes p's sign-in whose state parameter is state: it
// exchanges code for tokens at the authorization server the sign-in's
// client was registered with, seals them and connects the server.
func (a *agent) FinishMCPSignIn(ctx context.Context, p port.Principal, state, code string) (port.MCPServer, error) {
	if err := a.serving(); err != nil {
		return port.MCPServer{}, fmt.Errorf("finish MCP sign-in: %w", err)
	}

	in, err := a.takeSignIn(ctx, p, state)
	if err != nil {
		return port.MCPServer{}, fmt.Errorf("finish MCP sign-in: %w", err)
	}

	tokens, err := a.exchange(ctx, in, code)
	if err == nil {
		err = a.storeTokens(ctx, in.rec, tokens)
	}

	if err != nil {
		return port.MCPServer{}, fmt.Errorf("finish MCP sign-in: %w", err)
	}

	conn, err := a.connect(ctx, in.rec)

	return conn.Server, err
}

// signIn is a sign-in taken from storage, opened, with its server.
type signIn struct {
	rec port.MCPServerRecord
	req port.MCPAuthorization
}

// takeSignIn takes p's sign-in of state from storage, so a redirect
// completes it at most once, and opens it. One past its expiry, or of a
// server that is not p's, is taken too, and fails as refusal says.
func (a *agent) takeSignIn(ctx context.Context, p port.Principal, state string) (signIn, error) {
	var in signIn

	// refused is why a sign-in that was taken cannot complete; the take
	// stands.
	var refused error

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		s, err := tx.TakeMCPSignIn(ctx, hashToken(state))
		if err != nil {
			return err
		}

		if in.rec, err = tx.MCPServer(ctx, s.Server); err != nil {
			return err
		}

		if refused = refusal(in.rec, s, p); refused != nil {
			return nil
		}

		if in.rec.OAuth == nil {
			return fmt.Errorf("the server's sign-in was dropped: %w", port.ErrNotFound)
		}

		key, err := a.keys.account(ctx, tx, in.rec.Owner)
		if err != nil {
			return err
		}

		verifier, err := open(s.Verifier, key)
		if err != nil {
			return err
		}
		defer clear(verifier)

		in.req = port.MCPAuthorization{State: state, Verifier: string(verifier), RedirectURI: s.RedirectURI}
		in.req.Client, err = openClient(in.rec.OAuth, key)

		return err
	})
	if err = cmp.Or(err, refused); err != nil {
		return signIn{}, err
	}

	return in, nil
}

// refusal says why p cannot complete sign-in s to rec's server, or nil.
// Whoever opens a sign-in URL brings its code back, so only the owner's
// session completes it: another account's would bind its authorization to
// the owner's server. That try spends the sign-in, so the code its browser
// holds completes nothing later, even when passed on to the owner, and it
// is told not found before expired, so it learns nothing of the sign-in.
func refusal(rec port.MCPServerRecord, s port.MCPSignIn, p port.Principal) error {
	switch {
	case rec.Owner != p.Account.ID:
		return fmt.Errorf("the sign-in is another account's: %w", port.ErrNotFound)
	case !time.Now().Before(s.ExpiresAt):
		return fmt.Errorf("the sign-in lapsed: %w", port.ErrExpired)
	default:
		return nil
	}
}

// exchange trades code for tokens at the authorization server of in's
// server, which must be the one its client was registered with. A code the
// authorization server refuses fails with ErrForbidden.
func (a *agent) exchange(ctx context.Context, in signIn, code string) (port.MCPTokens, error) {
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

	tokens, err := a.mcp.OAuth.ExchangeMCPCode(ctx, in.req, code)

	switch {
	case errors.Is(err, port.ErrMCPGrantRefused):
		return port.MCPTokens{}, fmt.Errorf("%w: %w", port.ErrForbidden, err)
	case err != nil:
		return port.MCPTokens{}, fmt.Errorf("%w: %w", port.ErrUnavailable, err)
	default:
		return tokens, nil
	}
}

// startSignIn registers a client with the authorization server of rec's
// server when it has none there, and starts a sign-in: the server waits in
// MCPNeedsSignIn, and the connection carries the URL its owner opens.
func (a *agent) startSignIn(ctx context.Context, rec port.MCPServerRecord) (port.MCPConnection, error) {
	if a.mcp.RedirectURI == "" {
		server, err := a.record(ctx, rec, mcpOutcome{state: port.MCPFailed, problem: "This server has no public address for the sign-in to return to; the operator sets listen.public_origin."})

		return port.MCPConnection{Server: server}, err
	}

	signInURL, err := a.signInURL(ctx, rec)
	if err != nil {
		server, recErr := a.record(ctx, rec, mcpOutcome{state: port.MCPFailed, problem: a.problem(ctx, rec.Owner, err)})

		return port.MCPConnection{Server: server}, recErr
	}

	server, err := a.record(ctx, rec, mcpOutcome{state: port.MCPNeedsSignIn})

	return port.MCPConnection{Server: server, SignInURL: signInURL}, err
}

// signInURL stores a new sign-in to rec's server, with a client registered
// first when the server has none at its authorization server, and returns
// the URL of its authorization request.
func (a *agent) signInURL(ctx context.Context, rec port.MCPServerRecord) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	as, err := a.mcp.OAuth.DiscoverMCPAuth(ctx, rec.Server.Transport.URL)
	if err != nil {
		return "", err
	}

	// The grant as stored: a refresh refused on the way here dropped it.
	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		stored, err := tx.MCPServer(ctx, rec.Server.ID)
		rec.OAuth = stored.OAuth

		return err
	})
	if err != nil {
		return "", err
	}

	grant, client, err := a.clientAt(ctx, rec, as)
	if err != nil {
		return "", err
	}

	req := port.MCPAuthorization{
		AuthServer:  as,
		Client:      client,
		State:       rand.Text(),
		Verifier:    rand.Text() + rand.Text(),
		RedirectURI: a.mcp.RedirectURI,
		Scopes:      rec.Server.Auth.Scopes,
	}
	if len(req.Scopes) == 0 {
		req.Scopes = as.Scopes
	}

	if err := a.storeSignIn(ctx, rec, grant, req); err != nil {
		return "", err
	}

	return a.mcp.OAuth.MCPSignInURL(req), nil
}

// storeSignIn stores grant as rec's server's and the sign-in req, its
// state only as a hash and its verifier sealed.
func (a *agent) storeSignIn(ctx context.Context, rec port.MCPServerRecord, grant *port.MCPOAuthGrant, req port.MCPAuthorization) error {
	return a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		stored, err := tx.MCPServer(ctx, rec.Server.ID)
		if err != nil {
			return err
		}

		if !sameReach(stored.Server, inputOf(rec.Server)) {
			return fmt.Errorf("the server changed during the connection: %w", port.ErrConflict)
		}

		key, err := a.keys.account(ctx, tx, rec.Owner)
		if err != nil {
			return err
		}

		verifier, err := seal([]byte(req.Verifier), key.Recipient())
		if err != nil {
			return err
		}

		if err := a.retireGrant(ctx, tx, stored, grant); err != nil {
			return err
		}

		stored.OAuth = grant
		if err := tx.UpdateMCPServer(ctx, stored); err != nil {
			return err
		}

		return tx.CreateMCPSignIn(ctx, port.MCPSignIn{
			StateHash: hashToken(req.State), Server: rec.Server.ID, Verifier: verifier,
			RedirectURI: req.RedirectURI, ExpiresAt: time.Now().Add(signInLifetime),
		})
	})
}

// clientAt returns the grant rec's server signs in with at as, and its
// client: the stored one when it was registered with as for the server's
// redirect URI, or a new one registered by dynamic client registration,
// whose grant holds no tokens. A client registered before the operator moved
// the server's public origin would have every sign-in refused.
func (a *agent) clientAt(ctx context.Context, rec port.MCPServerRecord, as port.MCPAuthServer) (*port.MCPOAuthGrant, port.MCPOAuthClient, error) {
	key, err := a.ownerKey(ctx, rec.Owner)
	if err != nil {
		return nil, port.MCPOAuthClient{}, err
	}

	if g := rec.OAuth; g != nil && g.Issuer == as.Issuer && g.RedirectURI == a.mcp.RedirectURI {
		client, err := openClient(g, key)

		return g, client, err
	}

	client, err := a.mcp.OAuth.RegisterMCPClient(ctx, as, a.mcp.RedirectURI)
	if err != nil {
		return nil, port.MCPOAuthClient{}, err
	}

	grant := &port.MCPOAuthGrant{Issuer: as.Issuer, ClientID: client.ID, RedirectURI: a.mcp.RedirectURI}

	err = client.Secret.Use(func(v []byte) error {
		if len(v) == 0 {
			return nil
		}

		var err error

		grant.ClientSecret, err = seal(v, key.Recipient())

		return err
	})

	return grant, client, err
}

func (a *agent) ownerKey(ctx context.Context, owner port.AccountID) (*age.HybridIdentity, error) {
	var key *age.HybridIdentity

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		key, err = a.keys.account(ctx, tx, owner)

		return err
	})

	return key, err
}

// withAccess runs use with an access token of rec's OAuth server, fresh or
// refreshed once the server refused it.
func (a *agent) withAccess(ctx context.Context, rec port.MCPServerRecord, e port.MCPEndpoint, use func(ctx context.Context, e port.MCPEndpoint) error) error {
	g, err := a.grantOf(ctx, rec)
	if err != nil {
		return err
	}

	tokens := g.tokens
	if !tokens.Expiry.IsZero() && time.Until(tokens.Expiry) < refreshAhead {
		if tokens, err = a.refresh(ctx, rec, tokens.Access); err != nil {
			return err
		}
	}

	e.AccessToken = tokens.Access

	err = use(ctx, e)
	if !errors.Is(err, port.ErrMCPUnauthorized) {
		return err
	}

	if tokens, err = a.refresh(ctx, rec, tokens.Access); err != nil {
		return err
	}

	e.AccessToken = tokens.Access

	if err = use(ctx, e); errors.Is(err, port.ErrMCPUnauthorized) {
		return errors.Join(a.dropGrant(ctx, rec), errSignInNeeded)
	}

	return err
}

// openedGrant is a server as stored, with its grant opened.
type openedGrant struct {
	rec    port.MCPServerRecord
	client port.MCPOAuthClient
	tokens port.MCPTokens
}

// grantOf returns rec's server as stored, with its grant opened. A server
// whose grant holds no tokens, or whose settings changed since rec, fails
// with errSignInNeeded.
func (a *agent) grantOf(ctx context.Context, rec port.MCPServerRecord) (openedGrant, error) {
	var g openedGrant

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if g.rec, err = tx.MCPServer(ctx, rec.Server.ID); err != nil {
			return err
		}

		if g.rec.OAuth == nil || len(g.rec.OAuth.Tokens) == 0 || !sameReach(g.rec.Server, inputOf(rec.Server)) {
			return errSignInNeeded
		}

		key, err := a.keys.account(ctx, tx, g.rec.Owner)
		if err != nil {
			return err
		}

		if g.tokens, err = openTokens(g.rec.OAuth.Tokens, key); err != nil {
			return err
		}

		g.client, err = openClient(g.rec.OAuth, key)

		return err
	})

	return g, err
}

// refresh returns working tokens of rec's server in place of those whose
// access token is stale: the tokens another refresh stored since, or new
// ones the refresh token buys. Refreshes of one server run one at a time,
// each from the grant as stored, so a refresh token that rotates is used
// once. A grant without a refresh token is dropped and fails with
// errSignInNeeded.
func (a *agent) refresh(ctx context.Context, rec port.MCPServerRecord, stale port.Secret) (port.MCPTokens, error) {
	slot := a.mcp.refreshSlot(rec.Server.ID)
	if err := slot.Acquire(ctx, 1); err != nil {
		return port.MCPTokens{}, err
	}
	defer slot.Release(1)

	g, err := a.grantOf(ctx, rec)

	switch {
	case err != nil:
		return port.MCPTokens{}, err
	case !g.tokens.Access.Equal(stale):
		return g.tokens, nil
	case g.tokens.Refresh.IsZero():
		return port.MCPTokens{}, errors.Join(a.dropGrant(ctx, g.rec), errSignInNeeded)
	}

	tokens, err := a.renew(ctx, g)
	if err != nil {
		return port.MCPTokens{}, err
	}

	return tokens, a.storeTokens(ctx, g.rec, tokens)
}

// renew buys new tokens with g's refresh token. A refresh token the
// authorization server refuses, or one of a server whose authorization
// server changed, drops the grant and fails with errSignInNeeded; a refresh
// that fails otherwise keeps it.
func (a *agent) renew(ctx context.Context, g openedGrant) (port.MCPTokens, error) {
	as, err := a.mcp.OAuth.DiscoverMCPAuth(ctx, g.rec.Server.Transport.URL)
	if err == nil && as.Issuer != g.rec.OAuth.Issuer {
		err = fmt.Errorf("%w: the server's authorization server changed to %s", port.ErrMCPGrantRefused, as.Issuer)
	}

	var tokens port.MCPTokens
	if err == nil {
		tokens, err = a.mcp.OAuth.RefreshMCPTokens(ctx, as, g.client, g.tokens.Refresh)
	}

	switch {
	case errors.Is(err, port.ErrMCPGrantRefused):
		return port.MCPTokens{}, errors.Join(a.dropGrant(ctx, g.rec), errSignInNeeded)
	case err != nil:
		return port.MCPTokens{}, fmt.Errorf("refresh the access token: %w", err)
	default:
		return tokens, nil
	}
}

// storeTokens seals tokens into the grant of rec's server, which must
// still be the grant of rec's client with rec's settings: a server changed
// since fails with ErrNotFound.
func (a *agent) storeTokens(ctx context.Context, rec port.MCPServerRecord, tokens port.MCPTokens) error {
	return a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		stored, err := tx.MCPServer(ctx, rec.Server.ID)
		if err != nil {
			return err
		}

		if stored.OAuth == nil || stored.OAuth.ClientID != rec.OAuth.ClientID || !sameReach(stored.Server, inputOf(rec.Server)) {
			return fmt.Errorf("the server changed meanwhile: %w", port.ErrNotFound)
		}

		key, err := a.keys.account(ctx, tx, stored.Owner)
		if err != nil {
			return err
		}

		next := *stored.OAuth
		if next.Tokens, err = sealTokens(tokens, key); err != nil {
			return err
		}

		if err := a.retireGrant(ctx, tx, stored, &next); err != nil {
			return err
		}

		stored.OAuth = &next

		return tx.UpdateMCPServer(ctx, stored)
	})
}

// dropGrant drops the grant of rec's server, client and tokens, so its next
// sign-in registers a new client, and leaves it in MCPNeedsSignIn.
func (a *agent) dropGrant(ctx context.Context, rec port.MCPServerRecord) error {
	return a.repo.Tx(context.WithoutCancel(ctx), func(ctx context.Context, tx port.RepoTx) error {
		stored, err := tx.MCPServer(ctx, rec.Server.ID)
		if err != nil || !sameReach(stored.Server, inputOf(rec.Server)) {
			return err
		}

		if err := a.retireGrant(ctx, tx, stored, nil); err != nil {
			return err
		}

		stored.OAuth = nil
		stored.Server.State, stored.Server.Problem, stored.Server.UpdatedAt = port.MCPNeedsSignIn, "", time.Now()

		return tx.UpdateMCPServer(ctx, stored)
	})
}

// retireGrant keeps the secrets that the grant of rec's server holds and
// next, the grant that replaces it or nil when it is dropped, does not,
// among the owner's retired vault values, for the scrubber alone: a call in
// flight, or the server that issued them, may still send them back
// (Invariant 1).
func (a *agent) retireGrant(ctx context.Context, tx port.RepoTx, rec port.MCPServerRecord, next *port.MCPOAuthGrant) error {
	g := leftBehind(rec.OAuth, next)
	if g == nil {
		return nil
	}

	key, err := a.keys.account(ctx, tx, rec.Owner)
	if err != nil {
		return err
	}

	secrets, err := grantSecrets(g, key)
	if err != nil {
		return err
	}

	values := port.VaultValues{}

	for i, s := range secrets {
		if !s.IsZero() {
			values[port.VaultField(strconv.Itoa(i))] = s
		}
	}

	if len(values) == 0 {
		return nil
	}

	sealed, err := sealValues(values, key)
	if err != nil {
		return err
	}

	return tx.RetireVaultValues(ctx, rec.Owner, sealed)
}

// leftBehind returns what of old next does not keep: nothing, its tokens
// alone when next keeps its client, or all of it.
func leftBehind(old, next *port.MCPOAuthGrant) *port.MCPOAuthGrant {
	switch {
	case old == nil || next == nil || next.ClientID != old.ClientID:
		return old
	case bytes.Equal(next.Tokens, old.Tokens):
		return nil
	default:
		return &port.MCPOAuthGrant{Tokens: old.Tokens}
	}
}

// sealedTokens is the encoding of MCPTokens sealed in a grant.
type sealedTokens struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh,omitempty"`
	Expiry  time.Time `json:"expiry,omitzero"`
}

func sealTokens(t port.MCPTokens, key *age.HybridIdentity) (port.Sealed, error) {
	var plain sealedTokens

	plain.Expiry = t.Expiry
	_ = t.Access.Use(func(v []byte) error { plain.Access = string(v); return nil })
	_ = t.Refresh.Use(func(v []byte) error { plain.Refresh = string(v); return nil })

	b, err := json.Marshal(plain)
	if err != nil {
		return nil, err
	}
	defer clear(b)

	return seal(b, key.Recipient())
}

func openTokens(s port.Sealed, key *age.HybridIdentity) (port.MCPTokens, error) {
	b, err := open(s, key)
	if err != nil {
		return port.MCPTokens{}, err
	}
	defer clear(b)

	var plain sealedTokens
	if err := json.Unmarshal(b, &plain); err != nil {
		return port.MCPTokens{}, fmt.Errorf("the sealed tokens: %w", err)
	}

	return port.MCPTokens{Access: port.NewSecret([]byte(plain.Access)), Refresh: port.NewSecret([]byte(plain.Refresh)), Expiry: plain.Expiry}, nil
}

// openClient returns the client of g, its secret opened.
func openClient(g *port.MCPOAuthGrant, key *age.HybridIdentity) (port.MCPOAuthClient, error) {
	client := port.MCPOAuthClient{ID: g.ClientID}
	if len(g.ClientSecret) == 0 {
		return client, nil
	}

	secret, err := open(g.ClientSecret, key)
	if err != nil {
		return port.MCPOAuthClient{}, err
	}
	defer clear(secret)

	client.Secret = port.NewSecret(secret)

	return client, nil
}

// grantSecrets returns the secrets g holds: its client secret and tokens.
func grantSecrets(g *port.MCPOAuthGrant, key *age.HybridIdentity) ([]port.Secret, error) {
	if g == nil {
		return nil, nil
	}

	client, err := openClient(g, key)
	if err != nil || len(g.Tokens) == 0 {
		return []port.Secret{client.Secret}, err
	}

	tokens, err := openTokens(g.Tokens, key)

	return []port.Secret{client.Secret, tokens.Access, tokens.Refresh}, err
}
