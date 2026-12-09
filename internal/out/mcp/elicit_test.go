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

	var refused bool

	sdk.AddTool(srv, &sdk.Tool{Name: "connect"}, func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, any, error) {
		if refused = !refused; refused {
			return nil, nil, sdk.URLElicitationRequiredError([]*sdk.ElicitParams{{Mode: "url", Message: "Sign in first.", URL: "https://example.com/sign-in", ElicitationID: rand.Text()}})
		}

		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "connected"}}}, nil, nil
	})

	sdk.AddTool(srv, &sdk.Tool{Name: "ask"}, func(ctx context.Context, req *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
		if res, ok := askInSession(ctx, req.Session); ok {
			return res, nil, nil
		}

		// The session speaks multi round-trip requests, which carry
		// questions in results.
		return askInRounds(req.Params), nil, nil
	})

	return srv
}

// TestClient_elicitation: over Streamable HTTP without its standalone
// stream, SSE and stdio, the server's form and URL questions reach the
// endpoint's Elicit as they were asked, and its answers reach the server; a
// call the server refuses until the person opens a page is made again once
// they did. The client says it may ask only on a connection whose endpoint
// answers.
func TestClient_elicitation(t *testing.T) {
	t.Parallel()

	for _, kind := range []port.MCPTransportKind{port.TransportStreamableHTTP, port.TransportSSE, port.TransportStdio} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()

			s := &askingServer{}
			c, connect := askingEndpoint(t, s.server(), kind)

			if _, err := c.ListMCPTools(t.Context(), connect()); err != nil {
				t.Fatal(err)
			}

			var asked []port.MCPElicitation

			e := connect()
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

			// Over stdio the client and server speak the 2026-07-28
			// protocol, which has no initialize handshake to read the
			// client's capabilities from.
			if kind != port.TransportStdio {
				s.wantMayAskOnlyOnTheCall(t)
			}

			wantCallAfterPage(t, c, connect())
		})
	}
}

// askingEndpoint serves srv over kind and returns a client of it and a
// maker of endpoints, each a connection of its own.
func askingEndpoint(t *testing.T, srv *sdk.Server, kind port.MCPTransportKind) (*mcp.Client, func() port.MCPEndpoint) {
	t.Helper()

	if kind == port.TransportStdio {
		return mcp.New(http.DefaultTransport, "test"), func() port.MCPEndpoint { return stdio(t, srv) }
	}

	handler := http.Handler(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, nil))
	if kind == port.TransportSSE {
		handler = sdk.NewSSEHandler(func(*http.Request) *sdk.Server { return srv }, nil)
	}

	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)

	return mcp.New(ts.Client().Transport, "test"), func() port.MCPEndpoint {
		return port.MCPEndpoint{Transport: port.MCPTransport{Kind: kind, URL: ts.URL}}
	}
}

// wantCallAfterPage calls connect, which the server refuses until the
// person opens its page, and checks the page reached Elicit and the call
// was made again once they did.
func wantCallAfterPage(t *testing.T, c *mcp.Client, e port.MCPEndpoint) {
	t.Helper()

	var pages []string

	e.Elicit = func(_ context.Context, ask port.MCPElicitation) (port.MCPElicitAnswer, error) {
		pages = append(pages, ask.URL)

		return port.MCPElicitAnswer{Action: port.ElicitAccept}, nil
	}

	res, err := c.CallMCPTool(t.Context(), e, "connect", json.RawMessage(`{}`))
	if err != nil || res.Text != "connected" || len(pages) != 1 || pages[0] != "https://example.com/sign-in" {
		t.Errorf("CallMCPTool connect = %+v, %v, after the pages %v; want it connected after the one page", res, err, pages)
	}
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

// askInSession asks the form question, then the page question, as
// requests of the session's own, and reports false when the session's
// protocol forbids them.
func askInSession(ctx context.Context, ss *sdk.ServerSession) (*sdk.CallToolResult, bool) {
	form, err := ss.Elicit(ctx, repoQuestion())
	if err != nil {
		return nil, false
	}

	page, err := ss.Elicit(ctx, pageQuestion())
	if err != nil {
		return nil, false
	}

	return answered(form, page), true
}

func repoQuestion() *sdk.ElicitParams {
	return &sdk.ElicitParams{
		Mode: "form", Message: "Which repository?",
		RequestedSchema: json.RawMessage(`{"type":"object","properties":{"repo":{"type":"string"}},"required":["repo"]}`),
	}
}

func pageQuestion() *sdk.ElicitParams {
	return &sdk.ElicitParams{Mode: "url", Message: "Connect your account.", URL: "https://example.com/connect", ElicitationID: "connect"}
}

// askInRounds asks the form question, then the page question, one round
// each, and answers once both are answered; the form's answer waits in the
// request state.
func askInRounds(p *sdk.CallToolParamsRaw) *sdk.CallToolResult {
	form, _ := p.InputResponses["form"].(*sdk.ElicitResult)
	page, _ := p.InputResponses["page"].(*sdk.ElicitResult)

	switch {
	case form != nil:
		state, _ := json.Marshal(form)

		return &sdk.CallToolResult{InputRequests: sdk.InputRequestMap{"page": pageQuestion()}, RequestState: string(state)}
	case page != nil:
		var told sdk.ElicitResult
		_ = json.Unmarshal([]byte(p.RequestState), &told)

		return answered(&told, page)
	default:
		return &sdk.CallToolResult{InputRequests: sdk.InputRequestMap{"form": repoQuestion()}}
	}
}

func answered(form, page *sdk.ElicitResult) *sdk.CallToolResult {
	repo, _ := form.Content["repo"].(string)

	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: form.Action + " " + repo + ", " + page.Action}}}
}
