package mcp_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gosuda.org/dalbang/internal/out/mcp"
	"gosuda.org/dalbang/internal/port"
)

// askingServer serves, over Streamable HTTP, a tool ask that asks the
// person a form question and then a URL question and answers with what it
// was told, and keeps whether each connection's client said it may ask.
type askingServer struct {
	mu sync.Mutex
	// +checklocks:mu
	mayAsk []bool
}

func (s *askingServer) server() *sdk.Server {
	srv := sdk.NewServer(&sdk.Implementation{Name: "asking", Version: "1"}, &sdk.ServerOptions{
		InitializedHandler: func(_ context.Context, req *sdk.InitializedRequest) {
			caps := req.Session.InitializeParams().Capabilities

			s.mu.Lock()
			defer s.mu.Unlock()

			s.mayAsk = append(s.mayAsk, caps.Elicitation != nil && caps.Elicitation.URL != nil && caps.Elicitation.Form != nil)
		},
	})

	sdk.AddTool(srv, &sdk.Tool{Name: "ask"}, func(ctx context.Context, req *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
		form, err := req.Session.Elicit(ctx, &sdk.ElicitParams{
			Mode: "form", Message: "Which repository?",
			RequestedSchema: json.RawMessage(`{"type":"object","properties":{"repo":{"type":"string"}},"required":["repo"]}`),
		})
		if err != nil {
			return nil, nil, err
		}

		page, err := req.Session.Elicit(ctx, &sdk.ElicitParams{Mode: "url", Message: "Connect your account.", URL: "https://example.com/connect", ElicitationID: rand.Text()})
		if err != nil {
			return nil, nil, err
		}

		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: form.Action + " " + form.Content["repo"].(string) + ", " + page.Action}}}, nil, nil
	})

	return srv
}

// TestClient_elicitation: over Streamable HTTP, without its standalone
// stream, the server's form and URL questions reach the endpoint's Elicit
// as they were asked, and its answers reach the server; the client says it
// may ask only on a connection whose endpoint answers.
func TestClient_elicitation(t *testing.T) {
	t.Parallel()

	s := &askingServer{}
	srv := s.server()
	ts := httptest.NewTLSServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, nil))
	t.Cleanup(ts.Close)

	c := mcp.New(ts.Client().Transport, "test")
	e := port.MCPEndpoint{Transport: port.MCPTransport{Kind: port.TransportStreamableHTTP, URL: ts.URL}}

	if _, err := c.ListMCPTools(t.Context(), e); err != nil {
		t.Fatal(err)
	}

	var asked []port.MCPElicitation

	e.Elicit = func(_ context.Context, ask port.MCPElicitation) (port.MCPElicitAnswer, error) {
		asked = append(asked, ask)
		if ask.Mode == port.ElicitForm {
			return port.MCPElicitAnswer{Action: port.ElicitAccept, Content: json.RawMessage(`{"repo":"gosuda/dalbang"}`)}, nil
		}

		return port.MCPElicitAnswer{Action: port.ElicitDecline}, nil
	}

	res, err := c.CallMCPTool(t.Context(), e, "ask", json.RawMessage(`{}`))
	if err != nil || res.Text != "accept gosuda/dalbang, decline" {
		t.Fatalf("CallMCPTool = %+v, %v; want the answers back", res, err)
	}

	wantAsked(t, asked)
	s.wantMayAskOnlyOnTheCall(t)
}

// wantAsked checks that Elicit got the server's two questions as asked.
func wantAsked(t *testing.T, asked []port.MCPElicitation) {
	t.Helper()

	if len(asked) != 2 || asked[0].Mode != port.ElicitForm || asked[0].Message != "Which repository?" || !json.Valid(asked[0].Fields) ||
		asked[1].Mode != port.ElicitURL || asked[1].URL != "https://example.com/connect" {
		t.Errorf("Elicit was asked %+v", asked)
	}
}

func (s *askingServer) wantMayAskOnlyOnTheCall(t *testing.T) {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.mayAsk) != 2 || s.mayAsk[0] || !s.mayAsk[1] {
		t.Errorf("the client said it may ask on %v of its connections, want only the call's", s.mayAsk)
	}
}
