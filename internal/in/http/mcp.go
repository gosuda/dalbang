package http

import (
	"encoding/json"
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

	// mcpHandoffBody is port.MCPHandoff: the secret is the one the landing
	// page gave the browser.
	mcpHandoffBody struct {
		State  string      `json:"state"`
		Secret port.Secret `json:"handoff"`
	}

	mcpElicitAnswerBody struct {
		Action  port.MCPElicitAction `json:"action"`
		Content json.RawMessage      `json:"content"`
	}
)

// inputOf is the input of the request r with body in, whose return_to
// query parameter says how a sign-in it starts hands its result back.
func (in mcpServerInputBody) inputOf(r *nethttp.Request) (port.MCPServerInput, error) {
	ret, err := returnParam(r, port.MCPReturnWeb)

	return port.MCPServerInput{
		Name:      in.Name,
		Transport: port.MCPTransport(in.Transport),
		Auth:      port.MCPAuth(in.Auth),
		Enabled:   in.Enabled,
		Return:    ret,
	}, err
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
		{nethttp.MethodGet, "/v1/mcp/oauth/callback", h.landMCPSignIn},
		{nethttp.MethodPost, "/v1/mcp/oauth/finish", h.authenticated(h.finishMCPSignIn)},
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

// returnParam reads the return_to query parameter of a request that may
// start a sign-in, which says how its redirect hands the result back: web
// when the request gives none.
func returnParam[R interface {
	~string
	Validate() error
}](r *nethttp.Request, web R) (R, error) {
	values := r.URL.Query()["return_to"]
	if len(values) == 0 {
		return web, nil
	}

	if len(values) > 1 {
		return "", &port.InvalidError{Field: "return_to", Reason: "must be given once"}
	}

	ret := R(values[0])

	return ret, ret.Validate()
}

func (h *handler) createMCPServer(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in mcpServerInputBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	input, err := in.inputOf(r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	conn, err := h.app.CreateMCPServer(r.Context(), p, input)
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

	input, err := in.inputOf(r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	conn, err := h.app.UpdateMCPServer(r.Context(), p, port.MCPServerID(r.PathValue("id")), input)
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
	ret, err := returnParam(r, port.MCPReturnWeb)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	conn, err := h.app.ConnectMCPServer(r.Context(), p, port.MCPServerID(r.PathValue("id")), ret)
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

// finishMCPSignIn completes a landed sign-in with the handoff that the
// landing page gave the browser, which a signed-in client of the same
// device took over.
func (h *handler) finishMCPSignIn(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in mcpHandoffBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	server, err := h.app.FinishMCPSignIn(r.Context(), p, port.MCPHandoff(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, mcpConnectionBody{Server: mcpServerOf(server)})
}
