// Package idp is an OpenID Connect provider in the test's process. It
// serves Discovery, a JWKS and a token endpoint over TLS, and signs its ID
// tokens with RS256 by the standard library alone, so a client's
// verification is checked against a signer that shares no code with it.
package idp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// Provider is the provider; New starts it.
type Provider struct {
	srv *httptest.Server
	key *rsa.PrivateKey

	mu sync.Mutex
	// +checklocks:mu
	issuer string
	// discovery overrides the Discovery document's fields.
	// +checklocks:mu
	discovery map[string]string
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

// New starts a provider whose issuer is its own https URL; the test's end
// stops it.
func New(t testing.TB) *Provider {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	p := &Provider{key: key, grants: map[string]grant{}, discovery: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.serveDiscovery)
	mux.HandleFunc("GET /jwks", p.serveKeys)
	mux.HandleFunc("POST /token", p.serveToken)
	p.srv = httptest.NewTLSServer(mux)
	t.Cleanup(p.srv.Close)
	p.issuer = p.srv.URL

	return p
}

// Issuer is the issuer Discovery names, and every endpoint's base.
func (p *Provider) Issuer() string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.issuer
}

// SetIssuer moves the issuer, and every endpoint with it, to issuer, for a
// client that reaches the provider by another name.
func (p *Provider) SetIssuer(issuer string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.issuer = issuer
}

// Discover makes Discovery answer value for field.
func (p *Provider) Discover(field, value string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.discovery[field] = value
}

// Forge makes token the next ID token, as it is.
func (p *Provider) Forge(token string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.forged = token
}

// Addr is the address the provider listens on.
func (p *Provider) Addr() string { return p.srv.Listener.Addr().String() }

// Client is an HTTP client that trusts the provider's certificate.
func (p *Provider) Client() *http.Client { return p.srv.Client() }

func (p *Provider) serveDiscovery(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()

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

func (p *Provider) serveKeys(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256",
		"n": b64(p.key.N.Bytes()), "e": b64(big.NewInt(int64(p.key.E)).Bytes()),
	}}})
}

// serveToken redeems a code once, for the client it was issued to, with
// the verifier of its challenge, as RFC 7636 has it.
func (p *Provider) serveToken(w http.ResponseWriter, r *http.Request) {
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
		idToken = Sign(p.key, claims)
	}

	writeJSON(w, map[string]any{"access_token": rand.Text(), "token_type": "Bearer", "id_token": idToken})
}

// Authorize stands in for the person signing in at authURL: it issues a
// code for the request's client and challenge, and makes claims the next
// ID token's.
func (p *Provider) Authorize(t testing.TB, authURL, secret string, claims map[string]any) string {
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

// Sign is claims as a JWT that key signs with RS256.
func Sign(key *rsa.PrivateKey, claims map[string]any) string {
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
