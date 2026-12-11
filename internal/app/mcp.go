package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	// signInLifetime is how long an OAuth sign-in lives, from its start to
	// the finish that its redirect's handoff makes.
	signInLifetime = 10 * time.Minute
	// maxCodeBytes bounds the authorization code a redirect parks, which no
	// authorization server's comes near.
	maxCodeBytes = 4 << 10
	// connectTimeout bounds one connection that lists a server's tools, and
	// each OAuth request of a sign-in.
	connectTimeout = 30 * time.Second
	// refreshAhead refreshes an access token this long before it expires,
	// so it does not expire on the way.
	refreshAhead = time.Minute
	// maxProblemBytes caps the problem a failed connection records.
	maxProblemBytes = 1 << 10
	// notConnected is the problem of a server before its first connection.
	notConnected = "It has not connected yet."
)

// MCP is what the app reaches MCP servers with. A zero MCP serves no MCP
// server: every use case of port.MCPServers and port.MCPConnections fails
// with ErrUnavailable.
type MCP struct {
	Client port.MCPClient
	OAuth  port.MCPOAuth
	// RedirectURI is the address of the landing route, GET
	// /v1/mcp/oauth/callback, as browsers reach it: the redirect lands there
	// once, and the owner's signed-in client finishes the sign-in with the
	// handoff that the landing page gives the browser. Empty, an OAuth
	// server cannot sign in, and connecting it records why.
	RedirectURI string
}

var (
	_ port.MCPServers     = (*App)(nil)
	_ port.MCPConnections = (*App)(nil)

	errNoMCP = fmt.Errorf("the server reaches no MCP servers: %w", port.ErrUnavailable)
	// errSignInNeeded ends a use of an OAuth server whose tokens no longer
	// work.
	errSignInNeeded = fmt.Errorf("%w; its owner signs in again", port.ErrMCPUnauthorized)
)

// reachesMCP reports whether the server serves MCP servers: it has its
// vault identity, which seals their grants, and an MCP client.
func (a *agent) reachesMCP() bool {
	return a.keys.server != nil && a.mcp.Client != nil && a.mcp.OAuth != nil
}

// serving refuses every MCP use case on a server without its vault
// identity or an MCP client.
func (a *agent) serving() error {
	switch {
	case a.keys.server == nil:
		return errNoVault
	case !a.reachesMCP():
		return errNoMCP
	default:
		return nil
	}
}

// ListMCPServers returns p's servers by name.
func (a *agent) ListMCPServers(ctx context.Context, p port.Principal) ([]port.MCPServer, error) {
	if err := a.serving(); err != nil {
		return nil, fmt.Errorf("list MCP servers: %w", err)
	}

	var servers []port.MCPServer

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		recs, err := tx.MCPServers(ctx, p.Account.ID)
		for _, rec := range recs {
			servers = append(servers, rec.Server)
		}

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list MCP servers: %w", err)
	}

	return servers, nil
}

// CreateMCPServer adds a server of p's, not yet connected, and connects it.
func (a *agent) CreateMCPServer(ctx context.Context, p port.Principal, in port.MCPServerInput) (port.MCPConnection, error) {
	if err := errors.Join(in.Validate(), a.serving()); err != nil {
		return port.MCPConnection{}, fmt.Errorf("create MCP server: %w", err)
	}

	now := time.Now()
	rec := port.MCPServerRecord{Owner: p.Account.ID, Server: port.MCPServer{
		ID: port.MCPServerID(rand.Text()), CreatedAt: now, UpdatedAt: now,
		State: port.MCPFailed, Problem: notConnected,
	}}
	setInput(&rec.Server, in)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := a.keys.checkTokenItem(ctx, tx, p, in); err != nil {
			return err
		}

		return tx.CreateMCPServer(ctx, rec)
	})
	if err != nil {
		return port.MCPConnection{}, fmt.Errorf("create MCP server: %w", err)
	}

	return a.connectSettings(ctx, rec, in.Return)
}

// UpdateMCPServer replaces the settings of p's server id with in and
// connects it again. A change of transport or auth drops its OAuth grant.
func (a *agent) UpdateMCPServer(ctx context.Context, p port.Principal, id port.MCPServerID, in port.MCPServerInput) (port.MCPConnection, error) {
	if err := errors.Join(in.Validate(), a.serving()); err != nil {
		return port.MCPConnection{}, fmt.Errorf("update MCP server: %w", err)
	}

	var rec port.MCPServerRecord

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if rec, err = ownedMCPServer(ctx, tx, p, id); err != nil {
			return err
		}

		if err := a.keys.checkTokenItem(ctx, tx, p, in); err != nil {
			return err
		}

		// What was learned of how the server was reached holds no more.
		if !sameReach(rec.Server, in) {
			if err := a.retireGrant(ctx, tx, rec, nil); err != nil {
				return err
			}

			rec.OAuth = nil
			rec.Server.State, rec.Server.Problem, rec.Server.Tools = port.MCPFailed, notConnected, nil
		}

		setInput(&rec.Server, in)
		rec.Server.UpdatedAt = time.Now()

		return tx.UpdateMCPServer(ctx, rec)
	})
	if err != nil {
		return port.MCPConnection{}, fmt.Errorf("update MCP server: %w", err)
	}

	return a.connectSettings(ctx, rec, in.Return)
}

// connectSettings connects rec's server as connect does after its settings
// were stored, which needs no computer: a stdio server whose computer is not
// Ready is left failed, with what to do, rather than refused.
func (a *agent) connectSettings(ctx context.Context, rec port.MCPServerRecord, ret port.MCPReturn) (port.MCPConnection, error) {
	conn, err := a.connect(ctx, rec, ret)

	var problem string

	switch {
	case errors.Is(err, errNotReady):
		problem = "Your computer is not running. Wake it, then connect the server again."
	case errors.Is(err, port.ErrNoComputerBackend):
		problem = "This dalbang server runs no computers, so it cannot run the server's command."
	default:
		return conn, err
	}

	server, err := a.record(ctx, rec, mcpOutcome{state: port.MCPFailed, problem: problem, tools: rec.Server.Tools})

	return port.MCPConnection{Server: server}, err
}

// DeleteMCPServer deletes p's server id with its grant and sign-ins.
func (a *agent) DeleteMCPServer(ctx context.Context, p port.Principal, id port.MCPServerID) error {
	if err := a.serving(); err != nil {
		return fmt.Errorf("delete MCP server: %w", err)
	}

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := ownedMCPServer(ctx, tx, p, id)
		if err != nil {
			return err
		}

		if err := a.retireGrant(ctx, tx, rec, nil); err != nil {
			return err
		}

		return tx.DeleteMCPServer(ctx, id)
	})
	if err != nil {
		return fmt.Errorf("delete MCP server: %w", err)
	}

	return nil
}

// ConnectMCPServer connects p's server id and lists its tools, and starts
// a sign-in when an OAuth server has no working tokens.
func (a *agent) ConnectMCPServer(ctx context.Context, p port.Principal, id port.MCPServerID, ret port.MCPReturn) (port.MCPConnection, error) {
	if err := errors.Join(ret.Validate(), a.serving()); err != nil {
		return port.MCPConnection{}, fmt.Errorf("connect MCP server: %w", err)
	}

	var rec port.MCPServerRecord

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, err = ownedMCPServer(ctx, tx, p, id)

		return err
	})
	if err != nil {
		return port.MCPConnection{}, fmt.Errorf("connect MCP server: %w", err)
	}

	return a.connect(ctx, rec, ret)
}

// connect connects rec's server and lists its tools, or starts a sign-in
// whose return is ret for an OAuth server without working tokens, and stores
// where it left the server. A connection that fails leaves the server
// failed, with the problem its owner reads.
func (a *agent) connect(ctx context.Context, rec port.MCPServerRecord, ret port.MCPReturn) (port.MCPConnection, error) {
	var (
		conn  port.MCPConnection
		tools []port.MCPTool
		err   error
	)

	err = a.withServer(ctx, rec, connectTimeout, func(ctx context.Context, e port.MCPEndpoint) error {
		tools, err = a.mcp.Client.ListMCPTools(ctx, e)

		return err
	})

	switch {
	case errors.Is(err, port.ErrMCPUnauthorized) && rec.Server.Auth.Kind == port.AuthOAuth:
		return a.startSignIn(ctx, rec, ret)
	case errors.Is(err, errNotReady), errors.Is(err, port.ErrNoComputerBackend):
		return port.MCPConnection{}, fmt.Errorf("connect MCP server: %w", err)
	case err != nil:
		conn.Server, err = a.record(ctx, rec, mcpOutcome{state: port.MCPFailed, problem: a.problem(ctx, rec.Owner, err), tools: rec.Server.Tools})
	default:
		if tools, err = a.maskedTools(ctx, rec.Owner, tools); err == nil {
			conn.Server, err = a.record(ctx, rec, mcpOutcome{state: port.MCPReady, tools: tools})
		}
	}

	if err != nil {
		return port.MCPConnection{}, fmt.Errorf("connect MCP server: %w", err)
	}

	return conn, nil
}

// maskedTools returns tools as owner's server listed them, each with the
// effect MCPToolEffect and every secret of owner's masked in its
// description and schema, before anything stores them or shows them to a
// model or a client (Invariant 1). A tool whose name holds a secret, or
// whose schema masking leaves no JSON, is dropped instead: its masked name
// would call no tool of the server's.
func (a *agent) maskedTools(ctx context.Context, owner port.AccountID, tools []port.MCPTool) ([]port.MCPTool, error) {
	s, err := a.scrubberOf(ctx, owner)
	if err != nil {
		return nil, err
	}

	var masked []port.MCPTool

	for _, t := range tools {
		if s.text(t.Name) != t.Name {
			continue
		}

		if schema := s.text(string(t.InputSchema)); schema != string(t.InputSchema) {
			if !json.Valid([]byte(schema)) {
				continue
			}

			t.InputSchema = json.RawMessage(schema)
		}

		t.Description, t.Effect = port.UntrustedText(s.text(string(t.Description))), port.MCPToolEffect
		masked = append(masked, t)
	}

	return masked, nil
}

// problem returns what err says of a failed connection, in words its owner
// reads, with every secret of owner's masked and cut short.
func (a *agent) problem(ctx context.Context, owner port.AccountID, err error) string {
	s, serr := a.scrubberOf(ctx, owner)
	if serr != nil {
		return "The connection failed, and what it failed on could not be checked for secrets."
	}

	text, _ := s.scrub([]byte(err.Error()), maxProblemBytes)

	return string(text)
}

// mcpOutcome is where a connection left a server.
type mcpOutcome struct {
	state   port.MCPServerState
	problem string
	tools   []port.MCPTool
}

// record stores the outcome of a connection to rec's server, unless its
// settings changed meanwhile, and returns the server as stored.
func (a *agent) record(ctx context.Context, rec port.MCPServerRecord, out mcpOutcome) (port.MCPServer, error) {
	var stored port.MCPServerRecord

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if stored, err = tx.MCPServer(ctx, rec.Server.ID); err != nil || !sameReach(stored.Server, inputOf(rec.Server)) {
			return err
		}

		s := &stored.Server
		s.State, s.Problem, s.Tools, s.UpdatedAt = out.state, out.problem, out.tools, time.Now()

		return tx.UpdateMCPServer(ctx, stored)
	})

	return stored.Server, err
}

// withServer runs use with an endpoint of rec's server, for at most
// timeout: a command started in the guest for a stdio server, which must
// find the computer Ready, and an access token for one that signs in. An
// OAuth server's token is refreshed once, and use run again, when the
// server refuses it; one that cannot be fails with errSignInNeeded and
// leaves the server in MCPNeedsSignIn.
func (a *agent) withServer(ctx context.Context, rec port.MCPServerRecord, timeout time.Duration, use func(ctx context.Context, e port.MCPEndpoint) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	e := port.MCPEndpoint{Transport: rec.Server.Transport}

	switch rec.Server.Auth.Kind {
	case port.AuthNone:
		if !e.Transport.Remote() {
			return a.runStdio(ctx, rec.Owner, e, use)
		}

		return use(ctx, e)
	case port.AuthBearer:
		token, err := a.bearerToken(ctx, rec)
		if err != nil {
			return err
		}

		e.AccessToken = token

		return use(ctx, e)
	default:
		return a.withAccess(ctx, rec, e, use)
	}
}

// bearerToken opens the value of the token item of rec's bearer server.
func (a *agent) bearerToken(ctx context.Context, rec port.MCPServerRecord) (port.Secret, error) {
	var token port.Secret

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		item, err := tx.VaultItem(ctx, rec.Server.Auth.Token)
		if err != nil {
			return fmt.Errorf("the server's token item: %w", err)
		}

		if item.Owner != rec.Owner || !tokenItemFits(item, rec.Server.Transport) {
			return errors.New("the server's token item no longer lists the server's origin")
		}

		key, err := a.keys.account(ctx, tx, rec.Owner)
		if err != nil {
			return err
		}

		if token, err = openForUse(item.Values, key, port.FieldValue); err != nil {
			return fmt.Errorf("the server's token item: %w", err)
		}

		return nil
	})

	return token, err
}

// checkTokenItem accepts in's token item only as a saved secure_value of
// p's whose origins list the server URL's origin, and whose value is long
// enough to mask (openForUse).
func (k keyring) checkTokenItem(ctx context.Context, tx port.RepoTx, p port.Principal, in port.MCPServerInput) error {
	if in.Auth.Kind != port.AuthBearer {
		return nil
	}

	item, err := tx.VaultItem(ctx, in.Auth.Token)

	switch {
	case errors.Is(err, port.ErrNotFound):
	case err != nil:
		return err
	case item.Owner == p.Account.ID && tokenItemFits(item, in.Transport):
		key, err := k.account(ctx, tx, item.Owner)
		if err != nil {
			return err
		}

		if _, err := openForUse(item.Values, key, port.FieldValue); !errors.Is(err, errUnmaskable) {
			return err
		}

		return &port.InvalidError{Field: "auth.token_item", Reason: fmt.Sprintf("must hold a value of at least %d bytes; a shorter one is too short to keep out of the bot's view", port.MinMaskedBytes)}
	}

	return &port.InvalidError{Field: "auth.token_item", Reason: "must be a secure_value item of yours whose origins list the server URL's origin"}
}

// tokenItemFits reports whether item may sign in to a server reached by t:
// a saved secure_value whose origins list the origin of t's URL.
func tokenItemFits(item port.VaultRecord, t port.MCPTransport) bool {
	u, err := url.Parse(t.URL)
	if err != nil || item.Task != "" || item.Item.Kind != port.VaultSecureValue {
		return false
	}

	origin := port.Origin(strings.ToLower(u.Scheme + "://" + u.Host))

	return slices.Contains(item.Item.Origins, origin)
}

// ownedMCPServer returns p's server id, and fails with ErrNotFound for
// another account's, so server IDs reveal nothing.
func ownedMCPServer(ctx context.Context, tx port.RepoTx, p port.Principal, id port.MCPServerID) (port.MCPServerRecord, error) {
	rec, err := tx.MCPServer(ctx, id)
	if err != nil {
		return port.MCPServerRecord{}, err
	}

	if rec.Owner != p.Account.ID {
		return port.MCPServerRecord{}, fmt.Errorf("MCP server %s: %w", id, port.ErrNotFound)
	}

	return rec, nil
}

// setInput sets what in gives of s.
func setInput(s *port.MCPServer, in port.MCPServerInput) {
	s.Name, s.Transport, s.Auth, s.Enabled = in.Name, in.Transport, in.Auth, in.Enabled
}

func inputOf(s port.MCPServer) port.MCPServerInput {
	return port.MCPServerInput{Name: s.Name, Transport: s.Transport, Auth: s.Auth, Enabled: s.Enabled}
}

// sameReach reports whether in reaches and signs in to the server s does,
// so what was learned of s holds for in: its grant and its tools.
func sameReach(s port.MCPServer, in port.MCPServerInput) bool {
	return s.Transport.Kind == in.Transport.Kind && s.Transport.URL == in.Transport.URL &&
		slices.Equal(s.Transport.Command, in.Transport.Command) &&
		s.Auth.Kind == in.Auth.Kind && s.Auth.Token == in.Auth.Token && slices.Equal(s.Auth.Scopes, in.Auth.Scopes)
}
