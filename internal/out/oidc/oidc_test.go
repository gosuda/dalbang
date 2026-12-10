package oidc_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/idp"
	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/out/oidc"
	"gosuda.org/dalbang/internal/port"
)

// signIn is one sign-in at p, whose ID token says claims and nonceInToken
// where the client sent and expects nonceSent.
type signIn struct {
	p            *idp.Provider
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

	code := p.Authorize(t, authURL, client.ClientSecret, claims)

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
	p := idp.New(t)
	c := oidc.New(p.Client().Transport)
	client := port.OIDCClient{Issuer: p.Issuer(), ClientID: "dalbang", ClientSecret: rand.Text(), RedirectURI: "https://dalbang.example/v1/sso/callback"}
	now := time.Now()

	good := func() map[string]any {
		return map[string]any{
			"iss": p.Issuer(), "sub": "subject-1", "aud": "dalbang", "exp": now.Add(time.Hour).Unix(), "iat": now.Unix(),
			"email": "bo@example.com", "email_verified": true,
		}
	}
	with := func(k string, v any) map[string]any { m := good(); m[k] = v; return m }

	nonce := rand.Text()

	got, err := run(t, signIn{p: p, c: c, client: client, claims: good(), nonceSent: nonce, nonceInToken: nonce})
	if err != nil {
		t.Fatalf("a valid sign-in: %v", err)
	}

	want := port.OIDCClaims{Issuer: p.Issuer(), Subject: "subject-1", Email: "bo@example.com", EmailVerified: true}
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
	p := idp.New(t)
	c := oidc.New(p.Client().Transport)
	client := port.OIDCClient{Issuer: p.Issuer(), ClientID: "dalbang", ClientSecret: rand.Text(), RedirectURI: "https://dalbang.example/cb"}
	nonce := rand.Text()
	claims := map[string]any{"iss": p.Issuer(), "sub": "s", "aud": "dalbang", "exp": time.Now().Add(time.Hour).Unix(), "nonce": nonce}

	authURL, err := c.AuthURL(t.Context(), port.OIDCAuthorization{Client: client, State: rand.Text(), Nonce: nonce, Verifier: rand.Text() + rand.Text()})
	if err != nil {
		t.Fatal(err)
	}

	code := p.Authorize(t, authURL, client.ClientSecret, claims)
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

	code = p.Authorize(t, authURL, client.ClientSecret, claims)

	p.Forge(idp.Sign(forger, claims))

	if _, err := c.Exchange(t.Context(), port.OIDCAuthorization{Client: client, Nonce: nonce, Verifier: verifier}, code); !errors.Is(err, port.ErrUnauthenticated) {
		t.Errorf("a token signed by another key: %v, want ErrUnauthenticated", err)
	}
}

// TestExchange_reachesPublicAddressesOnly serves Discovery at a name that
// resolves to a public address, whose token endpoint names a host that
// resolves inside: the code must never reach it.
func TestExchange_reachesPublicAddressesOnly(t *testing.T) {
	p := idp.New(t)
	_, port0, _ := net.SplitHostPort(p.Addr())
	p.SetIssuer("https://example.com:" + port0)
	p.Discover("token_endpoint", "https://inside.example.com:"+port0+"/token")

	listening := netip.MustParseAddrPort(p.Addr())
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
	transport.TLSClientConfig = p.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	c := oidc.New(transport)
	client := port.OIDCClient{Issuer: p.Issuer(), ClientID: "dalbang", ClientSecret: rand.Text(), RedirectURI: "https://dalbang.example/cb"}
	verifier, nonce := rand.Text()+rand.Text(), rand.Text()

	authURL, err := c.AuthURL(t.Context(), port.OIDCAuthorization{Client: client, State: rand.Text(), Nonce: nonce, Verifier: verifier})
	if err != nil {
		t.Fatalf("discovery at a public address: %v", err)
	}

	code := p.Authorize(t, authURL, client.ClientSecret, map[string]any{"iss": p.Issuer(), "sub": "s", "aud": "dalbang", "nonce": nonce})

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
	p := idp.New(t)
	p.Discover("jwks_uri", "http://"+strings.TrimPrefix(p.Issuer(), "https://")+"/jwks")
	c := oidc.New(p.Client().Transport)

	a := port.OIDCAuthorization{Client: port.OIDCClient{Issuer: p.Issuer(), ClientID: "dalbang"}, State: "s", Nonce: "n", Verifier: rand.Text() + rand.Text()}
	if _, err := c.AuthURL(t.Context(), a); err == nil {
		t.Error("a Discovery document with a plain-HTTP key set was accepted")
	}
}

// discoveryServer answers every request with the Discovery document of
// issuer, and counts the requests.
type discoveryServer struct {
	issuer string
	reads  atomic.Int32
}

func (s *discoveryServer) RoundTrip(r *http.Request) (*http.Response, error) {
	s.reads.Add(1)

	doc, err := json.Marshal(map[string]any{
		"issuer": s.issuer, "authorization_endpoint": s.issuer + "/authorize", "token_endpoint": s.issuer + "/token",
		"jwks_uri": s.issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
	})
	if err != nil {
		return nil, err
	}

	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(doc)), Request: r,
	}, nil
}

// TestAuthURL_readsDiscoveryOncePerTTL: sign-in starts need no session, so
// the client reads an issuer's Discovery document once and serves every
// start within its TTL from it, then reads it again.
func TestAuthURL_readsDiscoveryOncePerTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &discoveryServer{issuer: "https://idp.example"}
		c := oidc.New(s)
		a := port.OIDCAuthorization{Client: port.OIDCClient{Issuer: s.issuer, ClientID: "dalbang"}, State: "s", Nonce: "n", Verifier: rand.Text() + rand.Text()}

		for range 3 {
			if _, err := c.AuthURL(t.Context(), a); err != nil {
				t.Fatal(err)
			}
		}

		if n := s.reads.Load(); n != 1 {
			t.Errorf("three starts read Discovery %d times, want once", n)
		}

		time.Sleep(oidc.DiscoveryTTL)

		if _, err := c.AuthURL(t.Context(), a); err != nil {
			t.Fatal(err)
		}

		if n := s.reads.Load(); n != 2 {
			t.Errorf("a start after the TTL left %d reads, want a second one", n)
		}
	})
}
