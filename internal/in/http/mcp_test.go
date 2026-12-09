package http_test

import (
	"fmt"
	"io"
	"log/slog"
	nethttp "net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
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

// TestNew_mcpSignInCallback: the OAuth callback needs no session, hands the
// use case the state and code the redirect carried, and answers with a page
// that runs and loads nothing, in every outcome: 200 for a sign-in that
// completed, and 4xx for an error from the authorization server, a missing
// parameter, an unknown or used state, a lapsed sign-in and a refused code.
func TestNew_mcpSignInCallback(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		query      url.Values
		err        error
		wantStatus int
		wantCall   bool
	}{
		{"signed in", url.Values{"state": {"s1"}, "code": {"c1"}}, nil, 200, true},
		{"unknown state", url.Values{"state": {"s1"}, "code": {"c1"}}, fmt.Errorf("take: %w", port.ErrNotFound), 404, true},
		{"lapsed", url.Values{"state": {"s1"}, "code": {"c1"}}, fmt.Errorf("take: %w", port.ErrExpired), 410, true},
		{"refused code", url.Values{"state": {"s1"}, "code": {"c1"}}, fmt.Errorf("exchange: %w", port.ErrForbidden), 403, true},
		{"refused by the person", url.Values{"state": {"s1"}, "error": {"access_denied"}}, nil, 400, false},
		{"no code", url.Values{"state": {"s1"}}, nil, 400, false},
		{"no state", url.Values{"code": {"c1"}}, nil, 400, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			f.fakeMCP.err = tc.err

			rec, _ := serveRaw(t, newAgentHandler(t, f, slog.New(slog.DiscardHandler)),
				newRequest(t, "GET", "/v1/mcp/oauth/callback?"+tc.query.Encode(), ""))

			if rec.StatusCode != tc.wantStatus {
				t.Errorf("status %d, want %d", rec.StatusCode, tc.wantStatus)
			}

			for header, want := range map[string]string{
				"Content-Type":            "text/html; charset=utf-8",
				"Content-Security-Policy": "default-src 'none'",
				"X-Content-Type-Options":  "nosniff",
				"Referrer-Policy":         "no-referrer",
				"Cache-Control":           "no-store",
			} {
				if got := rec.Header.Get(header); got != want {
					t.Errorf("%s: %q, want %q", header, got, want)
				}
			}

			calls := f.fakeMCP.recorded()
			if wantCalls := map[bool]int{true: 1, false: 0}[tc.wantCall]; len(calls) != wantCalls {
				t.Fatalf("the use case was called %d times, want %d", len(calls), wantCalls)
			}

			if tc.wantCall && calls[0] != (finishMCPSignInCall{"s1", "c1"}) {
				t.Errorf("the use case got %+v", calls[0])
			}
		})
	}
}

// serveRaw serves r with h and returns the answer and its body as text.
func serveRaw(t *testing.T, h nethttp.Handler, r *nethttp.Request) (*nethttp.Response, string) {
	t.Helper()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	res := rec.Result()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(string(body), "<!doctype html>") {
		t.Errorf("the body is no HTML page: %q", body)
	}

	return res, string(body)
}
