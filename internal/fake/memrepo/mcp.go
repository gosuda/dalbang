package memrepo

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

// checkMCP refuses what dal's encodeMCP refuses.
func checkMCP(rec port.MCPServerRecord) error {
	if rec.Server.Check() != nil {
		return fmt.Errorf("memrepo: MCP server %s breaks port.MCPServer.Check", rec.Server.ID)
	}

	if g := rec.OAuth; g != nil && slices.ContainsFunc([]port.Sealed{g.ClientSecret, g.Tokens}, func(s port.Sealed) bool {
		return len(s) > 0 && s.Validate() != nil
	}) {
		return fmt.Errorf("memrepo: the OAuth grant of MCP server %s is not sealed", rec.Server.ID)
	}

	return nil
}

// mcpNameTaken reports whether another server of rec's owner has its name.
func (d *data) mcpNameTaken(rec port.MCPServerRecord) bool {
	for _, other := range d.mcp {
		if other.Server.ID != rec.Server.ID && other.Owner == rec.Owner && other.Server.Name == rec.Server.Name {
			return true
		}
	}

	return false
}

// ownMCP copies every slice and the grant of rec, so neither the caller
// nor the store changes what the other holds.
func ownMCP(rec port.MCPServerRecord) port.MCPServerRecord {
	s := &rec.Server
	s.Transport.Command = slices.Clone(s.Transport.Command)
	s.Auth.Scopes = slices.Clone(s.Auth.Scopes)
	s.Tools = slices.Clone(s.Tools)

	for i := range s.Tools {
		s.Tools[i].InputSchema = slices.Clone(s.Tools[i].InputSchema)
	}

	if rec.OAuth != nil {
		g := *rec.OAuth
		g.ClientSecret, g.Tokens = slices.Clone(g.ClientSecret), slices.Clone(g.Tokens)
		rec.OAuth = &g
	}

	return rec
}

func (t *tx) CreateMCPServer(_ context.Context, rec port.MCPServerRecord) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case checkMCP(rec) != nil:
		return checkMCP(rec)
	case hasKey(d.mcp, rec.Server.ID), d.mcpNameTaken(rec):
		return port.ErrConflict
	case !hasKey(d.accounts, rec.Owner):
		return fmt.Errorf("memrepo: MCP server %s names account %s, which is not stored", rec.Server.ID, rec.Owner)
	default:
		d.mcp[rec.Server.ID] = ownMCP(rec)

		return nil
	}
}

func (t *tx) MCPServer(_ context.Context, id port.MCPServerID) (port.MCPServerRecord, error) {
	rec, err := lookup(t, func(d *data) (port.MCPServerRecord, bool) {
		rec, ok := d.mcp[id]

		return rec, ok
	})

	return ownMCP(rec), err
}

func (t *tx) MCPServers(_ context.Context, owner port.AccountID) ([]port.MCPServerRecord, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var recs []port.MCPServerRecord
	for _, rec := range d.mcp {
		if rec.Owner == owner {
			recs = append(recs, ownMCP(rec))
		}
	}

	slices.SortFunc(recs, func(a, b port.MCPServerRecord) int {
		return cmp.Compare(a.Server.Name, b.Server.Name)
	})

	return recs, nil
}

func (t *tx) UpdateMCPServer(_ context.Context, rec port.MCPServerRecord) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.mcp[rec.Server.ID]
	if !ok {
		return port.ErrNotFound
	}

	rec.Owner, rec.Server.CreatedAt = stored.Owner, stored.Server.CreatedAt

	switch {
	case checkMCP(rec) != nil:
		return checkMCP(rec)
	case d.mcpNameTaken(rec):
		return port.ErrConflict
	default:
		d.mcp[rec.Server.ID] = ownMCP(rec)

		return nil
	}
}

func (t *tx) DeleteMCPServer(_ context.Context, id port.MCPServerID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.mcp, id):
		return port.ErrNotFound
	default:
		delete(d.mcp, id)
		delete(d.landings, id)

		for h, s := range d.signIns {
			if s.Server == id {
				delete(d.signIns, h)
			}
		}

		return nil
	}
}

func (t *tx) CreateMCPSignIn(_ context.Context, s port.MCPSignIn) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case s.Verifier.Validate() != nil, s.Return.Validate() != nil:
		return fmt.Errorf("memrepo: the verifier of an MCP sign-in for %s is not sealed, or its return is none of web and app", s.Server)
	case hasKey(d.signIns, s.StateHash):
		return port.ErrConflict
	case !hasKey(d.mcp, s.Server):
		return fmt.Errorf("memrepo: MCP sign-in names server %s, which is not stored", s.Server)
	default:
		s.Verifier = slices.Clone(s.Verifier)
		d.signIns[s.StateHash] = s

		return nil
	}
}

func (t *tx) TakeMCPSignIn(_ context.Context, h port.TokenHash) (port.MCPSignIn, error) {
	d, err := t.live()
	if err != nil {
		return port.MCPSignIn{}, err
	}

	s, ok := d.signIns[h]
	if !ok {
		return port.MCPSignIn{}, port.ErrNotFound
	}

	delete(d.signIns, h)
	s.Verifier = slices.Clone(s.Verifier)

	return s, nil
}

func (t *tx) ParkMCPLanding(_ context.Context, l port.MCPLanding) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case l.Verifier.Validate() != nil, l.Code.Validate() != nil:
		return fmt.Errorf("memrepo: the verifier or the code of an MCP landing for %s is not sealed", l.Server)
	case !hasKey(d.mcp, l.Server):
		return fmt.Errorf("memrepo: MCP landing names server %s, which is not stored", l.Server)
	default:
		l.Verifier, l.Code = slices.Clone(l.Verifier), slices.Clone(l.Code)
		d.landings[l.Server] = l

		return nil
	}
}

func (t *tx) TakeMCPLanding(_ context.Context, h port.TokenHash) (port.MCPLanding, error) {
	d, err := t.live()
	if err != nil {
		return port.MCPLanding{}, err
	}

	for server, l := range d.landings {
		if l.StateHash == h {
			delete(d.landings, server)

			l.Verifier, l.Code = slices.Clone(l.Verifier), slices.Clone(l.Code)

			return l, nil
		}
	}

	return port.MCPLanding{}, port.ErrNotFound
}
