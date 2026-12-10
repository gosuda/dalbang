// Package oidc speaks OpenID Connect to the providers teams sign in with,
// over coreos/go-oidc: Discovery, the authorization code flow with PKCE
// S256, and the verification of each ID token's signature, issuer,
// audience, expiry and nonce. It decides nothing about accounts.
package oidc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"sync"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/port"
)

const (
	// requestTimeout bounds each request to a provider.
	requestTimeout = 15 * time.Second
	// discoveryTTL is how long a provider's Discovery document serves its
	// issuer's sign-ins before it is read again, so sign-in starts, which
	// need no session, do not each send the provider a request.
	discoveryTTL = 10 * time.Minute
)

// Client is port.OIDC over HTTP.
type Client struct {
	http *http.Client

	mu sync.Mutex
	// discovered holds each issuer's checked Discovery document and when
	// it was read.
	// +checklocks:mu
	discovered map[string]discovery
}

type discovery struct {
	provider *gooidc.Provider
	at       time.Time
}

var _ port.OIDC = (*Client)(nil)

// Transport returns the HTTP transport of a Client that reaches public
// addresses only, through d, and never a proxy, whose connection the
// address checks would not guard.
func Transport(d egress.Dialer) *http.Transport {
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            d.DialContext,
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    requestTimeout,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

// New returns a Client that sends every request, the key set's included,
// with base, which decides where a request may go. It follows no
// redirect, so no answer can send it past the endpoints Discovery named.
func New(base http.RoundTripper) *Client {
	return &Client{http: &http.Client{
		Transport:     base,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       requestTimeout,
	}, discovered: map[string]discovery{}}
}

// AuthURL discovers c's issuer and returns its authorization URL.
func (cl *Client) AuthURL(ctx context.Context, a port.OIDCAuthorization) (string, error) {
	ctx = gooidc.ClientContext(ctx, cl.http)

	p, err := cl.discover(ctx, a.Client.Issuer)
	if err != nil {
		return "", err
	}

	return config(p, a.Client).AuthCodeURL(a.State, gooidc.Nonce(a.Nonce), oauth2.S256ChallengeOption(a.Verifier)), nil
}

// Exchange redeems code at the token endpoint Discovery names, with the
// client's secret in HTTP Basic, and verifies the ID token it returns.
func (cl *Client) Exchange(ctx context.Context, a port.OIDCAuthorization, code string) (port.OIDCClaims, error) {
	ctx = gooidc.ClientContext(ctx, cl.http)
	c := a.Client

	p, err := cl.discover(ctx, c.Issuer)
	if err != nil {
		return port.OIDCClaims{}, err
	}

	token, err := config(p, c).Exchange(ctx, code, oauth2.VerifierOption(a.Verifier))
	if _, refused := errors.AsType[*oauth2.RetrieveError](err); refused {
		return port.OIDCClaims{}, fmt.Errorf("the provider %s refused the code: %w: %w", c.Issuer, port.ErrUnauthenticated, err)
	}

	if err != nil {
		return port.OIDCClaims{}, fmt.Errorf("redeem the code at %s: %w", c.Issuer, err)
	}

	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return port.OIDCClaims{}, fmt.Errorf("the provider %s returned no ID token: %w", c.Issuer, port.ErrUnauthenticated)
	}

	idToken, err := p.VerifierContext(ctx, &gooidc.Config{ClientID: c.ClientID}).Verify(ctx, raw)
	if err != nil {
		return port.OIDCClaims{}, fmt.Errorf("the ID token of %s: %w: %w", c.Issuer, port.ErrUnauthenticated, err)
	}

	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(a.Nonce)) != 1 {
		return port.OIDCClaims{}, fmt.Errorf("the ID token of %s names another sign-in's nonce: %w", c.Issuer, port.ErrUnauthenticated)
	}

	return claimsOf(idToken)
}

// idClaims are the claims of an ID token beyond those go-oidc reads.
// email_verified stays raw: only the JSON value true verifies the email,
// so a provider that sends the string "true" or leaves it out verifies
// none.
type idClaims struct {
	Email         string          `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
}

func claimsOf(t *gooidc.IDToken) (port.OIDCClaims, error) {
	var extra idClaims
	if err := t.Claims(&extra); err != nil {
		return port.OIDCClaims{}, fmt.Errorf("the ID token's claims: %w: %w", port.ErrUnauthenticated, err)
	}

	return port.OIDCClaims{
		Issuer:        t.Issuer,
		Subject:       t.Subject,
		Email:         extra.Email,
		EmailVerified: string(extra.EmailVerified) == "true",
	}, nil
}

// discover returns issuer's Discovery document as read within discoveryTTL,
// or reads it again. A document that fails its checks is not kept.
func (cl *Client) discover(ctx context.Context, issuer string) (*gooidc.Provider, error) {
	cl.mu.Lock()
	d, ok := cl.discovered[issuer]
	cl.mu.Unlock()

	if ok && time.Since(d.at) < discoveryTTL {
		return d.provider, nil
	}

	p, err := readDiscovery(ctx, issuer)
	if err != nil {
		return nil, err
	}

	now := time.Now()

	cl.mu.Lock()
	defer cl.mu.Unlock()

	maps.DeleteFunc(cl.discovered, func(_ string, d discovery) bool { return now.Sub(d.at) >= discoveryTTL })
	cl.discovered[issuer] = discovery{provider: p, at: now}

	return p, nil
}

// readDiscovery reads issuer's Discovery document, whose issuer must be
// issuer exactly, and refuses an endpoint that is not https.
func readDiscovery(ctx context.Context, issuer string) (*gooidc.Provider, error) {
	p, err := gooidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("discover %s: %w", issuer, err)
	}

	var keys struct {
		JWKS string `json:"jwks_uri"`
	}
	if err := p.Claims(&keys); err != nil {
		return nil, fmt.Errorf("discover %s: %w", issuer, err)
	}

	for _, endpoint := range []string{p.Endpoint().AuthURL, p.Endpoint().TokenURL, keys.JWKS} {
		if u, err := url.Parse(endpoint); err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, fmt.Errorf("discover %s: an endpoint is not an https URL: %q", issuer, endpoint)
		}
	}

	return p, nil
}

// config is the code flow of c at p: the openid and email scopes, and the
// client's secret in HTTP Basic, as OpenID Connect has it by default. A
// fixed style keeps a refused code from being sent a second time the other
// way.
func config(p *gooidc.Provider, c port.OIDCClient) *oauth2.Config {
	endpoint := p.Endpoint()
	endpoint.AuthStyle = oauth2.AuthStyleInHeader

	return &oauth2.Config{
		ClientID:     c.ClientID,
		ClientSecret: c.ClientSecret,
		Endpoint:     endpoint,
		RedirectURL:  c.RedirectURI,
		Scopes:       []string{gooidc.ScopeOpenID, "email"},
	}
}
