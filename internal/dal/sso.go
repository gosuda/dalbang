package dal

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const ssoProviderColumns = `team, issuer, client_id, client_secret, email_domain, updated_at`

func scanSSOProvider(row scanner) (port.SSOProvider, error) {
	var (
		p      port.SSOProvider
		secret []byte
	)

	err := row.Scan(&p.Team, &p.Issuer, &p.ClientID, &secret, &p.EmailDomain, timeColumn(&p.UpdatedAt))
	p.ClientSecret = secret

	return p, err
}

// PutSSOProvider checks the domain first, so a domain another team holds
// is ErrConflict even when the UNIQUE constraint would report it on the
// update path as a plain constraint failure.
func (t *tx) PutSSOProvider(ctx context.Context, p port.SSOProvider) error {
	if p.ClientSecret.Validate() != nil {
		return fmt.Errorf("put the SSO provider of team %s: the client secret is not sealed", p.Team)
	}

	var taken bool
	if err := t.sql.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sso_providers WHERE email_domain = ? AND team <> ?)`,
		p.EmailDomain, string(p.Team)).Scan(&taken); err != nil {
		return fmt.Errorf("put the SSO provider of team %s: %w", p.Team, classify(err))
	}
	if taken {
		return fmt.Errorf("put the SSO provider of team %s: domain %s: %w", p.Team, p.EmailDomain, port.ErrConflict)
	}

	if _, err := t.exec(ctx, `INSERT INTO sso_providers (`+ssoProviderColumns+`) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (team) DO UPDATE SET issuer = excluded.issuer, client_id = excluded.client_id,
			client_secret = excluded.client_secret, email_domain = excluded.email_domain, updated_at = excluded.updated_at`,
		string(p.Team), p.Issuer, p.ClientID, []byte(p.ClientSecret), p.EmailDomain, timeText(p.UpdatedAt)); err != nil {
		return fmt.Errorf("put the SSO provider of team %s: %w", p.Team, err)
	}

	return nil
}

func (t *tx) SSOProvider(ctx context.Context, team port.TeamID) (port.SSOProvider, error) {
	p, err := scanSSOProvider(t.sql.QueryRowContext(ctx,
		`SELECT `+ssoProviderColumns+` FROM sso_providers WHERE team = ?`, string(team)))
	if err != nil {
		return port.SSOProvider{}, fmt.Errorf("SSO provider of team %s: %w", team, classify(err))
	}

	return p, nil
}

func (t *tx) SSOProviderByDomain(ctx context.Context, domain string) (port.SSOProvider, error) {
	p, err := scanSSOProvider(t.sql.QueryRowContext(ctx,
		`SELECT `+ssoProviderColumns+` FROM sso_providers WHERE email_domain = ?`, domain))
	if err != nil {
		return port.SSOProvider{}, fmt.Errorf("SSO provider of %s: %w", domain, classify(err))
	}

	return p, nil
}

func (t *tx) DeleteSSOProvider(ctx context.Context, team port.TeamID) error {
	return t.deleteRow(ctx, `DELETE FROM sso_providers WHERE team = ?`, "SSO provider of team", string(team))
}

func (t *tx) CreateSSOIdentity(ctx context.Context, id port.SSOIdentity) error {
	if _, err := t.exec(ctx, `INSERT INTO sso_identities (issuer, subject, account, created_at) VALUES (?, ?, ?, ?)`,
		id.Issuer, id.Subject, string(id.Account), timeText(id.CreatedAt)); err != nil {
		return fmt.Errorf("link %s to its identity at %s: %w", id.Account, id.Issuer, err)
	}

	return nil
}

func (t *tx) SSOIdentity(ctx context.Context, issuer, subject string) (port.SSOIdentity, error) {
	var id port.SSOIdentity

	err := t.sql.QueryRowContext(ctx, `
		SELECT issuer, subject, account, created_at FROM sso_identities WHERE issuer = ? AND subject = ?`, issuer, subject).
		Scan(&id.Issuer, &id.Subject, &id.Account, timeColumn(&id.CreatedAt))
	if err != nil {
		return port.SSOIdentity{}, fmt.Errorf("identity at %s: %w", issuer, classify(err))
	}

	return id, nil
}

func (t *tx) CreateSSOFlow(ctx context.Context, f port.SSOFlow) error {
	if f.Verifier.Validate() != nil {
		return fmt.Errorf("create an SSO flow for team %s: the verifier is not sealed", f.Team)
	}

	var link any
	if f.Link != "" {
		link = string(f.Link)
	}

	if _, err := t.exec(ctx, `INSERT INTO sso_flows (state_hash, team, nonce, verifier, client_challenge, link, return_to, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, f.StateHash[:], string(f.Team), f.Nonce, []byte(f.Verifier), f.ClientChallenge, link,
		string(f.ReturnTo), timeText(f.ExpiresAt)); err != nil {
		return fmt.Errorf("create an SSO flow for team %s: %w", f.Team, err)
	}

	return nil
}

func (t *tx) TakeSSOFlow(ctx context.Context, h port.TokenHash) (port.SSOFlow, error) {
	var (
		f        port.SSOFlow
		verifier []byte
		link     *string
	)

	err := t.sql.QueryRowContext(ctx, `
		SELECT state_hash, team, nonce, verifier, client_challenge, link, return_to, expires_at FROM sso_flows WHERE state_hash = ?`,
		h[:]).Scan(hashColumn(f.StateHash[:]), &f.Team, &f.Nonce, &verifier, &f.ClientChallenge, &link, &f.ReturnTo,
		timeColumn(&f.ExpiresAt))
	if err != nil {
		return port.SSOFlow{}, fmt.Errorf("take an SSO flow: %w", classify(err))
	}

	f.Verifier = verifier
	if link != nil {
		f.Link = port.AccountID(*link)
	}

	if _, err := t.exec(ctx, `DELETE FROM sso_flows WHERE state_hash = ?`, h[:]); err != nil {
		return port.SSOFlow{}, fmt.Errorf("take an SSO flow: %w", err)
	}

	return f, nil
}

func (t *tx) CreateSSOGrant(ctx context.Context, g port.SSOGrant) error {
	if _, err := t.exec(ctx, `INSERT INTO sso_grants (code_hash, account, client_challenge, expires_at) VALUES (?, ?, ?, ?)`,
		g.CodeHash[:], string(g.Account), g.ClientChallenge, timeText(g.ExpiresAt)); err != nil {
		return fmt.Errorf("create an SSO grant for %s: %w", g.Account, err)
	}

	return nil
}

func (t *tx) TakeSSOGrant(ctx context.Context, h port.TokenHash) (port.SSOGrant, error) {
	var g port.SSOGrant

	err := t.sql.QueryRowContext(ctx, `SELECT code_hash, account, client_challenge, expires_at FROM sso_grants WHERE code_hash = ?`,
		h[:]).Scan(hashColumn(g.CodeHash[:]), &g.Account, &g.ClientChallenge, timeColumn(&g.ExpiresAt))
	if err != nil {
		return port.SSOGrant{}, fmt.Errorf("take an SSO grant: %w", classify(err))
	}

	if _, err := t.exec(ctx, `DELETE FROM sso_grants WHERE code_hash = ?`, h[:]); err != nil {
		return port.SSOGrant{}, fmt.Errorf("take an SSO grant: %w", err)
	}

	return g, nil
}

// DropLapsedSignIns compares times in Go, since the text of a time does not
// sort as the time does, then deletes each table's lapsed rows in one
// statement, however many a spray of abandoned sign-ins left.
func (t *tx) DropLapsedSignIns(ctx context.Context, now time.Time) (int, error) {
	dropped := 0

	for _, table := range []struct{ list, drop string }{
		{`SELECT hex(state_hash), expires_at FROM sso_flows`, `DELETE FROM sso_flows WHERE hex(state_hash) IN (SELECT value FROM json_each(?))`},
		{`SELECT hex(code_hash), expires_at FROM sso_grants`, `DELETE FROM sso_grants WHERE hex(code_hash) IN (SELECT value FROM json_each(?))`},
	} {
		type stored struct {
			key string
			at  time.Time
		}

		rows, err := t.sql.QueryContext(ctx, table.list)
		all, err := scanAll(rows, err, func(row scanner) (stored, error) {
			var s stored
			err := row.Scan(&s.key, timeColumn(&s.at))

			return s, err
		})
		if err != nil {
			return dropped, fmt.Errorf("drop lapsed sign-ins: %w", err)
		}

		var lapsed []string
		for _, s := range all {
			if !s.at.After(now) {
				lapsed = append(lapsed, s.key)
			}
		}

		keys, err := json.Marshal(lapsed)
		if err != nil {
			return dropped, fmt.Errorf("drop lapsed sign-ins: %w", err)
		}

		n, err := t.exec(ctx, table.drop, string(keys))
		if err != nil {
			return dropped, fmt.Errorf("drop lapsed sign-ins: %w", err)
		}

		dropped += int(n)
	}

	return dropped, nil
}
