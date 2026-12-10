package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeMCP is a port.MCPServers and MCPConnections whose answers each test
// sets. Every use case records its call.
type fakeMCP struct {
	conn port.MCPConnection
	// err fails every use case.
	err error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

type (
	createMCPServerCall struct {
		p  port.Principal
		in port.MCPServerInput
	}
	updateMCPServerCall struct {
		p  port.Principal
		id port.MCPServerID
		in port.MCPServerInput
	}
	mcpServerCall struct {
		p  port.Principal
		id port.MCPServerID
	}
	finishMCPSignInCall struct {
		p           port.Principal
		state, code string
	}
	answerMCPElicitationCall struct {
		p  port.Principal
		id port.MCPElicitationID
		a  string
	}
)

func newFakeMCP() *fakeMCP {
	created := time.Date(2026, 12, 9, 18, 30, 0, 0, seoul)

	return &fakeMCP{conn: port.MCPConnection{
		Server: port.MCPServer{
			ID: "mcp-1", Name: "github", Enabled: true, State: port.MCPNeedsSignIn,
			Transport: port.MCPTransport{Kind: port.TransportStreamableHTTP, URL: "https://mcp.example.com/mcp"},
			Auth:      port.MCPAuth{Kind: port.AuthOAuth, Scopes: []string{"repo"}},
			Tools: []port.MCPTool{{
				Name: "search_issues", Description: "Searches issues.", Effect: port.EffectExternal,
				InputSchema: []byte(`{"type":"object"}`), Hints: port.MCPToolHints{ReadOnly: true},
			}},
			CreatedAt: created, UpdatedAt: created.Add(time.Minute),
		},
		SignInURL: "https://auth.example.com/authorize?state=s",
	}}
}

func (f *fakeMCP) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeMCP) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeMCP) ListMCPServers(_ context.Context, p port.Principal) ([]port.MCPServer, error) {
	f.record(mcpServerCall{p: p})

	return []port.MCPServer{f.conn.Server}, f.err
}

func (f *fakeMCP) CreateMCPServer(_ context.Context, p port.Principal, in port.MCPServerInput) (port.MCPConnection, error) {
	f.record(createMCPServerCall{p, in})

	return f.conn, f.err
}

func (f *fakeMCP) UpdateMCPServer(_ context.Context, p port.Principal, id port.MCPServerID, in port.MCPServerInput) (port.MCPConnection, error) {
	f.record(updateMCPServerCall{p, id, in})

	return f.conn, f.err
}

func (f *fakeMCP) DeleteMCPServer(_ context.Context, p port.Principal, id port.MCPServerID) error {
	f.record(mcpServerCall{p, id})

	return f.err
}

func (f *fakeMCP) ConnectMCPServer(_ context.Context, p port.Principal, id port.MCPServerID) (port.MCPConnection, error) {
	f.record(mcpServerCall{p, id})

	return f.conn, f.err
}

func (f *fakeMCP) FinishMCPSignIn(_ context.Context, p port.Principal, state, code string) (port.MCPServer, error) {
	f.record(finishMCPSignInCall{p, state, code})

	return f.conn.Server, f.err
}

func (f *fakeMCP) AnswerMCPElicitation(_ context.Context, p port.Principal, id port.MCPElicitationID, a port.MCPElicitAnswer) error {
	f.record(answerMCPElicitationCall{p, id, string(a.Action) + " " + string(a.Content)})

	return f.err
}
