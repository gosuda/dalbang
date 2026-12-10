package oidc_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/out/oidc"
	"gosuda.org/dalbang/internal/port"
)

// provider is an OpenID Connect provider in the test's process. It serves
// Discovery, a JWKS and a token endpoint over TLS, and signs its ID tokens
// with RS256 by the standard library alone, so the adapter's verification
// is checked against a signer that shares no code with it.
type provider struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	issuer string
	// discovery overrides the Discovery document's fields.
	discovery map[string]string

	mu sync.Mutex
	// +checklocks:mu
	grants map[string]grant
	// +checklocks:mu
	token map[string]any
	// forged, when set, is the next ID token as it is, in place of token
	// signed.
	// +checklocks:mu
	forged string
}

// grant is a code the provider issued, with the PKCE challenge of its
// authorization request.
type grant struct {
	challenge, clientID, secret string
}

func newProvider(t *testing.T) *provider {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	p := &provider{key: key, grants: map[string]grant{}, discovery: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.serveDiscovery)
	mux.HandleFunc("GET /jwks", p.serveKeys)
	mux.HandleFunc("POST /token", p.serveToken)
	p.srv = httptest.NewTLSServer(mux)
	t.Cleanup(p.srv.Close)
	p.issuer = p.srv.URL

	return p
}

func (p *provider) serveDiscovery(w http.ResponseWriter, _ *http.Request) {
	doc := map[string]any{
		"issuer":                                p.issuer,
		"authorization_endpoint":                p.issuer + "/authorize",
		"token_endpoint":                        p.issuer + "/token",
		"jwks_uri":                              p.issuer + "/jwks",
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
	}
	for k, v := range p.discovery {
		doc[k] = v
	}

	writeJSON(w, doc)
}

func (p *provider) serveKeys(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256",
		"n": b64(p.key.N.Bytes()), "e": b64(big.NewInt(int64(p.key.E)).Bytes()),
	}}})
}

// serveToken redeems a code once, for the client it was issued to, with
// the verifier of its challenge, as RFC 7636 has it.
func (p *provider) serveToken(w http.ResponseWriter, r *http.Request) {
	id, secret, _ := r.BasicAuth()
	code := r.PostFormValue("code")
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))

	p.mu.Lock()
	g, ok := p.grants[code]
	delete(p.grants, code)
	claims, forged := p.token, p.forged
	p.forged = ""
	p.mu.Unlock()

	if !ok || g.clientID != id || g.secret != secret || g.challenge != b64(sum[:]) || r.PostFormValue("grant_type") != "authorization_code" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))

		return
	}

	idToken := forged
	if idToken == "" {
		idToken = sign(p.key, claims)
	}

	writeJSON(w, map[string]any{"access_token": rand.Text(), "token_type": "Bearer", "id_token": idToken})
}

// authorize stands in for the person signing in at authURL: it issues a
// code for the request's client and challenge, and makes claims the next
// ID token's.
func (p *provider) authorize(t *testing.T, authURL, secret string, claims map[string]any) string {
	t.Helper()

	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}

	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" || !strings.Contains(q.Get("scope"), "openid") {
		t.Fatalf("the authorization request %s is not a code flow with PKCE S256 and the openid scope", authURL)
	}

	code := rand.Text()

	p.mu.Lock()
	defer p.mu.Unlock()

	p.grants[code] = grant{challenge: q.Get("code_challenge"), clientID: q.Get("client_id"), secret: secret}
	p.token = claims

	return code
}

func sign(key *rsa.PrivateKey, claims map[string]any) string {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	body, _ := json.Marshal(claims)
	signing := b64(header) + "." + b64(body)
	sum := sha256.Sum256([]byte(signing))

	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		panic(err)
	}

	return signing + "." + b64(sig)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// signIn is one sign-in at p, whose ID token says claims and nonceInToken
// where the client sent and expects nonceSent.
type signIn struct {
	p            *provider
	c            *oidc.Client
	client       port.OIDCClient
	claims       map[string]any
	nonceSent    string
	nonceInToken string
}

func run(t *testing.T, s signIn) (port.OIDCClaims, error) {
	t.Helper()

	p, c, client := s.p, s.c, s.client
	verifier := rand.Text() + rand.Text()

	authURL, err := c.AuthURL(t.Context(), port.OIDCAuthorization{Client: client, State: rand.Text(), Nonce: s.nonceSent, Verifier: verifier})
	if err != nil {
		t.Fatal(err)
	}

	if got := mustQuery(t, authURL).Get("nonce"); got != s.nonceSent {
		t.Fatalf("the authorization request carries nonce %q, want %q", got, s.nonceSent)
	}

	claims := map[string]any{"nonce": s.nonceInToken}
	maps.Copy(claims, s.claims)

	code := p.authorize(t, authURL, client.ClientSecret, claims)

	return c.Exchange(t.Context(), port.OIDCAuthorization{Client: client, Nonce: s.nonceSent, Verifier: verifier}, code)
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()

	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}

	return u.Query()
}

func TestExchange_verifiesTheIDToken(t *testing.T) {
	p := newProvider(t)
	c := oidc.New(p.srv.Client().Transport)
	client := port.OIDCClient{Issuer: p.issuer, ClientID: "dalbang", ClientSecret: rand.Text(), RedirectURI: "https://dalbang.example/v1/sso/callback"}
	now := time.Now()

	good := func() map[string]any {
		return map[string]any{
			"iss": p.issuer, "sub": "subject-1", "aud": "dalbang", "exp": now.Add(time.Hour).Unix(), "iat": now.Unix(),
			"email": "bo@example.com", "email_verified": true,
		}
	}
	with := func(k string, v any) map[string]any { m := good(); m[k] = v; return m }

	nonce := rand.Text()

	got, err := run(t, signIn{p: p, c: c, client: client, claims: good(), nonceSent: nonce, nonceInToken: nonce})
	if err != nil {
		t.Fatalf("a valid sign-in: %v", err)
	}

	want := port.OIDCClaims{Issuer: p.issuer, Subject: "subject-1", Email: "bo@example.com", EmailVerified: true}
	if got != want {
		t.Errorf("claims %+v, want %+v", got, want)
	}

	for _, tc := range []struct {
		name   string
		claims map[string]any
		nonce  string
	}{
		{"a wrong nonce", good(), rand.Text()},
		{"a wrong audience", with("aud", "another-client"), nonce},
		{"an expired token", with("exp", now.Add(-time.Minute).Unix()), nonce},
		{"another issuer", with("iss", "https://evil.example"), nonce},
	} {
		if _, err := run(t, signIn{p: p, c: c, client: client, claims: tc.claims, nonceSent: nonce, nonceInToken: tc.nonce}); !errors.Is(err, port.ErrUnauthenticated) {
			t.Errorf("%s: %v, want ErrUnauthenticated", tc.name, err)
		}
	}

	for _, unverified := range []any{false, "true", nil} {
		claims := with("email_verified", unverified)
		if unverified == nil {
			delete(claims, "email_verified")
		}

		got, err := run(t, signIn{p: p, c: c, client: client, claims: claims, nonceSent: nonce, nonceInToken: nonce})
		if err != nil || got.EmailVerified {
			t.Errorf("email_verified %#v: verified %v, %v; want a sign-in whose email is not verified", unverified, got.EmailVerified, err)
		}
	}
}

func TestExchange_refusesAForgedOrMisusedCode(t *testing.T) {
	p := newProvider(t)
	c := oidc.New(p.srv.Client().Transport)
	client := port.OIDCClient{Issuer: p.issuer, ClientID: "dalbang", ClientSecret: rand.Text(), RedirectURI: "https://dalbang.example/cb"}
	nonce := rand.Text()
	claims := map[string]any{"iss": p.issuer, "sub": "s", "aud": "dalbang", "exp": time.Now().Add(time.Hour).Unix(), "nonce": nonce}

	authURL, err := c.AuthURL(t.Context(), port.OIDCAuthorization{Client: client, State: rand.Text(), Nonce: nonce, Verifier: rand.Text() + rand.Text()})
	if err != nil {
		t.Fatal(err)
	}

	code := p.authorize(t, authURL, client.ClientSecret, claims)
	wrong := port.OIDCAuthorization{Client: client, Nonce: nonce, Verifier: rand.Text() + rand.Text()}

	if _, err := c.Exchange(t.Context(), wrong, code); !errors.Is(err, port.ErrUnauthenticated) {
		t.Errorf("a wrong verifier: %v, want ErrUnauthenticated", err)
	}

	forger, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	verifier := rand.Text() + rand.Text()

	authURL, err = c.AuthURL(t.Context(), port.OIDCAuthorization{Client: client, State: rand.Text(), Nonce: nonce, Verifier: verifier})
	if err != nil {
		t.Fatal(err)
	}

	code = p.authorize(t, authURL, client.ClientSecret, claims)

	p.mu.Lock()
	p.forged = sign(forger, claims)
	p.mu.Unlock()

	if _, err := c.Exchange(t.Context(), port.OIDCAuthorization{Client: client, Nonce: nonce, Verifier: verifier}, code); !errors.Is(err, port.ErrUnauthenticated) {
		t.Errorf("a token signed by another key: %v, want ErrUnauthenticated", err)
	}
}

// TestExchange_reachesPublicAddressesOnly serves Discovery at a name that
// resolves to a public address, whose token endpoint names a host that
// resolves inside: the code must never reach it.
func TestExchange_reachesPublicAddressesOnly(t *testing.T) {
	p := newProvider(t)
	_, port0, _ := net.SplitHostPort(p.srv.Listener.Addr().String())
	p.issuer = "https://example.com:" + port0
	p.discovery["token_endpoint"] = "https://inside.example.com:" + port0 + "/token"

	listening := netip.MustParseAddrPort(p.srv.Listener.Addr().String())
	addrs := map[string]netip.Addr{"example.com": netip.MustParseAddr("203.0.113.10"), "inside.example.com": netip.MustParseAddr("10.0.0.7")}
	var dialed []netip.Addr

	d := egress.New(
		func(_ context.Context, host string) ([]netip.Addr, error) { return []netip.Addr{addrs[host]}, nil },
		func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			dialed = append(dialed, addr.Addr())

			return (&net.Dialer{}).DialContext(ctx, "tcp", listening.String())
		},
	)

	transport := oidc.Transport(d)
	transport.TLSClientConfig = p.srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	c := oidc.New(transport)
	client := port.OIDCClient{Issuer: p.issuer, ClientID: "dalbang", ClientSecret: rand.Text(), RedirectURI: "https://dalbang.example/cb"}
	verifier, nonce := rand.Text()+rand.Text(), rand.Text()

	authURL, err := c.AuthURL(t.Context(), port.OIDCAuthorization{Client: client, State: rand.Text(), Nonce: nonce, Verifier: verifier})
	if err != nil {
		t.Fatalf("discovery at a public address: %v", err)
	}

	code := p.authorize(t, authURL, client.ClientSecret, map[string]any{"iss": p.issuer, "sub": "s", "aud": "dalbang", "nonce": nonce})

	if _, err := c.Exchange(t.Context(), port.OIDCAuthorization{Client: client, Nonce: nonce, Verifier: verifier}, code); !errors.Is(err, egress.ErrRefused) {
		t.Errorf("a token endpoint inside: %v, want egress.ErrRefused", err)
	}

	for _, a := range dialed {
		if !egress.Public(a) {
			t.Errorf("the client dialed %s, which is not public", a)
		}
	}
}

func TestAuthURL_refusesAnEndpointThatIsNotHTTPS(t *testing.T) {
	p := newProvider(t)
	p.discovery["jwks_uri"] = "http://" + strings.TrimPrefix(p.issuer, "https://") + "/jwks"
	c := oidc.New(p.srv.Client().Transport)

	a := port.OIDCAuthorization{Client: port.OIDCClient{Issuer: p.issuer, ClientID: "dalbang"}, State: "s", Nonce: "n", Verifier: rand.Text() + rand.Text()}
	if _, err := c.AuthURL(t.Context(), a); err == nil {
		t.Error("a Discovery document with a plain-HTTP key set was accepted")
	}
}
