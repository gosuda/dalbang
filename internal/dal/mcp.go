package dal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"gosuda.org/dalbang/internal/port"
)

const mcpColumns = `id, owner, name, transport, auth, enabled, state, problem, tools, oauth_issuer, oauth_client_id,
	oauth_redirect_uri, oauth_client_secret, oauth_tokens, created_at, updated_at`

// mcpRow is the columns of an MCP server that hold JSON or may be NULL.
type mcpRow struct {
	transport, auth, tools string
	issuer, clientID       sql.NullString
	redirectURI            sql.NullString
	secret, tokens         []byte
}

// encodeMCP refuses a server that fails Check, or a grant whose sealed
// bytes fail Sealed.Validate, as a storage failure, and encodes the rest.
func encodeMCP(rec port.MCPServerRecord) (mcpRow, error) {
	s := rec.Server
	if s.Check() != nil {
		return mcpRow{}, fmt.Errorf("MCP server %s breaks port.MCPServer.Check", s.ID)
	}

	var row mcpRow

	if g := rec.OAuth; g != nil {
		for _, sealed := range []port.Sealed{g.ClientSecret, g.Tokens} {
			if len(sealed) > 0 && sealed.Validate() != nil {
				return mcpRow{}, fmt.Errorf("the OAuth grant of MCP server %s is not sealed", s.ID)
			}
		}

		row.issuer = sql.NullString{String: g.Issuer, Valid: true}
		row.clientID = sql.NullString{String: g.ClientID, Valid: true}
		row.redirectURI = sql.NullString{String: g.RedirectURI, Valid: true}
		row.secret, row.tokens = nilIfEmpty(g.ClientSecret), nilIfEmpty(g.Tokens)
	}

	tools := s.Tools
	if tools == nil {
		tools = []port.MCPTool{}
	}

	for _, v := range []struct {
		dst *string
		src any
	}{{&row.transport, s.Transport}, {&row.auth, s.Auth}, {&row.tools, tools}} {
		b, err := json.Marshal(v.src)
		if err != nil {
			return mcpRow{}, fmt.Errorf("encode MCP server %s: %w", s.ID, err)
		}

		*v.dst = string(b)
	}

	return row, nil
}

// nilIfEmpty binds empty sealed bytes as NULL, which the column keeps for
// none.
func nilIfEmpty(s port.Sealed) []byte {
	if len(s) == 0 {
		return nil
	}

	return s
}

func (t *tx) CreateMCPServer(ctx context.Context, rec port.MCPServerRecord) error {
	row, err := encodeMCP(rec)
	if err != nil {
		return fmt.Errorf("create %w", err)
	}

	s := rec.Server
	if _, err := t.exec(ctx, `INSERT INTO mcp_servers (`+mcpColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(s.ID), string(rec.Owner), string(s.Name), row.transport, row.auth, s.Enabled, string(s.State), s.Problem, row.tools,
		row.issuer, row.clientID, row.redirectURI, row.secret, row.tokens, timeText(s.CreatedAt), timeText(s.UpdatedAt)); err != nil {
		return fmt.Errorf("create MCP server %s: %w", s.ID, err)
	}

	return nil
}

func scanMCP(row scanner) (port.MCPServerRecord, error) {
	var (
		rec port.MCPServerRecord
		r   mcpRow
	)

	s := &rec.Server
	if err := row.Scan(&s.ID, &rec.Owner, &s.Name, &r.transport, &r.auth, &s.Enabled, &s.State, &s.Problem, &r.tools,
		&r.issuer, &r.clientID, &r.redirectURI, &r.secret, &r.tokens, timeColumn(&s.CreatedAt), timeColumn(&s.UpdatedAt)); err != nil {
		return port.MCPServerRecord{}, err
	}

	if r.issuer.Valid {
		rec.OAuth = &port.MCPOAuthGrant{
			Issuer: r.issuer.String, ClientID: r.clientID.String, RedirectURI: r.redirectURI.String, ClientSecret: r.secret, Tokens: r.tokens,
		}
	}

	for _, v := range []struct {
		src string
		dst any
	}{{r.transport, &s.Transport}, {r.auth, &s.Auth}, {r.tools, &s.Tools}} {
		if err := json.Unmarshal([]byte(v.src), v.dst); err != nil {
			return port.MCPServerRecord{}, fmt.Errorf("decode MCP server %s: %w", s.ID, err)
		}
	}

	return rec, nil
}

func (t *tx) MCPServer(ctx context.Context, id port.MCPServerID) (port.MCPServerRecord, error) {
	rec, err := scanMCP(t.sql.QueryRowContext(ctx, `SELECT `+mcpColumns+` FROM mcp_servers WHERE id = ?`, string(id)))
	if err != nil {
		return port.MCPServerRecord{}, fmt.Errorf("MCP server %s: %w", id, classify(err))
	}

	return rec, nil
}

// MCPServers orders by name in SQL, for the reason VaultItems does.
func (t *tx) MCPServers(ctx context.Context, owner port.AccountID) ([]port.MCPServerRecord, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+mcpColumns+` FROM mcp_servers WHERE owner = ? ORDER BY name`, string(owner))
	recs, err := scanAll(rows, err, scanMCP)
	if err != nil {
		return nil, fmt.Errorf("MCP servers of %s: %w", owner, err)
	}

	return recs, nil
}

func (t *tx) UpdateMCPServer(ctx context.Context, rec port.MCPServerRecord) error {
	row, err := encodeMCP(rec)
	if err != nil {
		return fmt.Errorf("update %w", err)
	}

	s := rec.Server

	n, err := t.exec(ctx, `
		UPDATE mcp_servers SET name = ?, transport = ?, auth = ?, enabled = ?, state = ?, problem = ?, tools = ?,
			oauth_issuer = ?, oauth_client_id = ?, oauth_redirect_uri = ?, oauth_client_secret = ?, oauth_tokens = ?, updated_at = ?
		WHERE id = ?`,
		string(s.Name), row.transport, row.auth, s.Enabled, string(s.State), s.Problem, row.tools, row.issuer, row.clientID,
		row.redirectURI, row.secret, row.tokens, timeText(s.UpdatedAt), string(s.ID))

	switch {
	case err != nil:
		return fmt.Errorf("update MCP server %s: %w", s.ID, err)
	case n == 0:
		return fmt.Errorf("update MCP server %s: %w", s.ID, port.ErrNotFound)
	default:
		return nil
	}
}

func (t *tx) DeleteMCPServer(ctx context.Context, id port.MCPServerID) error {
	return t.deleteRow(ctx, `DELETE FROM mcp_servers WHERE id = ?`, "MCP server", string(id))
}

func (t *tx) CreateMCPSignIn(ctx context.Context, s port.MCPSignIn) error {
	if s.Verifier.Validate() != nil || s.Return.Validate() != nil {
		return fmt.Errorf("create MCP sign-in for %s: the verifier is not sealed, or the return is none of web and app", s.Server)
	}

	if _, err := t.exec(ctx, `INSERT INTO mcp_sign_ins (state_hash, server, verifier, redirect_uri, return_to, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		s.StateHash[:], string(s.Server), []byte(s.Verifier), s.RedirectURI, string(s.Return), timeText(s.ExpiresAt)); err != nil {
		return fmt.Errorf("create MCP sign-in for %s: %w", s.Server, err)
	}

	return nil
}

func (t *tx) TakeMCPSignIn(ctx context.Context, h port.TokenHash) (port.MCPSignIn, error) {
	s := port.MCPSignIn{StateHash: h}

	err := t.sql.QueryRowContext(ctx, `
		DELETE FROM mcp_sign_ins WHERE state_hash = ? RETURNING server, verifier, redirect_uri, return_to, expires_at`, h[:]).
		Scan(&s.Server, &s.Verifier, &s.RedirectURI, &s.Return, timeColumn(&s.ExpiresAt))
	if err != nil {
		return port.MCPSignIn{}, fmt.Errorf("take MCP sign-in: %w", classify(err))
	}

	return s, nil
}

func (t *tx) ParkMCPLanding(ctx context.Context, l port.MCPLanding) error {
	if l.Verifier.Validate() != nil || l.Code.Validate() != nil {
		return fmt.Errorf("park MCP landing for %s: the verifier or the code is not sealed", l.Server)
	}

	if _, err := t.exec(ctx, `
		INSERT OR REPLACE INTO mcp_landings (server, state_hash, verifier, redirect_uri, code, handoff_hash, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		string(l.Server), l.StateHash[:], []byte(l.Verifier), l.RedirectURI, []byte(l.Code), l.Handoff[:], timeText(l.ExpiresAt)); err != nil {
		return fmt.Errorf("park MCP landing for %s: %w", l.Server, err)
	}

	return nil
}

func (t *tx) TakeMCPLanding(ctx context.Context, h port.TokenHash) (port.MCPLanding, error) {
	l := port.MCPLanding{StateHash: h}

	var handoff []byte

	err := t.sql.QueryRowContext(ctx, `
		DELETE FROM mcp_landings WHERE state_hash = ? RETURNING server, verifier, redirect_uri, code, handoff_hash, expires_at`, h[:]).
		Scan(&l.Server, &l.Verifier, &l.RedirectURI, &l.Code, &handoff, timeColumn(&l.ExpiresAt))
	if err != nil {
		return port.MCPLanding{}, fmt.Errorf("take MCP landing: %w", classify(err))
	}

	copy(l.Handoff[:], handoff)

	return l, nil
}
