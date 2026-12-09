// Package mcp is dalbang's MCP client: it connects to MCP servers over
// Streamable HTTP, HTTP with Server-Sent Events, or a command's standard
// input and output, lists and calls their tools, and signs in to them by
// OAuth 2.1 with PKCE. It hides the MCP SDK, the wire forms of tools and
// results, and the OAuth discovery, registration and token requests.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/port"
)

const (
	// maxResultBytes caps the text of one result, a long log's worth of
	// pages; the app cuts it further for the model.
	maxResultBytes = 1 << 20
	// requestTimeout bounds one OAuth request and the wait for the headers
	// of an MCP request's answer, which streams for as long as its call
	// runs.
	requestTimeout = 30 * time.Second
)

// Client is a port.MCPClient and a port.MCPOAuth on an HTTP transport. It
// never follows a redirect of an OAuth request, so each request goes where
// the metadata named.
type Client struct {
	base    http.RoundTripper
	version string
	// plain makes the OAuth requests, which carry no access token.
	plain *http.Client
}

var (
	_ port.MCPClient = (*Client)(nil)
	_ port.MCPOAuth  = (*Client)(nil)
)

// Transport returns the HTTP transport of a Client that reaches public
// addresses only, through d, and never a proxy, whose connection the
// address checks would not guard.
func Transport(d egress.Dialer) *http.Transport {
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            d.DialContext,
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    requestTimeout,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

// New returns a Client that sends its HTTP requests with base, which
// decides where a request may go, and names itself dalbang version.
func New(base http.RoundTripper, version string) *Client {
	return &Client{
		base:    base,
		version: version,
		plain: &http.Client{
			Transport:     base,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       requestTimeout,
		},
	}
}

// ListMCPTools lists the tools of e's server.
func (c *Client) ListMCPTools(ctx context.Context, e port.MCPEndpoint) ([]port.MCPTool, error) {
	var tools []port.MCPTool

	err := c.session(ctx, e, func(cs *sdk.ClientSession) error {
		for t, err := range cs.Tools(ctx, nil) {
			if err != nil {
				return fmt.Errorf("list the tools: %w", err)
			}

			if len(tools) == port.MaxMCPTools {
				return fmt.Errorf("the server lists more than %d tools", port.MaxMCPTools)
			}

			if tool, ok := toolOf(t); ok {
				tools = append(tools, tool)
			}
		}

		return nil
	})

	return tools, err
}

// CallMCPTool calls tool on e's server.
func (c *Client) CallMCPTool(ctx context.Context, e port.MCPEndpoint, tool string, args json.RawMessage) (port.MCPResult, error) {
	var res port.MCPResult

	err := c.session(ctx, e, func(cs *sdk.ClientSession) error {
		params := &sdk.CallToolParams{Name: tool, Arguments: args}

		out, err := cs.CallTool(ctx, params)
		if pages, ok := urlsRequired(err); ok && e.Elicit != nil && openedAll(ctx, e, pages) {
			out, err = cs.CallTool(ctx, params)
		}

		if err != nil {
			return fmt.Errorf("call %s: %w", tool, err)
		}

		res = port.MCPResult{Text: port.UntrustedText(resultText(out)), Failed: out.IsError}

		return nil
	})

	return res, err
}

// session connects to e's server, runs use and closes the connection. A
// connection whose server answered 401 fails with port.ErrMCPUnauthorized.
func (c *Client) session(ctx context.Context, e port.MCPEndpoint, use func(cs *sdk.ClientSession) error) error {
	var refused atomic.Bool

	t, err := c.transport(e, &refused)
	if err != nil {
		return err
	}

	client := sdk.NewClient(&sdk.Implementation{Name: "dalbang", Version: c.version}, clientOptions(e))

	cs, err := client.Connect(ctx, t, nil)
	if err == nil {
		err = use(cs)
		err = errors.Join(err, closeErr(cs.Close()))
	} else {
		err = fmt.Errorf("connect: %w", err)
	}

	if err != nil && refused.Load() {
		return fmt.Errorf("%w: %w", port.ErrMCPUnauthorized, err)
	}

	return err
}

// urlsRequired returns the URL questions of a call that err refused
// until the person answers them.
func urlsRequired(err error) ([]*sdk.ElicitParams, bool) {
	pages, ok, parseErr := sdk.ParseURLElicitationRequiredError(err)

	return pages, ok && parseErr == nil
}

// openedAll puts each of pages to e's Elicit, and reports whether the
// person accepted every one, so the call is worth making again.
func openedAll(ctx context.Context, e port.MCPEndpoint, pages []*sdk.ElicitParams) bool {
	for _, p := range pages {
		answer, err := e.Elicit(ctx, port.MCPElicitation{Mode: port.ElicitURL, Message: port.UntrustedText(p.Message), URL: p.URL})
		if err != nil || answer.Action != port.ElicitAccept {
			return false
		}
	}

	return true
}

// clientOptions advertises no capability but elicitation, in form and URL
// modes, and that only when e answers questions.
func clientOptions(e port.MCPEndpoint) *sdk.ClientOptions {
	opts := &sdk.ClientOptions{Capabilities: &sdk.ClientCapabilities{}}
	if e.Elicit == nil {
		return opts
	}

	opts.Capabilities.Elicitation = &sdk.ElicitationCapabilities{Form: &sdk.FormElicitationCapabilities{}, URL: &sdk.URLElicitationCapabilities{}}
	opts.ElicitationHandler = func(ctx context.Context, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		ask, err := elicitationOf(req.Params)
		if err != nil {
			return nil, err
		}

		answer, err := e.Elicit(ctx, ask)
		if err != nil {
			return nil, err
		}

		res := &sdk.ElicitResult{Action: string(answer.Action)}
		if len(answer.Content) > 0 {
			err = json.Unmarshal(answer.Content, &res.Content)
		}

		return res, err
	}

	return opts
}

// elicitationOf is the question p asks, in form mode when it names none.
func elicitationOf(p *sdk.ElicitParams) (port.MCPElicitation, error) {
	ask := port.MCPElicitation{Mode: port.ElicitForm, Message: port.UntrustedText(p.Message), URL: p.URL}
	if p.Mode == string(port.ElicitURL) {
		ask.Mode = port.ElicitURL

		return ask, nil
	}

	fields, err := json.Marshal(p.RequestedSchema)
	ask.Fields = fields

	return ask, err
}

// closeErr drops the error of closing a connection whose server already
// ended it, which a stdio server does when its input ends.
func closeErr(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
		return nil
	}

	return err
}

func (c *Client) transport(e port.MCPEndpoint, refused *atomic.Bool) (sdk.Transport, error) {
	if !e.Transport.Remote() {
		if e.Stdio == nil {
			return nil, errors.New("a stdio server needs its command's input and output")
		}

		return &sdk.IOTransport{Reader: e.Stdio, Writer: e.Stdio}, nil
	}

	u, err := url.Parse(e.Transport.URL)
	if err != nil {
		return nil, fmt.Errorf("the server URL: %w", err)
	}

	hc := &http.Client{Transport: &bearer{next: c.base, origin: originOf(u), token: e.AccessToken, refused: refused}}

	if e.Transport.Kind == port.TransportSSE {
		return &sdk.SSEClientTransport{Endpoint: e.Transport.URL, HTTPClient: hc}, nil
	}

	return &sdk.StreamableClientTransport{Endpoint: e.Transport.URL, HTTPClient: hc, MaxRetries: -1, DisableStandaloneSSE: true}, nil
}

// bearer sends token as an Authorization Bearer header on each request to
// origin, and on no other, and notes a 401 answer.
type bearer struct {
	next    http.RoundTripper
	origin  string
	token   port.Secret
	refused *atomic.Bool
}

func (b *bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	if !b.token.IsZero() && originOf(req.URL) == b.origin {
		req = req.Clone(req.Context())
		_ = b.token.Use(func(v []byte) error {
			req.Header.Set("Authorization", "Bearer "+string(v))

			return nil
		})
	}

	resp, err := b.next.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		b.refused.Store(true)
	}

	return resp, err
}

// originOf returns u's origin as scheme://host[:port], in lowercase.
func originOf(u *url.URL) string {
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// toolOf returns the tool t lists, false when its input schema is not a
// JSON object schema. A hint the server leaves out takes the default the
// MCP specification gives it.
func toolOf(t *sdk.Tool) (port.MCPTool, bool) {
	schema, err := json.Marshal(t.InputSchema)
	if err != nil {
		return port.MCPTool{}, false
	}

	var shape struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(schema, &shape) != nil || shape.Type != "object" {
		return port.MCPTool{}, false
	}

	hints := port.MCPToolHints{Destructive: true, OpenWorld: true}
	if a := t.Annotations; a != nil {
		hints.ReadOnly, hints.Idempotent = a.ReadOnlyHint, a.IdempotentHint
		if a.DestructiveHint != nil {
			hints.Destructive = *a.DestructiveHint
		}

		if a.OpenWorldHint != nil {
			hints.OpenWorld = *a.OpenWorldHint
		}
	}

	return port.MCPTool{Name: t.Name, Description: port.UntrustedText(t.Description), InputSchema: schema, Hints: hints}, true
}

// resultText returns every part of res as text, one part a paragraph, cut
// at maxResultBytes.
func resultText(res *sdk.CallToolResult) string {
	parts := make([]string, 0, len(res.Content)+1)
	for _, c := range res.Content {
		parts = append(parts, partText(c))
	}

	if res.StructuredContent != nil {
		if b, err := json.Marshal(res.StructuredContent); err == nil {
			parts = append(parts, "Structured content: "+string(b))
		}
	}

	text := strings.Join(parts, "\n\n")
	if len(text) > maxResultBytes {
		text = text[:maxResultBytes] + "\n[the rest of the result was cut]"
	}

	return text
}

func partText(c sdk.Content) string {
	switch c := c.(type) {
	case *sdk.TextContent:
		return c.Text
	case *sdk.ImageContent:
		return fmt.Sprintf("[an image, %s, %d bytes, not shown]", c.MIMEType, len(c.Data))
	case *sdk.AudioContent:
		return fmt.Sprintf("[audio, %s, %d bytes, not shown]", c.MIMEType, len(c.Data))
	case *sdk.ResourceLink:
		return fmt.Sprintf("[a link to the resource %q at %s]", c.Name, c.URI)
	case *sdk.EmbeddedResource:
		if r := c.Resource; r != nil && r.Blob == nil {
			return fmt.Sprintf("[the resource %s]\n%s", r.URI, r.Text)
		} else if r != nil {
			return fmt.Sprintf("[the resource %s, %s, %d bytes, not shown]", r.URI, r.MIMEType, len(r.Blob))
		}

		return "[an empty resource]"
	default:
		return fmt.Sprintf("[a part of kind %T, not shown]", c)
	}
}
