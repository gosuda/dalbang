package http_test

import (
	"log/slog"
	"net/http/httptest"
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
		Return:    port.MCPReturnWeb,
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
			func(p port.Principal) any { return connectMCPServerCall{p, "mcp-1", port.MCPReturnWeb} }, connectionJSON,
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

// TestNew_mcpFinishNeedsTheOwnersSession: a finish without a session is
// refused before the use case; with one, the use case gets that client's
// principal with the state and the handoff secret the client posted, and
// the answer is the server alone.
func TestNew_mcpFinishNeedsTheOwnersSession(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	h := newAgentHandler(t, f, slog.New(slog.DiscardHandler))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newRequest(t, "POST", "/v1/mcp/oauth/finish", `{"state":"s1","handoff":"h1"}`))

	if rec.Code < 400 || len(f.fakeMCP.recorded()) != 0 {
		t.Errorf("a finish without a session: %d, calls %+v; want an error and no use case", rec.Code, f.fakeMCP.recorded())
	}

	r := newRequest(t, "POST", "/v1/mcp/oauth/finish", `{"state":"s1","handoff":"h1"}`)
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	rec, got := serve(t, h, r)
	if want := map[string]any{"server": mcpServerJSON(f.conn.Server)}; rec.Code != 200 || !reflect.DeepEqual(got, want) {
		t.Errorf("answer %d %v, want 200 %v", rec.Code, got, want)
	}

	if calls := f.fakeMCP.recorded(); len(calls) != 1 || calls[0] != (finishMCPSignInCall{f.principal, "s1", "h1"}) {
		t.Errorf("the use case got %+v, want one call with the session's principal, s1 and h1", calls)
	}
}

// TestNew_mcpFinishTakesOnlyAHandoff: the body of a finish is the state and
// the handoff and nothing else, so a client that posts the code, as the
// redirect of a sign-in once carried it to the client, reaches no use case.
func TestNew_mcpFinishTakesOnlyAHandoff(t *testing.T) {
	t.Parallel()

	for _, body := range []string{`{"state":"s1","code":"c1"}`, `{"state":"s1","handoff":"h1","code":"c1"}`, `{"state":"s1","handoff":7}`} {
		f := newFakeApp()
		r := newRequest(t, "POST", "/v1/mcp/oauth/finish", body)
		r.Header.Set("Authorization", "Bearer "+f.accessToken)

		rec, got := serve(t, newAgentHandler(t, f, slog.New(slog.DiscardHandler)), r)
		if rec.Code != 400 || got["code"] != "invalid" || len(f.fakeMCP.recorded()) != 0 {
			t.Errorf("the finish %s: %d %v, calls %+v; want invalid and no use case", body, rec.Code, got, f.fakeMCP.recorded())
		}
	}
}

var mcpStartInput = port.MCPServerInput{
	Name: "github", Transport: port.MCPTransport{Kind: port.TransportStreamableHTTP, URL: "https://mcp.example.com/mcp"},
	Auth: port.MCPAuth{Kind: port.AuthOAuth}, Enabled: true,
}

// mcpStart is a request that may start a sign-in, and the use case call it
// makes when the sign-in's return is ret.
type mcpStart struct {
	name, method, path, body string
	call                     func(p port.Principal, ret port.MCPReturn) any
}

func mcpStarts(t *testing.T) []mcpStart {
	t.Helper()

	input := jsonObject(t, map[string]any{
		"name": "github", "transport": map[string]any{"kind": "streamable_http", "url": "https://mcp.example.com/mcp"},
		"auth": map[string]any{"kind": "oauth"}, "enabled": true,
	})

	return []mcpStart{
		{"create", "POST", "/v1/mcp-servers", input, func(p port.Principal, ret port.MCPReturn) any {
			in := mcpStartInput
			in.Return = ret

			return createMCPServerCall{p, in}
		}},
		{"update", "PUT", "/v1/mcp-servers/mcp-1", input, func(p port.Principal, ret port.MCPReturn) any {
			in := mcpStartInput
			in.Return = ret

			return updateMCPServerCall{p, "mcp-1", in}
		}},
		{"connect", "POST", "/v1/mcp-servers/mcp-1/connect", "", func(p port.Principal, ret port.MCPReturn) any {
			return connectMCPServerCall{p, "mcp-1", ret}
		}},
	}
}

// TestNew_mcpStartsNameTheirReturn: each request that may start a sign-in
// says how its redirect hands the result back, by return_to: web when it
// gives none, or app.
func TestNew_mcpStartsNameTheirReturn(t *testing.T) {
	t.Parallel()

	for _, start := range mcpStarts(t) {
		for query, want := range map[string]port.MCPReturn{"": port.MCPReturnWeb, "?return_to=web": port.MCPReturnWeb, "?return_to=app": port.MCPReturnApp} {
			t.Run(start.name+query, func(t *testing.T) {
				t.Parallel()

				f := newFakeApp()
				r := newRequest(t, start.method, start.path+query, start.body)
				r.Header.Set("Authorization", "Bearer "+f.accessToken)

				rec, _ := serve(t, newAgentHandler(t, f, slog.New(slog.DiscardHandler)), r)
				calls := f.fakeMCP.recorded()

				if rec.Code >= 400 || len(calls) != 1 || !reflect.DeepEqual(calls[0], start.call(f.principal, want)) {
					t.Errorf("answer %d, calls %+v; want one call with the return %q", rec.Code, calls, want)
				}
			})
		}
	}
}

// TestNew_mcpStartsRefuseAReturnThatIsNoneOfWebAndApp: a return_to that is
// none of web and app, or given twice, is invalid, and starts nothing.
func TestNew_mcpStartsRefuseAReturnThatIsNoneOfWebAndApp(t *testing.T) {
	t.Parallel()

	for _, start := range mcpStarts(t) {
		for _, query := range []string{"?return_to=email", "?return_to=", "?return_to=app&return_to=web"} {
			t.Run(start.name+query, func(t *testing.T) {
				t.Parallel()

				f := newFakeApp()
				r := newRequest(t, start.method, start.path+query, start.body)
				r.Header.Set("Authorization", "Bearer "+f.accessToken)

				rec, got := serve(t, newAgentHandler(t, f, slog.New(slog.DiscardHandler)), r)
				if rec.Code != 400 || got["field"] != "return_to" || len(f.fakeMCP.recorded()) != 0 {
					t.Errorf("answer %d %v, calls %+v; want invalid return_to and no use case", rec.Code, got, f.fakeMCP.recorded())
				}
			})
		}
	}
}
