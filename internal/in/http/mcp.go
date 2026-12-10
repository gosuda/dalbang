package http

import (
	"encoding/json"
	"html/template"
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// The MCP servers' bodies.
type (
	mcpTransportBody struct {
		Kind    port.MCPTransportKind `json:"kind"`
		URL     string                `json:"url,omitempty"`
		Command []string              `json:"command,omitempty"`
	}

	mcpAuthBody struct {
		Kind   port.MCPAuthKind `json:"kind"`
		Token  port.VaultItemID `json:"token_item,omitempty"`
		Scopes []string         `json:"scopes,omitempty"`
	}

	mcpServerInputBody struct {
		Name      port.MCPServerName `json:"name"`
		Transport mcpTransportBody   `json:"transport"`
		Auth      mcpAuthBody        `json:"auth"`
		Enabled   bool               `json:"enabled"`
	}

	mcpToolBody struct {
		Name        string             `json:"name"`
		Description port.UntrustedText `json:"description"`
		Effect      port.EffectClass   `json:"effect"`
	}

	mcpServerBody struct {
		ID        port.MCPServerID    `json:"id"`
		Name      port.MCPServerName  `json:"name"`
		Transport mcpTransportBody    `json:"transport"`
		Auth      mcpAuthBody         `json:"auth"`
		Enabled   bool                `json:"enabled"`
		State     port.MCPServerState `json:"state"`
		Problem   string              `json:"problem,omitempty"`
		Tools     []mcpToolBody       `json:"tools"`
		CreatedAt time.Time           `json:"created_at"`
		UpdatedAt time.Time           `json:"updated_at"`
	}

	mcpServersBody struct {
		Servers []mcpServerBody `json:"servers"`
	}

	mcpConnectionBody struct {
		Server    mcpServerBody `json:"server"`
		SignInURL string        `json:"sign_in_url,omitempty"`
	}

	mcpElicitAnswerBody struct {
		Action  port.MCPElicitAction `json:"action"`
		Content json.RawMessage      `json:"content"`
	}
)

func (in mcpServerInputBody) input() port.MCPServerInput {
	return port.MCPServerInput{
		Name:      in.Name,
		Transport: port.MCPTransport(in.Transport),
		Auth:      port.MCPAuth(in.Auth),
		Enabled:   in.Enabled,
	}
}

func mcpServerOf(s port.MCPServer) mcpServerBody {
	body := mcpServerBody{
		ID: s.ID, Name: s.Name, Transport: mcpTransportBody(s.Transport), Auth: mcpAuthBody(s.Auth), Enabled: s.Enabled,
		State: s.State, Problem: s.Problem, Tools: make([]mcpToolBody, 0, len(s.Tools)), CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}

	for _, t := range s.Tools {
		body.Tools = append(body.Tools, mcpToolBody{Name: t.Name, Description: t.Description, Effect: t.Effect})
	}

	return body
}

func (h *handler) mcpRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/v1/mcp-servers", h.authenticated(h.listMCPServers)},
		{nethttp.MethodPost, "/v1/mcp-servers", h.authenticated(h.createMCPServer)},
		{nethttp.MethodPut, "/v1/mcp-servers/{id}", h.authenticated(h.updateMCPServer)},
		{nethttp.MethodDelete, "/v1/mcp-servers/{id}", h.authenticated(h.deleteMCPServer)},
		{nethttp.MethodPost, "/v1/mcp-servers/{id}/connect", h.authenticated(h.connectMCPServer)},
		{nethttp.MethodGet, "/v1/mcp/oauth/callback", h.finishMCPSignIn},
		{nethttp.MethodPost, "/v1/mcp-elicitations/{id}/answer", h.authenticated(h.answerMCPElicitation)},
	}
}

func (h *handler) listMCPServers(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	servers, err := h.app.ListMCPServers(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := mcpServersBody{Servers: make([]mcpServerBody, 0, len(servers))}
	for _, s := range servers {
		body.Servers = append(body.Servers, mcpServerOf(s))
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) createMCPServer(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in mcpServerInputBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	conn, err := h.app.CreateMCPServer(r.Context(), p, in.input())
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, connectionOf(conn))
}

func (h *handler) updateMCPServer(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in mcpServerInputBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	conn, err := h.app.UpdateMCPServer(r.Context(), p, port.MCPServerID(r.PathValue("id")), in.input())
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, connectionOf(conn))
}

func (h *handler) deleteMCPServer(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.DeleteMCPServer(r.Context(), p, port.MCPServerID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

func (h *handler) connectMCPServer(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	conn, err := h.app.ConnectMCPServer(r.Context(), p, port.MCPServerID(r.PathValue("id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, connectionOf(conn))
}

func (h *handler) answerMCPElicitation(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in mcpElicitAnswerBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	if err := h.app.AnswerMCPElicitation(r.Context(), p, port.MCPElicitationID(r.PathValue("id")), port.MCPElicitAnswer(in)); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

func connectionOf(conn port.MCPConnection) mcpConnectionBody {
	return mcpConnectionBody{Server: mcpServerOf(conn.Server), SignInURL: conn.SignInURL}
}

// signInPage is the page the OAuth callback answers with: a person reads
// it in the browser the authorization server sent back.
var signInPage = template.Must(template.New("sign-in").Parse(`<!doctype html>
<html lang="en">
<meta charset="utf-8">
<title>{{.Title}}</title>
<h1>{{.Title}}</h1>
<p>{{.Text}}</p>
</html>
`))

type signInPageData struct {
	Title, Text string
}

// finishMCPSignIn completes an MCP server's OAuth sign-in from the
// authorization server's redirect, which carries no session: state names
// the sign-in.
func (h *handler) finishMCPSignIn(w nethttp.ResponseWriter, r *nethttp.Request) {
	q := r.URL.Query()
	failed := signInPageData{Title: "Sign-in failed", Text: "The sign-in did not complete. Start it again from the app."}

	if q.Has("error") || q.Get("state") == "" || q.Get("code") == "" {
		writeSignInPage(w, nethttp.StatusBadRequest, failed)

		return
	}

	server, err := h.app.FinishMCPSignIn(r.Context(), q.Get("state"), q.Get("code"))
	if err != nil {
		body := h.errorBody(r.Context(), err, w.Header().Get(requestIDHeader))
		writeSignInPage(w, statusOf(body.Code), failed)

		return
	}

	writeSignInPage(w, nethttp.StatusOK, signInPageData{
		Title: "Signed in",
		Text:  "The MCP server " + string(server.Name) + " is signed in, and your bots can use its tools. You may close this window.",
	})
}

// writeSignInPage answers with page, which runs nothing, loads nothing,
// tells no other site where it came from and stays in no cache.
func writeSignInPage(w nethttp.ResponseWriter, status int, page signInPageData) {
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Content-Security-Policy", "default-src 'none'")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Cache-Control", "no-store")
	w.WriteHeader(status)

	_ = signInPage.Execute(w, page)
}
