package http_test

import (
	"log/slog"
	nethttp "net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func mcpServerJSON(s port.MCPServer) map[string]any {
	return map[string]any{
		"id": string(s.ID), "name": string(s.Name),
		"transport": map[string]any{"kind": string(s.Transport.Kind), "url": s.Transport.URL},
		"auth":      map[string]any{"kind": string(s.Auth.Kind), "scopes": []any{s.Auth.Scopes[0]}},
		"enabled":   s.Enabled, "state": string(s.State),
		"tools": []any{map[string]any{
			"name": s.Tools[0].Name, "description": string(s.Tools[0].Description), "effect": string(s.Tools[0].Effect),
		}},
		"created_at": s.CreatedAt.UTC().Format(time.RFC3339Nano), "updated_at": s.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

// TestNew_mcpServerRoutes: each MCP server route, and the answer to an MCP
// question, hands its use case the server and input the request named, and
// answers with the server as docs/api.md shows it, times in UTC, and the
// sign-in URL of a connection.
func TestNew_mcpServerRoutes(t *testing.T) {
	t.Parallel()

	input := map[string]any{
		"name":      "github",
		"transport": map[string]any{"kind": "stdio", "command": []string{"npx", "server-github"}},
		"auth":      map[string]any{"kind": "bearer", "token_item": "item-1", "scopes": []string{"repo"}},
		"enabled":   true,
	}
	wantInput := port.MCPServerInput{
		Name:      "github",
		Transport: port.MCPTransport{Kind: port.TransportStdio, Command: []string{"npx", "server-github"}},
		Auth:      port.MCPAuth{Kind: port.AuthBearer, Token: "item-1", Scopes: []string{"repo"}},
		Enabled:   true,
	}

	cases := []struct {
		name, method, path string
		body               map[string]any
		wantStatus         int
		wantCall           func(p port.Principal) any
		want               func(f *fakeMCP) map[string]any
	}{
		{
			"list", "GET", "/v1/mcp-servers", nil, 200,
			func(p port.Principal) any { return mcpServerCall{p: p} },
			func(f *fakeMCP) map[string]any { return map[string]any{"servers": []any{mcpServerJSON(f.conn.Server)}} },
		},
		{
			"create", "POST", "/v1/mcp-servers", input, 201,
			func(p port.Principal) any { return createMCPServerCall{p, wantInput} }, connectionJSON,
		},
		{
			"update", "PUT", "/v1/mcp-servers/mcp-1", input, 200,
			func(p port.Principal) any { return updateMCPServerCall{p, "mcp-1", wantInput} }, connectionJSON,
		},
		{
			"delete", "DELETE", "/v1/mcp-servers/mcp-1", nil, 204,
			func(p port.Principal) any { return mcpServerCall{p, "mcp-1"} }, func(*fakeMCP) map[string]any { return nil },
		},
		{
			"connect", "POST", "/v1/mcp-servers/mcp-1/connect", nil, 200,
			func(p port.Principal) any { return mcpServerCall{p, "mcp-1"} }, connectionJSON,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()

			body := ""
			if tc.body != nil {
				body = jsonObject(t, tc.body)
			}

			r := newRequest(t, tc.method, tc.path, body)
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newAgentHandler(t, f, slog.New(slog.DiscardHandler)), r)
			if want := tc.want(f.fakeMCP); rec.Code != tc.wantStatus || !reflect.DeepEqual(got, want) {
				t.Errorf("answer %d %v, want %d %v", rec.Code, got, tc.wantStatus, want)
			}

			if calls := f.fakeMCP.recorded(); len(calls) != 1 || !reflect.DeepEqual(calls[0], tc.wantCall(f.principal)) {
				t.Errorf("the use cases got %+v, want %+v", calls, tc.wantCall(f.principal))
			}
		})
	}
}

func connectionJSON(f *fakeMCP) map[string]any {
	return map[string]any{"server": mcpServerJSON(f.conn.Server), "sign_in_url": f.conn.SignInURL}
}

// TestNew_mcpSignInNeedsTheOwnersSession: the redirect back from an
// authorization server carries no session, so it reaches no use case; the
// code it carries finishes a sign-in only when a signed-in client posts it,
// and the use case gets that client's principal with the state and code.
// A post without a session is refused before the use case too.
func TestNew_mcpSignInNeedsTheOwnersSession(t *testing.T) {
	t.Parallel()

	sessionless := []*nethttp.Request{
		newRequest(t, "GET", "/v1/mcp/oauth/callback?"+url.Values{"state": {"s1"}, "code": {"c1"}}.Encode(), ""),
		newRequest(t, "POST", "/v1/mcp/oauth/finish", `{"state":"s1","code":"c1"}`),
	}

	for _, r := range sessionless {
		f := newFakeApp()
		h := newAgentHandler(t, f, slog.New(slog.DiscardHandler))

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)

		if rec.Code < 400 || len(f.fakeMCP.recorded()) != 0 {
			t.Errorf("%s %s without a session: %d, calls %+v; want an error and no use case", r.Method, r.URL.Path, rec.Code, f.fakeMCP.recorded())
		}
	}

	f := newFakeApp()
	r := newRequest(t, "POST", "/v1/mcp/oauth/finish", `{"state":"s1","code":"c1"}`)
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	rec, got := serve(t, newAgentHandler(t, f, slog.New(slog.DiscardHandler)), r)
	if want := map[string]any{"server": mcpServerJSON(f.conn.Server)}; rec.Code != 200 || !reflect.DeepEqual(got, want) {
		t.Errorf("answer %d %v, want 200 %v", rec.Code, got, want)
	}

	if calls := f.fakeMCP.recorded(); len(calls) != 1 || calls[0] != (finishMCPSignInCall{f.principal, "s1", "c1"}) {
		t.Errorf("the use case got %+v, want one call with the session's principal, s1 and c1", calls)
	}
}
