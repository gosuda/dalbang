package mcp_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gosuda.org/dalbang/internal/out/mcp"
	"gosuda.org/dalbang/internal/port"
)

type echoArgs struct {
	Text string `json:"text"`
}

// testServer is an MCP server built with the SDK dalbang's client uses:
// echo reads only, in a closed world; write says nothing of itself; and
// picture answers with an image and structured content.
func testServer() *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	closed := false

	sdk.AddTool(s, &sdk.Tool{Name: "echo", Description: "Echoes text.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &closed}},
		func(_ context.Context, _ *sdk.CallToolRequest, a echoArgs) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "echo: " + a.Text}}}, nil, nil
		})
	sdk.AddTool(s, &sdk.Tool{Name: "write"},
		func(context.Context, *sdk.CallToolRequest, echoArgs) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "no such file"}}, IsError: true}, nil, nil
		})
	sdk.AddTool(s, &sdk.Tool{Name: "picture"},
		func(context.Context, *sdk.CallToolRequest, echoArgs) (*sdk.CallToolResult, map[string]int, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.ImageContent{Data: []byte("png!"), MIMEType: "image/png"}}}, map[string]int{"width": 3}, nil
		})

	return s
}

// endpoints returns a maker of endpoints of testServer over each
// transport, and a client that trusts the TLS servers. token, when set, is
// the bearer token each HTTP server requires, answering 401 without it. A
// stdio endpoint serves one connection, as each command in the guest does.
func endpoints(t *testing.T, token string) (*mcp.Client, map[string]func() port.MCPEndpoint) {
	t.Helper()

	s := testServer()
	getServer := func(*http.Request) *sdk.Server { return s }
	mux := http.NewServeMux()
	mux.Handle("/mcp", sdk.NewStreamableHTTPHandler(getServer, nil))
	mux.Handle("/sse", sdk.NewSSEHandler(getServer, nil))

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	secret := port.NewSecret([]byte(token))

	return mcp.New(ts.Client().Transport, "test"), map[string]func() port.MCPEndpoint{
		"streamable_http": func() port.MCPEndpoint {
			return port.MCPEndpoint{Transport: port.MCPTransport{Kind: port.TransportStreamableHTTP, URL: ts.URL + "/mcp"}, AccessToken: secret}
		},
		"sse": func() port.MCPEndpoint {
			return port.MCPEndpoint{Transport: port.MCPTransport{Kind: port.TransportSSE, URL: ts.URL + "/sse"}, AccessToken: secret}
		},
		"stdio": func() port.MCPEndpoint { return stdio(t, s) },
	}
}

// stdio serves s over a pair of pipes, as a command in the guest would over
// its input and output, and returns the endpoint that speaks to it.
func stdio(t *testing.T, s *sdk.Server) port.MCPEndpoint {
	t.Helper()

	toServer, fromClient := io.Pipe()
	fromServer, toClient := io.Pipe()

	ss, err := s.Connect(t.Context(), &sdk.IOTransport{Reader: toServer, Writer: toClient}, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = ss.Close() })

	return port.MCPEndpoint{Transport: port.MCPTransport{Kind: port.TransportStdio, Command: []string{"server"}}, Stdio: pipes{fromServer, fromClient}}
}

type pipes struct {
	*io.PipeReader
	w *io.PipeWriter
}

func (p pipes) Write(b []byte) (int, error) { return p.w.Write(b) }

func (p pipes) Close() error { return errors.Join(p.w.Close(), p.PipeReader.Close()) }

// TestClient_listsAndCallsOverEachTransport: over Streamable HTTP, SSE and
// stdio, the client lists the server's tools with the hints it gave and the
// specification's defaults for those it left out, and calls them: text
// comes back as it was, an error result is marked failed, and an image and
// structured content come back as text that names them.
func TestClient_listsAndCallsOverEachTransport(t *testing.T) {
	t.Parallel()

	for name := range map[string]bool{"streamable_http": true, "sse": true, "stdio": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, eps := endpoints(t, rand.Text())

			tools, err := c.ListMCPTools(t.Context(), eps[name]())
			if err != nil {
				t.Fatalf("ListMCPTools: %v", err)
			}

			wantListed(t, tools)

			for tool, want := range map[string]port.MCPResult{
				"echo":    {Text: "echo: hi"},
				"write":   {Text: "no such file", Failed: true},
				"picture": {Text: "[an image, image/png, 4 bytes, not shown]\n\nStructured content: {\"width\":3}"},
			} {
				got, err := c.CallMCPTool(t.Context(), eps[name](), tool, json.RawMessage(`{"text":"hi"}`))
				if err != nil || got != want {
					t.Errorf("CallMCPTool %s = %+v, %v; want %+v", tool, got, err, want)
				}
			}
		})
	}
}

// wantListed checks testServer's tools as listed: each with an object
// schema and no effect, and with the hints testServer gave or the defaults.
func wantListed(t *testing.T, tools []port.MCPTool) {
	t.Helper()

	hints := map[string]port.MCPToolHints{}
	for _, tool := range tools {
		hints[tool.Name] = tool.Hints

		var schema map[string]any
		if json.Unmarshal(tool.InputSchema, &schema) != nil || schema["type"] != "object" || tool.Effect != "" {
			t.Errorf("tool %s: schema %s, effect %q", tool.Name, tool.InputSchema, tool.Effect)
		}
	}

	want := map[string]port.MCPToolHints{
		"echo":    {ReadOnly: true, Destructive: true},
		"write":   {Destructive: true, OpenWorld: true},
		"picture": {Destructive: true, OpenWorld: true},
	}
	if fmt.Sprint(hints) != fmt.Sprint(want) {
		t.Errorf("hints %v, want %v", hints, want)
	}
}

// TestClient_unauthorized: an HTTP server that refuses the access token
// fails the connection with ErrMCPUnauthorized, over both HTTP transports.
func TestClient_unauthorized(t *testing.T) {
	t.Parallel()

	c, eps := endpoints(t, rand.Text())

	for _, name := range []string{"streamable_http", "sse"} {
		e := eps[name]()
		e.AccessToken = port.NewSecret([]byte(rand.Text()))

		if _, err := c.ListMCPTools(t.Context(), e); !errors.Is(err, port.ErrMCPUnauthorized) {
			t.Errorf("%s: ListMCPTools with a wrong token failed with %v, want ErrMCPUnauthorized", name, err)
		}
	}
}

// TestClient_tooManyTools: a server that lists more than MaxMCPTools tools
// fails the listing.
func TestClient_tooManyTools(t *testing.T) {
	t.Parallel()

	s := sdk.NewServer(&sdk.Implementation{Name: "big", Version: "1"}, nil)
	for i := range port.MaxMCPTools + 1 {
		sdk.AddTool(s, &sdk.Tool{Name: fmt.Sprintf("t%d", i)}, func(context.Context, *sdk.CallToolRequest, echoArgs) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{}, nil, nil
		})
	}

	_, err := mcp.New(http.DefaultTransport, "test").ListMCPTools(t.Context(), stdio(t, s))
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("ListMCPTools of %d tools failed with %v", port.MaxMCPTools+1, err)
	}
}
