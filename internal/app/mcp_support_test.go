package app_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/port"
)

const (
	fakeIssuer      = "https://auth.example.com"
	fakeMCPURL      = "https://mcp.example.com/mcp"
	testRedirectURI = "https://dalbang.example.com/v1/mcp/oauth/callback"
)

// fakeMCP is one remote MCP server behind its authorization server, as a
// port.MCPClient and a port.MCPOAuth. The server admits only an access
// token the authorization server issued and has not revoked, or the bearer
// token set; the authorization server registers clients, gives a code for
// an approved sign-in that only its verifier exchanges for the redirect URI
// its client was registered with, and rotates
// refresh tokens, refusing one used twice. A refresh takes refreshTime, so
// refreshes that overlap show in maxRefreshing.
type fakeMCP struct {
	refreshTime time.Duration
	// askAfter is how long a call works before it asks its question.
	askAfter time.Duration

	mu sync.Mutex
	// +checklocks:mu
	tools []port.MCPTool
	// +checklocks:mu
	answer func(e port.MCPEndpoint) string
	// +checklocks:mu
	bearer string
	// cut, when not 0, is how many bytes every client secret and token
	// given from then on keeps.
	// +checklocks:mu
	cut int
	// +checklocks:mu
	calls []fakeMCPCall
	// +checklocks:mu
	access map[string]bool
	// +checklocks:mu
	refreshTokens map[string]bool
	// +checklocks:mu
	signIns map[string]port.MCPAuthorization
	// +checklocks:mu
	codes map[string]port.MCPAuthorization
	// redirects holds the redirect URI each client was registered with.
	// +checklocks:mu
	redirects map[string]string
	// +checklocks:mu
	clients, refreshes, refreshing, maxRefreshing int
	// +checklocks:mu
	issued []string
	// ask, when set, is what each call asks the person before it answers.
	// +checklocks:mu
	ask *port.MCPElicitation
	// +checklocks:mu
	told []port.MCPElicitAnswer
}

type fakeMCPCall struct {
	tool string
	args string
	// token is the access token the call carried.
	token string
}

func newFakeMCP(tools ...port.MCPTool) *fakeMCP {
	return &fakeMCP{
		tools: tools, answer: func(port.MCPEndpoint) string { return "found it" },
		access: map[string]bool{}, refreshTokens: map[string]bool{}, signIns: map[string]port.MCPAuthorization{}, codes: map[string]port.MCPAuthorization{},
		redirects: map[string]string{},
	}
}

func (f *fakeMCP) agent() app.Agent {
	return app.Agent{MCP: app.MCP{Client: f, OAuth: f, RedirectURI: testRedirectURI}}
}

func reveal(s port.Secret) string {
	var v string

	_ = s.Use(func(b []byte) error { v = string(b); return nil })

	return v
}

// +checklocks:f.mu
func (f *fakeMCP) admits(e port.MCPEndpoint) bool {
	token := reveal(e.AccessToken)

	return !e.Transport.Remote() || f.access[token] || f.bearer != "" && token == f.bearer
}

func (f *fakeMCP) ListMCPTools(_ context.Context, e port.MCPEndpoint) ([]port.MCPTool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if !f.admits(e) {
		return nil, port.ErrMCPUnauthorized
	}

	return slices.Clone(f.tools), nil
}

func (f *fakeMCP) CallMCPTool(ctx context.Context, e port.MCPEndpoint, tool string, args json.RawMessage) (port.MCPResult, error) {
	f.mu.Lock()
	admitted, ask := f.admits(e), f.ask
	f.mu.Unlock()

	if !admitted {
		return port.MCPResult{}, port.ErrMCPUnauthorized
	}

	if ask != nil && e.Elicit != nil {
		if err := f.workBeforeAsking(ctx); err != nil {
			return port.MCPResult{}, err
		}

		told, err := e.Elicit(ctx, *ask)
		if err != nil {
			return port.MCPResult{}, err
		}

		f.mu.Lock()
		f.told = append(f.told, told)
		f.mu.Unlock()
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, fakeMCPCall{tool: tool, args: string(args), token: reveal(e.AccessToken)})

	return port.MCPResult{Text: port.UntrustedText(f.answer(e))}, nil
}

// workBeforeAsking holds a call for askAfter, as a server that works before it
// asks, until ctx ends.
func (f *fakeMCP) workBeforeAsking(ctx context.Context) error {
	if f.askAfter == 0 {
		return nil
	}

	select {
	case <-time.After(f.askAfter):
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// asking makes each call ask the person ask first.
func (f *fakeMCP) asking(ask port.MCPElicitation) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.ask = &ask
}

// answers returns what the calls were told.
func (f *fakeMCP) answers() []port.MCPElicitAnswer {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.told)
}

func (f *fakeMCP) DiscoverMCPAuth(_ context.Context, serverURL string) (port.MCPAuthServer, error) {
	return port.MCPAuthServer{
		Issuer: fakeIssuer, Resource: serverURL, Scopes: []string{"read"},
		AuthorizationEndpoint: fakeIssuer + "/authorize", TokenEndpoint: fakeIssuer + "/token", RegistrationEndpoint: fakeIssuer + "/register",
	}, nil
}

func (f *fakeMCP) RegisterMCPClient(_ context.Context, _ port.MCPAuthServer, redirectURI string) (port.MCPOAuthClient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.clients++
	client := port.MCPOAuthClient{ID: rand.Text(), Secret: port.NewSecret([]byte(f.secret()))}
	f.redirects[client.ID] = redirectURI

	return client, nil
}

func (f *fakeMCP) MCPSignInURL(req port.MCPAuthorization) string {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.signIns[req.State] = req

	return fakeIssuer + "/authorize?" + url.Values{"state": {req.State}}.Encode()
}

// approve is the person allowing the sign-in at signInURL: it returns the
// code the redirect carries, with the state.
func (f *fakeMCP) approve(t *testing.T, signInURL string) (state, code string) {
	t.Helper()

	u, err := url.Parse(signInURL)
	if err != nil {
		t.Fatal(err)
	}

	state, code = u.Query().Get("state"), rand.Text()

	f.mu.Lock()
	defer f.mu.Unlock()

	f.codes[code] = f.signIns[state]

	return state, code
}

func (f *fakeMCP) ExchangeMCPCode(_ context.Context, req port.MCPAuthorization, code string) (port.MCPTokens, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	approved, ok := f.codes[code]
	delete(f.codes, code)

	if !ok || approved.Verifier != req.Verifier || approved.RedirectURI != req.RedirectURI || f.redirects[req.Client.ID] != req.RedirectURI {
		return port.MCPTokens{}, port.ErrMCPGrantRefused
	}

	return f.issue(), nil
}

func (f *fakeMCP) RefreshMCPTokens(_ context.Context, _ port.MCPAuthServer, _ port.MCPOAuthClient, refresh port.Secret) (port.MCPTokens, error) {
	f.mu.Lock()
	f.refreshing++
	f.maxRefreshing = max(f.maxRefreshing, f.refreshing)
	f.mu.Unlock()

	time.Sleep(f.refreshTime)

	f.mu.Lock()
	defer f.mu.Unlock()

	f.refreshing--

	if used, known := f.refreshTokens[reveal(refresh)]; !known || used {
		return port.MCPTokens{}, port.ErrMCPGrantRefused
	}

	f.refreshTokens[reveal(refresh)] = true
	f.refreshes++

	return f.issue(), nil
}

// +checklocks:f.mu
func (f *fakeMCP) issue() port.MCPTokens {
	access, refresh := f.secret(), f.secret()
	f.access[access], f.refreshTokens[refresh] = true, false
	f.issued = append(f.issued, access, refresh)

	return port.MCPTokens{Access: port.NewSecret([]byte(access)), Refresh: port.NewSecret([]byte(refresh)), Expiry: time.Now().Add(time.Hour)}
}

// secret returns a new random secret, cut to f.cut bytes when that is set.
//
// +checklocks:f.mu
func (f *fakeMCP) secret() string {
	s := rand.Text()
	if f.cut > 0 {
		s = s[:f.cut]
	}

	return s
}

// answerWith makes each call answer what answer returns for its endpoint.
func (f *fakeMCP) answerWith(answer func(e port.MCPEndpoint) string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.answer = answer
}

// revokeAccess makes the server refuse every access token issued so far.
func (f *fakeMCP) revokeAccess() {
	f.mu.Lock()
	defer f.mu.Unlock()

	clear(f.access)
}

// revokeRefresh makes the authorization server refuse every refresh token
// issued so far.
func (f *fakeMCP) revokeRefresh() {
	f.mu.Lock()
	defer f.mu.Unlock()

	for r := range f.refreshTokens {
		f.refreshTokens[r] = true
	}
}

func (f *fakeMCP) callsMade() []fakeMCPCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.calls)
}

// secrets returns every token the authorization server issued.
func (f *fakeMCP) secrets() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.issued)
}

var oauthInput = port.MCPServerInput{
	Name:      "github",
	Transport: port.MCPTransport{Kind: port.TransportStreamableHTTP, URL: fakeMCPURL},
	Auth:      port.MCPAuth{Kind: port.AuthOAuth},
	Enabled:   true,
	Return:    port.MCPReturnWeb,
}

var searchTool = port.MCPTool{
	Name: "search", Description: "Searches issues.", InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
	Hints: port.MCPToolHints{ReadOnly: true},
}

// returned is the redirect of the sign-in at signInURL, which the person
// approved: the browser it reached lands the sign-in and holds the handoff,
// and the code it carried is returned too, for what no one may do with it.
func returned(t *testing.T, a *app.App, f *fakeMCP, signInURL string) (h port.MCPHandoff, code string) {
	t.Helper()

	state, code := f.approve(t, signInURL)

	h, _, err := a.LandMCPSignIn(t.Context(), state, port.NewSecret([]byte(code)))
	if err != nil {
		t.Fatalf("LandMCPSignIn: %v", err)
	}

	return h, code
}

// parked takes the landing of state out of storage, as the finish that
// holds its handoff would, and returns it.
func parked(t *testing.T, r *rig, state string) (port.MCPLanding, error) {
	t.Helper()

	var l port.MCPLanding

	err := r.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		l, err = tx.TakeMCPLanding(ctx, sha256.Sum256([]byte(state)))

		return err
	})

	return l, err
}

// signedIn adds oauthInput as p's and signs in to it, and returns the
// server, Ready.
func signedIn(t *testing.T, a *app.App, f *fakeMCP, p port.Principal) port.MCPServer {
	t.Helper()

	conn, err := a.CreateMCPServer(t.Context(), p, oauthInput)
	if err != nil {
		t.Fatalf("CreateMCPServer: %v", err)
	}

	h, _ := returned(t, a, f, conn.SignInURL)

	server, err := a.FinishMCPSignIn(t.Context(), p, h)
	if err != nil || server.State != port.MCPReady {
		t.Fatalf("FinishMCPSignIn = %+v, %v; want a Ready server", server, err)
	}

	return server
}
