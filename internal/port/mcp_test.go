package port_test

import (
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestMCPToolName_fitsAToolName: a model calls an MCP tool by a name that
// carries its server, within the 64 bytes and the characters a tool name
// may have.
func TestMCPToolName_fitsAToolName(t *testing.T) {
	cases := []struct {
		tool string
		want port.ToolName
		ok   bool
	}{
		{"search_issues", "mcp_github_search_issues", true},
		{"get-file", "mcp_github_get-file", true},
		{strings.Repeat("a", 64-len("mcp_github_")), port.ToolName("mcp_github_" + strings.Repeat("a", 64-len("mcp_github_"))), true},
		{strings.Repeat("a", 65-len("mcp_github_")), "", false},
		{"search issues", "", false},
		{"search.issues", "", false},
		{"", "", false},
	}

	for _, tc := range cases {
		got, ok := port.MCPToolName("github", tc.tool)
		if ok != tc.ok || ok && got != tc.want {
			t.Errorf("MCPToolName(github, %q) = %q, %v; want %q, %v", tc.tool, got, ok, tc.want, tc.ok)
		}
	}
}

// TestMCPServerInput_Validate: each transport takes only its own address,
// and only a remote server signs in.
func TestMCPServerInput_Validate(t *testing.T) {
	https := port.MCPTransport{Kind: port.TransportStreamableHTTP, URL: "https://mcp.example.com/mcp"}
	stdio := port.MCPTransport{Kind: port.TransportStdio, Command: []string{"npx", "-y", "@modelcontextprotocol/server-filesystem", "/workspace"}}
	none := port.MCPAuth{Kind: port.AuthNone}

	cases := []struct {
		in    port.MCPServerInput
		field string
	}{
		{port.MCPServerInput{Name: "github", Transport: https, Auth: port.MCPAuth{Kind: port.AuthOAuth, Scopes: []string{"repo"}}}, ""},
		{port.MCPServerInput{Name: "github", Transport: https, Auth: port.MCPAuth{Kind: port.AuthBearer, Token: "item-1"}}, ""},
		{port.MCPServerInput{Name: "files", Transport: stdio, Auth: none}, ""},
		{port.MCPServerInput{Name: "GitHub", Transport: https, Auth: none}, "name"},
		{port.MCPServerInput{Name: "averyverylongname", Transport: https, Auth: none}, "name"},
		{port.MCPServerInput{Name: "github", Transport: port.MCPTransport{Kind: port.TransportSSE, URL: "http://mcp.example.com"}, Auth: none}, "transport.url"},
		{port.MCPServerInput{Name: "github", Transport: port.MCPTransport{Kind: port.TransportSSE, URL: https.URL, Command: stdio.Command}, Auth: none}, "transport.command"},
		{port.MCPServerInput{Name: "files", Transport: port.MCPTransport{Kind: port.TransportStdio, URL: https.URL, Command: stdio.Command}, Auth: none}, "transport.url"},
		{port.MCPServerInput{Name: "files", Transport: port.MCPTransport{Kind: port.TransportStdio}, Auth: none}, "transport.command"},
		{port.MCPServerInput{Name: "files", Transport: port.MCPTransport{Kind: port.TransportStdio, Command: []string{"sh", "-c", "a\nb"}}, Auth: none}, "transport.command"},
		{port.MCPServerInput{Name: "files", Transport: port.MCPTransport{Kind: "websocket"}, Auth: none}, "transport.kind"},
		{port.MCPServerInput{Name: "files", Transport: stdio, Auth: port.MCPAuth{Kind: port.AuthBearer, Token: "item-1"}}, "auth.kind"},
		{port.MCPServerInput{Name: "github", Transport: https, Auth: port.MCPAuth{Kind: port.AuthBearer}}, "auth.token_item"},
		{port.MCPServerInput{Name: "github", Transport: https, Auth: port.MCPAuth{Kind: port.AuthOAuth, Token: "item-1"}}, "auth.token_item"},
		{port.MCPServerInput{Name: "github", Transport: https, Auth: port.MCPAuth{Kind: port.AuthNone, Scopes: []string{"repo"}}}, "auth.scopes"},
		{port.MCPServerInput{Name: "github", Transport: https, Auth: port.MCPAuth{Kind: port.AuthOAuth, Scopes: []string{"repo read"}}}, "auth.scopes"},
		{port.MCPServerInput{Name: "github", Transport: https, Auth: port.MCPAuth{Kind: "basic"}}, "auth.kind"},
	}

	for _, tc := range cases {
		in := tc.in
		in.Return = port.MCPReturnWeb

		checkField(t, in.Validate(), tc.field)
	}

	for _, ret := range []port.MCPReturn{"", "email", "Web"} {
		in := port.MCPServerInput{Name: "github", Transport: https, Auth: none, Return: ret}
		checkField(t, in.Validate(), "return_to")
	}

	in := port.MCPServerInput{Name: "github", Transport: https, Auth: none, Return: port.MCPReturnApp}
	checkField(t, in.Validate(), "")
}

// TestMCPServer_Check: storage keeps a server whose problem goes with a
// failure and whose tools carry the effect MCPToolEffect gives, so no
// stored tool runs under a lower class than its server's transport allows.
func TestMCPServer_Check(t *testing.T) {
	https := port.MCPTransport{Kind: port.TransportStreamableHTTP, URL: "https://mcp.example.com/mcp"}
	readOnly := port.MCPToolHints{ReadOnly: true}
	server := func(change func(*port.MCPServer)) port.MCPServer {
		s := port.MCPServer{
			Name: "github", Transport: https, Auth: port.MCPAuth{Kind: port.AuthNone}, State: port.MCPReady,
			Tools: []port.MCPTool{{Name: "search", Hints: readOnly, Effect: port.EffectExternal}},
		}
		change(&s)

		return s
	}

	cases := []struct {
		name string
		s    port.MCPServer
		ok   bool
	}{
		{"ready", server(func(*port.MCPServer) {}), true},
		{"failed with its problem", server(func(s *port.MCPServer) { s.State, s.Problem = port.MCPFailed, "answered 401" }), true},
		{"needs sign-in", server(func(s *port.MCPServer) { s.State = port.MCPNeedsSignIn }), true},
		{"failed without a problem", server(func(s *port.MCPServer) { s.State = port.MCPFailed }), false},
		{"a problem while ready", server(func(s *port.MCPServer) { s.Problem = "answered 401" }), false},
		{"an unknown state", server(func(s *port.MCPServer) { s.State = "asleep" }), false},
		{"a lowered effect", server(func(s *port.MCPServer) { s.Tools[0].Effect = port.EffectRead }), false},
		{"an invalid name", server(func(s *port.MCPServer) { s.Name = "" }), false},
	}

	for _, tc := range cases {
		if err := tc.s.Check(); (err == nil) != tc.ok {
			t.Errorf("%s: Check() = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

// TestMCPToolName_aRuleCanNameIt: every name MCPToolName gives a tool can
// be the tool of a rule scope, so Always allow can cover an MCP tool, and a
// name with any other character still cannot.
func TestMCPToolName_aRuleCanNameIt(t *testing.T) {
	for _, tool := range []string{"search_issues", "getIssue", "list-repos", "A_b-9"} {
		name, ok := port.MCPToolName("github", tool)
		if err := (port.RuleScope{Tool: name}).Validate(); !ok || err != nil {
			t.Errorf("tool %q: MCPToolName %q (%v), and a rule naming it fails with %v", tool, name, ok, err)
		}
	}

	for _, name := range []port.ToolName{"mcp_github_a.b", "mcp_github_a b", "mcp_github_é"} {
		if (port.RuleScope{Tool: name}).Validate() == nil {
			t.Errorf("a rule names the tool %q", name)
		}
	}
}
