package port

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// MCPServerID identifies an MCP server an account connected; like every ID
// here it is opaque.
type MCPServerID string

// MCPServerName names an MCP server in its owner's list and in the names of
// its tools as a model sees them: lowercase letters and digits, at most 16
// bytes, unique per owner.
type MCPServerName string

const maxMCPServerNameBytes = 16

// Validate accepts a name such as github.
func (n MCPServerName) Validate() error {
	if n == "" || len(n) > maxMCPServerNameBytes || strings.ContainsFunc(string(n), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) {
		return &InvalidError{Field: "name", Reason: "must be 1 to 16 lowercase letters and digits, such as github"}
	}

	return nil
}

// MCPToolName returns the name a model calls tool of server by,
// mcp_<server>_<tool>, and false when tool's name cannot be one: a tool name
// of letters, digits, '_' and '-' that keeps the whole within the 64 bytes
// a tool name may have.
func MCPToolName(server MCPServerName, tool string) (ToolName, bool) {
	name := "mcp_" + string(server) + "_" + tool
	valid := tool != "" && len(name) <= maxToolNameBytes &&
		!strings.ContainsFunc(tool, func(r rune) bool { return !isASCIIAlnum(r) && r != '_' && r != '-' })

	return ToolName(name), valid
}

// MCPTransportKind names how the server reaches an MCP server.
type MCPTransportKind string

const (
	// TransportStreamableHTTP: the Streamable HTTP transport, at URL.
	TransportStreamableHTTP MCPTransportKind = "streamable_http"
	// TransportSSE: the HTTP with Server-Sent Events transport, at URL.
	TransportSSE MCPTransportKind = "sse"
	// TransportStdio: Command runs on the account's computer through exec,
	// speaking MCP on its standard input and output.
	TransportStdio MCPTransportKind = "stdio"
)

// MCPTransport is how to reach one MCP server: a URL for the HTTP
// transports, a command for stdio.
type MCPTransport struct {
	Kind MCPTransportKind `json:"kind"`
	URL  string           `json:"url,omitempty"`
	// Command is the program and its arguments, run without a shell.
	Command []string `json:"command,omitempty"`
}

const (
	maxCommandArgs     = 64
	maxCommandArgBytes = 4096
	maxMCPScopes       = 32
	maxMCPScopeBytes   = 256
)

// MaxMCPTools is the most tools an MCP server may list.
const MaxMCPTools = 128

// Validate accepts an https URL for the HTTP transports and a command of 1
// to 64 arguments for stdio, never both.
func (t MCPTransport) Validate() error {
	switch t.Kind {
	case TransportStreamableHTTP, TransportSSE:
		if len(t.Command) > 0 {
			return &InvalidError{Field: "transport.command", Reason: "only stdio runs a command"}
		}

		return CheckHTTPSURL("transport.url", t.URL)
	case TransportStdio:
		if t.URL != "" {
			return &InvalidError{Field: "transport.url", Reason: "stdio has no URL"}
		}

		if len(t.Command) == 0 || len(t.Command) > maxCommandArgs || t.Command[0] == "" ||
			slices.ContainsFunc(t.Command, func(arg string) bool {
				return len(arg) > maxCommandArgBytes || checkText("", arg, maxCommandArgBytes) != nil || strings.ContainsAny(arg, "\n\t")
			}) {
			return &InvalidError{Field: "transport.command", Reason: fmt.Sprintf("must be a program and up to %d arguments, each one line of text", maxCommandArgs-1)}
		}

		return nil
	default:
		return &InvalidError{Field: "transport.kind", Reason: "must be streamable_http, sse or stdio"}
	}
}

// Remote reports whether the server runs outside the account's computer,
// so every call carries its arguments over the network.
func (t MCPTransport) Remote() bool {
	return t.Kind != TransportStdio
}

// MCPAuthKind names how the server signs in to an MCP server.
type MCPAuthKind string

const (
	AuthNone MCPAuthKind = "none"
	// AuthBearer: an Authorization Bearer header whose token is the value
	// of a secure_value item of the owner's vault.
	AuthBearer MCPAuthKind = "bearer"
	// AuthOAuth: OAuth 2.1 with PKCE, registering the server as a client by
	// dynamic client registration; the owner signs in through ConnectMCPServer.
	AuthOAuth MCPAuthKind = "oauth"
)

// MCPAuth is how to sign in to one MCP server. A bearer token goes only to
// an origin its item lists, and choosing the item is the owner's allow of
// that use; the value reaches no model.
type MCPAuth struct {
	Kind MCPAuthKind `json:"kind"`
	// Token is the secure_value item of AuthBearer, whose origins must list
	// the server URL's origin and whose value must be at least
	// MinMaskedBytes long.
	Token VaultItemID `json:"token_item,omitempty"`
	// Scopes are the OAuth scopes AuthOAuth asks for; none asks for the
	// authorization server's defaults.
	Scopes []string `json:"scopes,omitempty"`
}

// Validate accepts a token item exactly for a bearer and scopes only for
// OAuth, and no auth but none for stdio, which runs on the computer.
func (a MCPAuth) Validate(t MCPTransport) error {
	switch {
	case !slices.Contains([]MCPAuthKind{AuthNone, AuthBearer, AuthOAuth}, a.Kind):
		return &InvalidError{Field: "auth.kind", Reason: "must be none, bearer or oauth"}
	case !t.Remote() && a.Kind != AuthNone:
		return &InvalidError{Field: "auth.kind", Reason: "a stdio server signs in to nothing; use none"}
	case (a.Kind == AuthBearer) != (a.Token != ""):
		return &InvalidError{Field: "auth.token_item", Reason: "a bearer needs a token item, and nothing else takes one"}
	case a.Kind != AuthOAuth && len(a.Scopes) > 0:
		return &InvalidError{Field: "auth.scopes", Reason: "only oauth asks for scopes"}
	case len(a.Scopes) > maxMCPScopes || slices.ContainsFunc(a.Scopes, func(s string) bool {
		return s == "" || len(s) > maxMCPScopeBytes || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' || r == '"' || r == '\\' })
	}):
		return &InvalidError{Field: "auth.scopes", Reason: fmt.Sprintf("must be up to %d OAuth scope tokens", maxMCPScopes)}
	default:
		return nil
	}
}

// MCPToolHints are the annotations an MCP server gives a tool, as the MCP
// specification names them: hints from the server, not promises.
type MCPToolHints struct {
	ReadOnly bool `json:"readOnlyHint"`
	// Destructive and OpenWorld default to true when the server leaves them
	// out.
	Destructive bool `json:"destructiveHint"`
	Idempotent  bool `json:"idempotentHint"`
	OpenWorld   bool `json:"openWorldHint"`
}

// MCPToolEffect is the effect class of every MCP tool call, so a tainted
// turn asks before each (Invariant 5). A call to a remote server carries its
// arguments over the network. A stdio server's command is code from the
// account's computer, which starts afresh for each call and reaches the
// network as a shell command does, and the bot can change what it runs by
// writing files there. A tool's hints are the server's word, not a promise,
// so none of them lowers the class.
const MCPToolEffect = EffectExternal

// MCPTool is a tool an MCP server listed. Its description and schema come
// from the server, outside content that a model reads as untrusted.
type MCPTool struct {
	Name        string          `json:"name"`
	Description UntrustedText   `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
	Hints       MCPToolHints    `json:"hints"`
	// Effect is MCPToolEffect.
	Effect EffectClass `json:"effect"`
}

// MCPServerState says whether a server's tools can be called.
type MCPServerState string

const (
	// MCPReady: the last connection listed its tools.
	MCPReady MCPServerState = "ready"
	// MCPNeedsSignIn: an OAuth server has no tokens, or its refresh token
	// stopped working; its owner signs in again through ConnectMCPServer.
	MCPNeedsSignIn MCPServerState = "needs_sign_in"
	// MCPFailed: the last connection failed; Problem says how.
	MCPFailed MCPServerState = "failed"
)

// MCPServer is an MCP server as its owner and their bots see it. Only an
// enabled, Ready server's tools are offered to bots.
type MCPServer struct {
	ID        MCPServerID
	Name      MCPServerName
	Transport MCPTransport
	Auth      MCPAuth
	Enabled   bool
	State     MCPServerState
	// Problem is set exactly when State is MCPFailed: what the connection
	// failed on, in words a person reads.
	Problem string
	// Tools are what the last connection listed.
	Tools     []MCPTool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Check reports whether s's fields agree: a known state, a problem exactly
// for a failure, auth and transport that pass Validate, and tools whose
// effects follow MCPToolEffect.
func (s MCPServer) Check() error {
	switch {
	case !slices.Contains([]MCPServerState{MCPReady, MCPNeedsSignIn, MCPFailed}, s.State):
		return fmt.Errorf("unknown MCP server state %q", s.State)
	case (s.State == MCPFailed) != (s.Problem != ""):
		return errors.New("an MCP server carries a problem exactly when it failed")
	case len(s.Tools) > MaxMCPTools:
		return fmt.Errorf("an MCP server lists at most %d tools", MaxMCPTools)
	case slices.ContainsFunc(s.Tools, func(t MCPTool) bool { return t.Effect != MCPToolEffect }):
		return errors.New("an MCP tool's effect differs from MCPToolEffect")
	}

	return errors.Join(s.Name.Validate(), s.Transport.Validate(), s.Auth.Validate(s.Transport))
}

// MCPOAuthGrant is what an OAuth sign-in to an MCP server left: the client
// that dynamic client registration made and the tokens, each sealed to the
// owner's vault key.
type MCPOAuthGrant struct {
	// Issuer is the authorization server's issuer URL.
	Issuer   string
	ClientID string
	// RedirectURI is the redirect URI the client was registered with; a
	// sign-in that redirects elsewhere registers a new client.
	RedirectURI string
	// ClientSecret is empty for a public client, which PKCE alone protects.
	ClientSecret Sealed
	// Tokens hold the access token, refresh token and expiry, sealed as one;
	// empty until the first sign-in completes.
	Tokens Sealed
}

// MCPServerRecord is an MCP server as storage keeps it, with its owner and
// its sealed OAuth grant, nil until dynamic client registration ran.
type MCPServerRecord struct {
	Owner  AccountID
	Server MCPServer
	OAuth  *MCPOAuthGrant
}

// MCPReturn says how the page that an authorization server's redirect
// reaches hands what the redirect brought to the client that started the
// sign-in. The client names it when it starts the sign-in, since only the
// client knows where it can be reached.
type MCPReturn string

const (
	// MCPReturnWeb: the page posts the handoff on the BroadcastChannel
	// dalbang-mcp-sign-in, which the pages of the server's origin share, to
	// the web client tab that started the sign-in.
	MCPReturnWeb MCPReturn = "web"
	// MCPReturnApp: the page links the native app at
	// dalbang://mcp-sign-in#state=<state>&handoff=<secret>.
	MCPReturnApp MCPReturn = "app"
)

// Validate accepts web and app.
func (r MCPReturn) Validate() error {
	if r != MCPReturnWeb && r != MCPReturnApp {
		return &InvalidError{Field: "return_to", Reason: "must be web or app"}
	}

	return nil
}

// MCPSignIn is an OAuth sign-in under way, between ConnectMCPServer and the
// redirect back. Storage keeps the state parameter only as its hash.
type MCPSignIn struct {
	StateHash TokenHash
	Server    MCPServerID
	// Verifier is the PKCE code verifier, sealed to the owner's vault key.
	Verifier    Sealed
	RedirectURI string
	// Return is how the redirect hands its result to the client.
	Return    MCPReturn
	ExpiresAt time.Time
}

// MCPLanding is a sign-in whose redirect came back: what the sign-in held,
// less its return, which the redirect's page acted on, and the authorization
// code the redirect carried, parked until the owner's client finishes the
// sign-in with the handoff secret that the page gave the browser.
type MCPLanding struct {
	StateHash   TokenHash
	Server      MCPServerID
	Verifier    Sealed
	RedirectURI string
	// Code is the authorization code, sealed to the owner's vault key.
	Code Sealed
	// Handoff is the hash of the handoff secret, which storage never keeps.
	Handoff TokenHash
	// ExpiresAt is the sign-in's: landing does not extend it.
	ExpiresAt time.Time
}

// MCPHandoff is what finishes a landed sign-in besides its owner's session:
// the state the sign-in started with, and the secret that the page the
// redirect reached gave the browser, in its body alone. The state alone
// finishes nothing, since whoever started the sign-in knows it.
type MCPHandoff struct {
	State  string
	Secret Secret
}

// MCPServerInput is what a server's owner sets, and how the sign-in that
// saving it may start hands its result back.
type MCPServerInput struct {
	Name      MCPServerName
	Transport MCPTransport
	Auth      MCPAuth
	Enabled   bool
	// Return is no setting of the server, so nothing stores it.
	Return MCPReturn
}

// Validate reports every invalid field; Classify shows the first.
func (in MCPServerInput) Validate() error {
	return errors.Join(in.Name.Validate(), in.Transport.Validate(), in.Auth.Validate(in.Transport), in.Return.Validate())
}

// MCPConnection is where a connection left a server: the server, and the
// URL of the authorization server's sign-in page when it needs a person.
type MCPConnection struct {
	Server    MCPServer
	SignInURL string
}

// MCPServerStore keeps accounts' MCP servers. Each server names a stored
// account, and CreateMCPServer refuses one of a missing account, one that
// fails MCPServer.Check, or a grant whose bytes fail Sealed.Validate, with a
// storage failure. Server names are unique per owner.
type MCPServerStore interface {
	// CreateMCPServer stores rec. It fails with ErrConflict when the ID is
	// taken or the owner has a server of that name.
	CreateMCPServer(ctx context.Context, rec MCPServerRecord) error

	MCPServer(ctx context.Context, id MCPServerID) (MCPServerRecord, error)

	// MCPServers returns owner's servers by name in byte order. An owner
	// with none, stored or not, has an empty list.
	MCPServers(ctx context.Context, owner AccountID) ([]MCPServerRecord, error)

	// UpdateMCPServer replaces the stored server rec.Server.ID and its grant
	// with rec's; its owner and CreatedAt stay as created. It fails with
	// ErrConflict when another of the owner's servers has the name.
	UpdateMCPServer(ctx context.Context, rec MCPServerRecord) error

	// DeleteMCPServer deletes server id and its sign-ins.
	DeleteMCPServer(ctx context.Context, id MCPServerID) error
}

// MCPSignInStore keeps the OAuth sign-ins under way, and the redirects parked
// until a client finishes them. Each names a stored MCP server and goes with
// it. CreateMCPSignIn refuses one of a missing server, with a return that
// fails MCPReturn.Validate, or whose verifier fails Sealed.Validate, and
// ParkMCPLanding one of a missing server, or whose verifier or code fails
// Sealed.Validate, with a storage failure.
type MCPSignInStore interface {
	// CreateMCPSignIn stores s. It fails with ErrConflict when its state
	// hash is taken.
	CreateMCPSignIn(ctx context.Context, s MCPSignIn) error

	// TakeMCPSignIn returns the sign-in whose state hash is h and deletes
	// it, so a redirect lands a sign-in at most once. A sign-in that has
	// landed is no longer there to take.
	TakeMCPSignIn(ctx context.Context, h TokenHash) (MCPSignIn, error)

	// ParkMCPLanding stores l, the sign-in that TakeMCPSignIn took with the
	// code its redirect carried, in place of the landing its server had
	// parked: a server has at most one, which bounds what redirects park.
	ParkMCPLanding(ctx context.Context, l MCPLanding) error

	// TakeMCPLanding returns the landing whose state hash is h and deletes
	// it, so a handoff finishes a sign-in at most once. A sign-in that has
	// not landed is not found: only a landing can be finished.
	TakeMCPLanding(ctx context.Context, h TokenHash) (MCPLanding, error)
}

// MCPServers is how a person connects MCP servers for their bots. A server
// that is not p's fails as an unknown one does, with ErrNotFound; a name p
// uses already fails with ErrConflict. A bearer token item that is not a
// secure_value of p's whose origins list the server URL's origin, or whose
// value is shorter than MinMaskedBytes, fails with an *InvalidError for
// auth.token_item. On a server without its vault
// identity, every use case here and of MCPConnections fails with
// ErrUnavailable.
type MCPServers interface {
	// ListMCPServers returns p's servers by name.
	ListMCPServers(ctx context.Context, p Principal) ([]MCPServer, error)

	// CreateMCPServer adds a server of p's and connects it, as
	// ConnectMCPServer does, with the return in names.
	CreateMCPServer(ctx context.Context, p Principal, in MCPServerInput) (MCPConnection, error)

	// UpdateMCPServer replaces p's server's settings with in and connects
	// it again, as ConnectMCPServer does, with the return in names. A change
	// of transport or auth drops its OAuth grant.
	UpdateMCPServer(ctx context.Context, p Principal, id MCPServerID, in MCPServerInput) (MCPConnection, error)

	// DeleteMCPServer deletes p's server with its grant.
	DeleteMCPServer(ctx context.Context, p Principal, id MCPServerID) error
}

// MCPConnections connects MCP servers and signs in to them. A server that is
// not p's fails as for MCPServers.
type MCPConnections interface {
	// ConnectMCPServer connects p's server and lists its tools. An OAuth
	// server without working tokens registers a client when it has none,
	// starts a sign-in whose return is ret and returns its SignInURL, with
	// the server in MCPNeedsSignIn. A connection that fails is no error: the
	// server comes back MCPFailed with its Problem. A stdio server on a
	// computer that is not Ready fails with ErrConflict.
	ConnectMCPServer(ctx context.Context, p Principal, id MCPServerID, ret MCPReturn) (MCPConnection, error)

	// LandMCPSignIn is what the redirect of an authorization server does:
	// it lands the sign-in whose state parameter is state, at most once, and
	// parks code, which it seals to the owner's vault key, until the owner's
	// client finishes the sign-in. It returns the handoff, whose secret
	// exists nowhere else, and how the sign-in's client wants it handed over.
	// The redirect carries no session, and the state is no secret from
	// whoever started the sign-in, so landing finishes nothing. An unknown or
	// landed state fails with ErrNotFound, an expired sign-in with
	// ErrExpired, and an empty or over-long state or code with an
	// *InvalidError.
	LandMCPSignIn(ctx context.Context, state string, code Secret) (MCPHandoff, MCPReturn, error)

	// FinishMCPSignIn completes p's landed sign-in with h: it exchanges the
	// parked code for tokens at the authorization server the sign-in's
	// client was registered with, seals them and connects the server. Any
	// finish of a landing takes it, so none finishes twice. A state that has
	// not landed or was taken, a sign-in to a server that is not p's, and a
	// secret that is not the landing's fail with ErrNotFound, whatever the
	// sign-in's age, an expired sign-in with ErrExpired, and a code the
	// authorization server refuses with ErrForbidden.
	FinishMCPSignIn(ctx context.Context, p Principal, h MCPHandoff) (MCPServer, error)
}
