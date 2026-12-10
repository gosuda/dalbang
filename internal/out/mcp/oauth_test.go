package mcp_test

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"

	"gosuda.org/dalbang/internal/out/mcp"
	"gosuda.org/dalbang/internal/port"
)

// fakeAuthServer is an OAuth 2.1 authorization server: it registers
// clients, approves authorization requests as a person would, and answers
// token requests only for a registered client, with the PKCE verifier and
// the resource indicator the request was approved with. Refresh tokens
// rotate, and one used twice is refused.
type fakeAuthServer struct {
	*httptest.Server
	resource string
	pkce     []string

	mu sync.Mutex
	// +checklocks:mu
	clients map[string]string
	// +checklocks:mu
	codes map[string]url.Values
	// +checklocks:mu
	refresh map[string]bool
}

func newFakeAuthServer(t *testing.T, resource string, pkce ...string) *fakeAuthServer {
	t.Helper()

	as := &fakeAuthServer{resource: resource, pkce: pkce, clients: map[string]string{}, codes: map[string]url.Values{}, refresh: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", as.metadata)
	mux.HandleFunc("POST /register", as.register)
	mux.HandleFunc("POST /token", as.token)
	as.Server = httptest.NewTLSServer(mux)
	t.Cleanup(as.Close)

	return as
}

func (as *fakeAuthServer) metadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer": as.URL, "authorization_endpoint": as.URL + "/authorize", "token_endpoint": as.URL + "/token",
		"registration_endpoint": as.URL + "/register", "response_types_supported": []string{"code"},
		"code_challenge_methods_supported": as.pkce, "jwks_uri": as.URL + "/jwks",
	})
}

func (as *fakeAuthServer) register(w http.ResponseWriter, r *http.Request) {
	var meta struct {
		RedirectURIs []string `json:"redirect_uris"`
	}
	if json.NewDecoder(r.Body).Decode(&meta) != nil || len(meta.RedirectURIs) != 1 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_client_metadata"})

		return
	}

	id, secret := rand.Text(), rand.Text()

	as.mu.Lock()
	as.clients[id] = secret
	as.mu.Unlock()

	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id": id, "client_secret": secret, "client_secret_expires_at": 0,
		"redirect_uris": meta.RedirectURIs, "token_endpoint_auth_method": "client_secret_basic",
	})
}

// approve is the person allowing the authorization request at signInURL:
// it returns the code the redirect carries.
func (as *fakeAuthServer) approve(t *testing.T, signInURL string) string {
	t.Helper()

	u, err := url.Parse(signInURL)
	if err != nil {
		t.Fatal(err)
	}

	code := rand.Text()

	as.mu.Lock()
	as.codes[code] = u.Query()
	as.mu.Unlock()

	return code
}

func (as *fakeAuthServer) token(w http.ResponseWriter, r *http.Request) {
	if r.ParseForm() != nil || r.PostForm.Get("resource") != as.resource {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_target"})

		return
	}

	id, ok := as.client(r)

	as.mu.Lock()
	defer as.mu.Unlock()

	switch {
	case !ok:
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
	case r.PostForm.Get("grant_type") == "authorization_code" && as.codeGranted(r, id),
		r.PostForm.Get("grant_type") == "refresh_token" && as.refreshGranted(r):
		refresh := rand.Text()
		as.refresh[refresh] = false

		writeJSON(w, http.StatusOK, map[string]any{"access_token": rand.Text(), "token_type": "Bearer", "expires_in": 3600, "refresh_token": refresh})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
	}
}

// client returns the client r authenticates as with HTTP Basic, false when
// it names no registered client with its secret.
func (as *fakeAuthServer) client(r *http.Request) (string, bool) {
	id, secret, ok := r.BasicAuth()
	id, _ = url.QueryUnescape(id)
	secret, _ = url.QueryUnescape(secret)

	as.mu.Lock()
	defer as.mu.Unlock()

	want, known := as.clients[id]

	return id, ok && known && secret == want
}

// codeGranted spends the code of r, and reports whether id was approved it
// with r's redirect URI and the verifier of its challenge.
//
// +checklocks:as.mu
func (as *fakeAuthServer) codeGranted(r *http.Request, id string) bool {
	req, ok := as.codes[r.PostForm.Get("code")]
	delete(as.codes, r.PostForm.Get("code"))

	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))

	return ok && req.Get("client_id") == id && req.Get("redirect_uri") == r.PostForm.Get("redirect_uri") &&
		req.Get("code_challenge") == base64.RawURLEncoding.EncodeToString(sum[:])
}

// refreshGranted spends the refresh token of r, once.
//
// +checklocks:as.mu
func (as *fakeAuthServer) refreshGranted(r *http.Request) bool {
	used, known := as.refresh[r.PostForm.Get("refresh_token")]
	as.refresh[r.PostForm.Get("refresh_token")] = true

	return known && !used
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// protectedServer is an MCP endpoint that answers 401 with a challenge
// naming its protected resource metadata, which names as.
func protectedServer(t *testing.T, as func() string) *httptest.Server {
	t.Helper()

	var ts *httptest.Server

	ts = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/oauth-protected-resource/mcp" {
			writeJSON(w, http.StatusOK, map[string]any{"resource": ts.URL + "/mcp", "authorization_servers": []string{as()}, "scopes_supported": []string{"read"}})

			return
		}

		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+ts.URL+`/.well-known/oauth-protected-resource/mcp", scope="repo"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(ts.Close)

	return ts
}

// TestClient_oauthSignIn: the client discovers the authorization server
// through the server's challenge and metadata, registers a client by
// dynamic client registration, builds an authorization request with an
// S256 challenge of the verifier and the resource indicator, and exchanges
// the code with the verifier. A refresh rotates the refresh token, and the
// old one is refused with ErrMCPGrantRefused, as is a code exchanged with
// another verifier.
func TestClient_oauthSignIn(t *testing.T) {
	t.Parallel()

	as, c, req := registered(t)
	signIn := c.MCPSignInURL(req)
	wantAuthorizationRequest(t, signIn, req)

	tokens := exchanged(t, as, c, req)

	fresh, err := c.RefreshMCPTokens(t.Context(), req.AuthServer, req.Client, tokens.Refresh)
	if err != nil || fresh.Access.Equal(tokens.Access) || fresh.Refresh.Equal(tokens.Refresh) {
		t.Fatalf("RefreshMCPTokens = %+v, %v; want new tokens", fresh, err)
	}

	if _, err := c.RefreshMCPTokens(t.Context(), req.AuthServer, req.Client, tokens.Refresh); !errors.Is(err, port.ErrMCPGrantRefused) {
		t.Errorf("a refresh token used twice failed with %v, want ErrMCPGrantRefused", err)
	}
}

// exchanged exchanges a code of the sign-in req, and first checks that one
// exchanged with another verifier is refused.
func exchanged(t *testing.T, as *fakeAuthServer, c *mcp.Client, req port.MCPAuthorization) port.MCPTokens {
	t.Helper()

	signIn := c.MCPSignInURL(req)

	wrong := req
	wrong.Verifier = rand.Text() + rand.Text()

	if _, err := c.ExchangeMCPCode(t.Context(), wrong, as.approve(t, signIn)); !errors.Is(err, port.ErrMCPGrantRefused) {
		t.Errorf("a code exchanged with another verifier failed with %v, want ErrMCPGrantRefused", err)
	}

	tokens, err := c.ExchangeMCPCode(t.Context(), req, as.approve(t, signIn))
	if err != nil || tokens.Access.IsZero() || tokens.Refresh.IsZero() || tokens.Expiry.IsZero() {
		t.Fatalf("ExchangeMCPCode = %+v, %v", tokens, err)
	}

	return tokens
}

// registered discovers the authorization server of a protected MCP server,
// checks what discovery found, registers a client with it, and returns an
// authorization request of that client.
func registered(t *testing.T) (*fakeAuthServer, *mcp.Client, port.MCPAuthorization) {
	t.Helper()

	var as *fakeAuthServer

	mcpServer := protectedServer(t, func() string { return as.URL })
	as = newFakeAuthServer(t, mcpServer.URL+"/mcp", "S256")
	c := mcp.New(mcpServer.Client().Transport, "test")

	found, err := c.DiscoverMCPAuth(t.Context(), mcpServer.URL+"/mcp")
	if err != nil {
		t.Fatalf("DiscoverMCPAuth: %v", err)
	}

	want := port.MCPAuthServer{
		Issuer: as.URL, Resource: mcpServer.URL + "/mcp", Scopes: []string{"repo"},
		AuthorizationEndpoint: as.URL + "/authorize", TokenEndpoint: as.URL + "/token", RegistrationEndpoint: as.URL + "/register",
	}
	if !equalAuthServer(found, want) {
		t.Fatalf("DiscoverMCPAuth = %+v, want %+v", found, want)
	}

	client, err := c.RegisterMCPClient(t.Context(), found, "https://dalbang.example.com/v1/mcp/oauth/callback")
	if err != nil || client.ID == "" || client.Secret.IsZero() {
		t.Fatalf("RegisterMCPClient = %+v, %v", client, err)
	}

	return as, c, port.MCPAuthorization{
		AuthServer: found, Client: client, State: rand.Text(), Verifier: rand.Text() + rand.Text(),
		RedirectURI: "https://dalbang.example.com/v1/mcp/oauth/callback", Scopes: found.Scopes,
	}
}

// wantAuthorizationRequest checks the parameters of signIn, the URL of
// req: among them the S256 challenge of req's verifier, computed here.
func wantAuthorizationRequest(t *testing.T, signIn string, req port.MCPAuthorization) {
	t.Helper()

	q := mustQuery(t, signIn)
	sum := sha256.Sum256([]byte(req.Verifier))

	for param, want := range map[string]string{
		"response_type": "code", "client_id": req.Client.ID, "redirect_uri": req.RedirectURI, "state": req.State, "scope": "repo",
		"code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]), "code_challenge_method": "S256", "resource": req.AuthServer.Resource,
	} {
		if got := q.Get(param); got != want {
			t.Errorf("the authorization request's %s is %q, want %q", param, got, want)
		}
	}
}

// TestClient_discoveryRefusesPlainCodeChallenge: an authorization server
// that offers PKCE only with the plain method is refused.
func TestClient_discoveryRefusesPlainCodeChallenge(t *testing.T) {
	t.Parallel()

	var as *fakeAuthServer

	mcpServer := protectedServer(t, func() string { return as.URL })
	as = newFakeAuthServer(t, mcpServer.URL+"/mcp", "plain")

	if _, err := mcp.New(mcpServer.Client().Transport, "test").DiscoverMCPAuth(t.Context(), mcpServer.URL+"/mcp"); err == nil {
		t.Error("DiscoverMCPAuth accepted an authorization server without S256")
	}
}

func equalAuthServer(a, b port.MCPAuthServer) bool {
	return slices.Equal(a.Scopes, b.Scopes) && a.Issuer == b.Issuer && a.Resource == b.Resource &&
		a.AuthorizationEndpoint == b.AuthorizationEndpoint && a.TokenEndpoint == b.TokenEndpoint && a.RegistrationEndpoint == b.RegistrationEndpoint
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()

	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}

	return u.Query()
}
