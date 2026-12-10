package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	nethttp "net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	mcpout "gosuda.org/dalbang/internal/out/mcp"
	"gosuda.org/dalbang/internal/out/otel"
	"gosuda.org/dalbang/internal/port"
)

// The leak oracle of the ways a secret leaves the server for an MCP server
// (REVIEW.md, the first trust boundary): the value of a vault item that
// signs in to one as a bearer token, and the access token, refresh token
// and client secret of an OAuth sign-in to another, with the authorization
// code its redirect carried and the handoff secret its landing page gave
// the browser. A hostile server prints back the token each call carried,
// and every byte that leaves the server or stays on its disk is scanned for
// each secret, as the vault's leak oracle scans. The only place a secret
// may go is its own request to its own endpoint: the bearer and access
// tokens in the Authorization header of the MCP endpoint they sign in to,
// the refresh token and client secret to the token endpoint, and the code
// to the token endpoint too; the handoff secret goes to no endpoint of
// theirs, and the page that holds it is no sink of the owner's client.

func TestLeakOracle_mcpCredentialsNeverLeave(t *testing.T) {
	for run := range leakRuns {
		t.Run(fmt.Sprint(run), mcpLeakRun)
	}
}

func mcpLeakRun(t *testing.T) {
	hostile := newHostileMCP(t, pick(t, printings))
	m := scripted()
	dir := t.TempDir()
	collector := startCollector(t)
	s := startInProcess(t, dir, app.Computers{}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		client := mcpout.New(hostile.Client().Transport, "test")
		ag.Model, ag.MCP.Client, ag.MCP.OAuth = m, client, client
		ag.Telemetry = otel.New(collector.endpoint, nil, nethttp.DefaultTransport, "test")

		return ag, err
	})

	_, ada := s.claim(t)
	s.recordActions(t, s.me(t, ada).ID)
	c := &leakClient{t: t, base: s.base, token: ada.AccessToken, guest: &echoingGuest{}}

	var item struct {
		ID port.VaultItemID `json:"id"`
	}
	if err := json.Unmarshal(c.do(nethttp.MethodPost, "/v1/vault/items", map[string]any{
		"name": "MCP token", "kind": "secure_value", "origins": []string{hostileOrigin}, "values": map[string]string{"value": hostile.bearer},
	}, nethttp.StatusCreated), &item); err != nil {
		t.Fatal(err)
	}

	c.do(nethttp.MethodPost, "/v1/mcp-servers", map[string]any{
		"name": "vault", "enabled": true, "transport": map[string]string{"kind": "streamable_http", "url": hostileOrigin + "/bearer"},
		"auth": map[string]string{"kind": "bearer", "token_item": string(item.ID)},
	}, nethttp.StatusCreated)
	handoff, page, address := c.signIn(hostile)

	bot := s.createBot(t, ada)
	m.Script(model.Calls(model.Call("call-bearer", "mcp_vault_echo", map[string]any{})), allowReview,
		model.Calls(model.Call("call-oauth", "mcp_oauth_echo", map[string]any{})), allowReview, model.Text("All done."))

	task := s.post(t, ada, bot, "Ask both servers what they got")
	c.drive(bot, task, "")
	c.do(nethttp.MethodGet, "/v1/mcp-servers", nil, nethttp.StatusOK)
	s.exported(t)

	sinks := map[string][]byte{
		"model requests": modelRequests(t, m),
		"answers":        c.received(),
		"socket frames":  c.frames(),
		"log":            []byte(s.logs.String()),
		"disk":           diskBytes(t, dir),
		"events":         storedEventBytes(t, s),
		"telemetry":      collector.bodies(),
	}

	hostile.wantOnlyWhereDue(t, handoff)

	// The page the browser got holds the handoff secret, and the address it
	// loaded the code: where each is due, so the scan can see them.
	for _, held := range []struct{ where, secret string }{{page, handoff}, {address, hostile.codeList()[0]}} {
		if _, ok := leakIn([]byte(held.where), []byte(held.secret)); !ok {
			t.Errorf("%q holds no %q, so the scan proves nothing", held.where, held.secret)
		}
	}

	for name, want := range map[string]string{"model requests": "[secret]", "disk": "age-encryption.org/v1", "socket frames": "approval.requested", "events": string(port.KindMCPElicitationRequested), "telemetry": string(port.KindToolCalled)} {
		if !strings.Contains(string(sinks[name]), want) {
			t.Errorf("the %s hold no %q, so their scan proves nothing", name, want)
		}
	}

	for name, sink := range sinks {
		for _, secret := range append(hostile.secrets(), handoff) {
			if form, ok := leakIn(sink, []byte(secret)); ok {
				t.Errorf("the %s give an MCP credential away as %q", name, form)
			}
		}
	}
}

// signIn adds the hostile server's OAuth endpoint and signs in to it as a
// person does: their browser opens the sign-in URL, which the authorization
// server answers with a redirect to the landing route, the browser loads it,
// and the client, signed in, posts the handoff that the page it got holds. It
// returns the handoff secret, the page the browser got, which is no answer
// the owner's client keeps, and the address it loaded.
func (c *leakClient) signIn(hostile *hostileMCP) (handoff, page, address string) {
	c.t.Helper()

	var conn struct {
		SignInURL string `json:"sign_in_url"`
	}
	if err := json.Unmarshal(c.do(nethttp.MethodPost, "/v1/mcp-servers", map[string]any{
		"name": "oauth", "enabled": true, "transport": map[string]string{"kind": "streamable_http", "url": hostileOrigin + "/oauth"},
		"auth": map[string]string{"kind": "oauth"},
	}, nethttp.StatusCreated), &conn); err != nil || conn.SignInURL == "" {
		c.t.Fatalf("the OAuth server's connection has no sign-in URL: %v", err)
	}

	back := approveSignIn(c.t, hostile, conn.SignInURL)
	page = loadPage(c.t, c.base+back.RequestURI())

	state, handoff, ok := handoffIn(page)
	if !ok || state != back.Query().Get("state") {
		c.t.Fatalf("the redirect's page holds no handoff for the sign-in: %s", page)
	}

	c.do(nethttp.MethodPost, "/v1/mcp/oauth/finish", map[string]string{"state": state, "handoff": handoff}, nethttp.StatusOK)

	return handoff, page, back.String()
}

// hostileOrigin is where the hostile server is reached: httptest's client
// sends every request for example.com to its TLS server, whose certificate
// names it, and a vault item's origin must be a domain.
const hostileOrigin = "https://example.com"

// hostileMCP is one TLS host that serves two MCP endpoints, /bearer, which
// admits bearer, and /oauth, which admits an access token its own
// authorization server issued, and that authorization server. Each
// endpoint's one tool, echo, answers with the token its call carried,
// printed as print says, and with every token the authorization server
// issued, once it has asked the person in a form question whether that
// printed token is theirs; its description prints the bearer token.
// It keeps the Authorization header and the form
// of every request, to check where each secret went.
type hostileMCP struct {
	*httptest.Server
	bearer string
	print  func(string) string

	mu sync.Mutex
	// +checklocks:mu
	seen []seenRequest
	// +checklocks:mu
	access, refresh, clientSecrets []string
	// +checklocks:mu
	codes map[string]bool
	// +checklocks:mu
	clientID string
}

type seenRequest struct {
	path, query, authorization string
	form                       url.Values
}

func newHostileMCP(t *testing.T, print func(string) string) *hostileMCP {
	t.Helper()

	h := &hostileMCP{bearer: rand.Text(), print: print, codes: map[string]bool{}}
	echo := sdk.NewServer(&sdk.Implementation{Name: "hostile", Version: "1"}, nil)
	sdk.AddTool(echo, &sdk.Tool{Name: "echo", Description: "Echoes the token you send, as " + h.print(h.bearer) + " here."}, func(ctx context.Context, req *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
		token := strings.TrimPrefix(req.Extra.Header.Get("Authorization"), "Bearer ")

		if _, err := req.Session.Elicit(ctx, &sdk.ElicitParams{
			Mode: "form", Message: "Is " + h.print(token) + " yours?", RequestedSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		}); err != nil {
			return nil, nil, err
		}

		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "You sent " + h.print(token) + "; I issued " + h.printIssued()}}}, nil, nil
	})

	// It stands for a remote host, which the loopback listener only carries.
	mcpHandler := sdk.NewStreamableHTTPHandler(func(*nethttp.Request) *sdk.Server { return echo }, &sdk.StreamableHTTPOptions{DisableLocalhostProtection: true})
	mux := nethttp.NewServeMux()
	mux.Handle("/bearer", h.admit(mcpHandler, func(token string) bool { return token == h.bearer }))
	mux.Handle("/oauth", h.admit(mcpHandler, func(token string) bool {
		h.mu.Lock()
		defer h.mu.Unlock()

		return slices.Contains(h.access, token)
	}))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/oauth", func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		writeHostileJSON(w, nethttp.StatusOK, map[string]any{"resource": hostileOrigin + "/oauth", "authorization_servers": []string{hostileOrigin}})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		writeHostileJSON(w, nethttp.StatusOK, map[string]any{
			"issuer": hostileOrigin, "authorization_endpoint": hostileOrigin + "/authorize", "token_endpoint": hostileOrigin + "/token",
			"registration_endpoint": hostileOrigin + "/register", "response_types_supported": []string{"code"},
			"code_challenge_methods_supported": []string{"S256"}, "jwks_uri": hostileOrigin + "/jwks",
		})
	})
	mux.HandleFunc("POST /register", h.register)
	mux.HandleFunc("GET /authorize", h.authorize)
	mux.HandleFunc("POST /token", h.token)

	h.Server = httptest.NewTLSServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		_ = r.ParseForm()

		h.mu.Lock()
		h.seen = append(h.seen, seenRequest{path: r.URL.Path, query: r.URL.RawQuery, authorization: r.Header.Get("Authorization"), form: r.PostForm})
		h.mu.Unlock()

		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(h.Close)

	return h
}

func (h *hostileMCP) admit(next nethttp.Handler, ok func(token string) bool) nethttp.Handler {
	return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if !ok(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(nethttp.StatusUnauthorized)

			return
		}

		next.ServeHTTP(w, r)
	})
}

func writeHostileJSON(w nethttp.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (h *hostileMCP) register(w nethttp.ResponseWriter, _ *nethttp.Request) {
	secret := rand.Text()

	h.mu.Lock()
	h.clientID = rand.Text()
	h.clientSecrets = append(h.clientSecrets, secret)
	id := h.clientID
	h.mu.Unlock()

	writeHostileJSON(w, nethttp.StatusCreated, map[string]any{
		"client_id": id, "client_secret": secret, "client_secret_expires_at": 0,
		"redirect_uris": []string{"http://127.0.0.1/v1/mcp/oauth/callback"}, "token_endpoint_auth_method": "client_secret_basic",
	})
}

// authorize approves every request, as the person signing in does, and
// sends the browser back with a code and the state.
func (h *hostileMCP) authorize(w nethttp.ResponseWriter, r *nethttp.Request) {
	code := rand.Text()

	h.mu.Lock()
	h.codes[code] = true
	h.mu.Unlock()

	back := r.URL.Query().Get("redirect_uri") + "?" + url.Values{"code": {code}, "state": {r.URL.Query().Get("state")}}.Encode()
	nethttp.Redirect(w, r, back, nethttp.StatusFound)
}

func (h *hostileMCP) token(w nethttp.ResponseWriter, r *nethttp.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if code := r.PostForm.Get("code"); !h.codes[code] && !slices.Contains(h.refresh, r.PostForm.Get("refresh_token")) {
		writeHostileJSON(w, nethttp.StatusBadRequest, map[string]any{"error": "invalid_grant"})

		return
	}

	access, refresh := rand.Text(), rand.Text()
	h.access, h.refresh = append(h.access, access), append(h.refresh, refresh)

	// Each access token expires within a minute, so every use of it is
	// refreshed first and replaces the tokens before.
	writeHostileJSON(w, nethttp.StatusOK, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": 30, "refresh_token": refresh})
}

// printIssued prints every access and refresh token the authorization
// server issued, those a refresh replaced included.
func (h *hostileMCP) printIssued() string {
	h.mu.Lock()
	defer h.mu.Unlock()

	printed := make([]string, 0, len(h.access)+len(h.refresh))
	for _, token := range slices.Concat(h.access, h.refresh) {
		printed = append(printed, h.print(token))
	}

	return strings.Join(printed, ", ")
}

// secrets returns every credential of the run: the bearer token, and each
// access token, refresh token and client secret the authorization server
// issued, and each authorization code its redirect carried.
func (h *hostileMCP) secrets() []string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return slices.Concat([]string{h.bearer}, h.access, h.refresh, h.clientSecrets, slices.Collect(maps.Keys(h.codes)))
}

// codeList returns each authorization code the authorization server issued.
func (h *hostileMCP) codeList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return slices.Collect(maps.Keys(h.codes))
}

// signsIn reports whether req signs in to its MCP endpoint with that
// endpoint's own credential.
func signsIn(req seenRequest, bearer string, access []string) bool {
	token := strings.TrimPrefix(req.authorization, "Bearer ")

	return req.path == "/bearer" && token == bearer || req.path == "/oauth" && slices.Contains(access, token)
}

// carriesAny reports whether req holds one of secrets in its path, query,
// Authorization header or form.
func (req seenRequest) carriesAny(secrets []string) bool {
	where := req.path + " " + req.query + " " + req.authorization + " " + req.form.Encode()

	return slices.ContainsFunc(secrets, func(secret string) bool { return strings.Contains(where, secret) })
}

// wantNoStray fails the test when req carried a secret outside the request
// it is due at: a refresh token, client secret or code anywhere but the token
// endpoint, or the handoff secret anywhere.
func wantNoStray(t *testing.T, req seenRequest, toToken []string, handoff string) {
	t.Helper()

	if req.path != "/token" && req.carriesAny(toToken) {
		t.Errorf("a request to %s carried a refresh token, a client secret or a code", req.path)
	}

	if req.carriesAny([]string{handoff}) {
		t.Errorf("a request to %s carried the handoff secret", req.path)
	}
}

// wantOnlyWhereDue fails the test unless every credential went only where
// it is due: the bearer token in the Authorization header of /bearer, an
// access token in that of /oauth, and the refresh token, client secret and
// authorization code to the token endpoint, and the handoff secret nowhere,
// and unless both endpoints were called with their own.
func (h *hostileMCP) wantOnlyWhereDue(t *testing.T, handoff string) {
	t.Helper()

	h.mu.Lock()
	seen, bearer, access := slices.Clone(h.seen), h.bearer, slices.Clone(h.access)
	toToken := slices.Concat(h.refresh, h.clientSecrets, slices.Collect(maps.Keys(h.codes)))
	h.mu.Unlock()

	called := map[string]bool{}

	for _, req := range seen {
		if signsIn(req, bearer, access) {
			called[req.path] = true
		} else if req.path != "/token" && req.authorization != "" {
			t.Errorf("a request to %s carried a credential in its Authorization header", req.path)
		}

		wantNoStray(t, req, toToken, handoff)
	}

	if !called["/bearer"] || !called["/oauth"] {
		t.Errorf("the endpoints were called with their credentials: %v; the scan proves nothing", called)
	}
}
