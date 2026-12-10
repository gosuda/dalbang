package port

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// MCPEndpoint is how one connection reaches an MCP server.
type MCPEndpoint struct {
	Transport MCPTransport
	// AccessToken, when set, goes as an Authorization Bearer header on each
	// request to the origin of Transport.URL, and on no other request.
	AccessToken Secret
	// Stdio is the standard output, to read, and standard input, to write,
	// of the server's command running in the guest, for TransportStdio.
	// Close ends the command's input.
	Stdio io.ReadWriteCloser
	// Elicit, when set, answers each question the server asks during the
	// connection, and the client tells the server it may ask, in form and
	// URL modes; nil, it may not.
	Elicit func(ctx context.Context, ask MCPElicitation) (MCPElicitAnswer, error)
}

// MCPResult is what one tool call returned, all of it from the server.
type MCPResult struct {
	// Text is every part of the result as text: text as it came, structured
	// content as JSON, and for a part that is not text, such as an image,
	// a line that names its kind and size. It may be cut, but only past its
	// first MiB.
	Text UntrustedText
	// Failed marks a result the server reported as an error.
	Failed bool
}

// ErrMCPUnauthorized means an MCP server refused a connection for want of a
// working access token: its owner signs in again.
var ErrMCPUnauthorized = errors.New("the MCP server refused the connection's credentials")

// MCPClient connects to MCP servers, implemented by internal/out/mcp. Each
// call is one connection, closed before it returns, so a server keeps no
// session from one call to the next. A failure to reach or speak with the
// server is an error that says how, in words a person reads.
type MCPClient interface {
	// ListMCPTools returns the tools e's server lists, with Effect unset. A
	// tool whose input schema is not a JSON object schema is left out, and
	// more than MaxMCPTools tools fail.
	ListMCPTools(ctx context.Context, e MCPEndpoint) ([]MCPTool, error)

	// CallMCPTool calls tool with args, a JSON object.
	CallMCPTool(ctx context.Context, e MCPEndpoint, tool string, args json.RawMessage) (MCPResult, error)
}

// MCPAuthServer is the authorization server of an MCP server, as its
// protected resource metadata (RFC 9728) and the authorization server's own
// metadata (RFC 8414) describe it.
type MCPAuthServer struct {
	Issuer string
	// Resource is the MCP server's resource identifier, sent as the resource
	// indicator (RFC 8707) of every authorization and token request.
	Resource string
	// Scopes are the scopes the protected resource names, asked for when
	// the owner names none.
	Scopes                []string
	AuthorizationEndpoint string
	TokenEndpoint         string
	// RegistrationEndpoint is empty when the server offers no dynamic
	// client registration.
	RegistrationEndpoint string
}

// MCPOAuthClient is a client an authorization server registered.
type MCPOAuthClient struct {
	ID string
	// Secret is empty for a public client.
	Secret Secret
}

// MCPTokens are what a token request returned.
type MCPTokens struct {
	Access Secret
	// Refresh is empty when the server issued none.
	Refresh Secret
	// Expiry is when Access expires, zero when the server did not say.
	Expiry time.Time
}

// MCPAuthorization is one authorization request of Client at AuthServer:
// what the person's browser carries there, and the PKCE verifier its code
// is exchanged with.
type MCPAuthorization struct {
	AuthServer  MCPAuthServer
	Client      MCPOAuthClient
	State       string
	Verifier    string
	RedirectURI string
	Scopes      []string
}

// ErrMCPGrantRefused means an authorization server refused a code or a
// refresh token (invalid_grant): its owner signs in again.
var ErrMCPGrantRefused = errors.New("the authorization server refused the grant")

// MCPOAuth signs in to MCP servers by OAuth 2.1 with PKCE, implemented by
// internal/out/mcp.
type MCPOAuth interface {
	// DiscoverMCPAuth finds the authorization server of the MCP server at
	// serverURL and checks it supports PKCE with S256.
	DiscoverMCPAuth(ctx context.Context, serverURL string) (MCPAuthServer, error)

	// RegisterMCPClient registers a client with as by dynamic client
	// registration (RFC 7591), whose one redirect URI is redirectURI.
	RegisterMCPClient(ctx context.Context, as MCPAuthServer, redirectURI string) (MCPOAuthClient, error)

	// MCPSignInURL returns the URL of the authorization request req, with
	// the S256 challenge of its verifier.
	MCPSignInURL(req MCPAuthorization) string

	// ExchangeMCPCode exchanges code, from the redirect after req, for
	// tokens. A code the authorization server refuses fails with
	// ErrMCPGrantRefused.
	ExchangeMCPCode(ctx context.Context, req MCPAuthorization, code string) (MCPTokens, error)

	// RefreshMCPTokens trades refresh for new tokens, which keep refresh when
	// as issues no new refresh token. A refresh token as refuses fails with
	// ErrMCPGrantRefused.
	RefreshMCPTokens(ctx context.Context, as MCPAuthServer, client MCPOAuthClient, refresh Secret) (MCPTokens, error)
}
