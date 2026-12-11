package dal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// tx is port.RepoTx on one SQLite transaction. Each method is one statement,
// or reads before it writes, so a method that fails changes nothing.
type tx struct {
	sql *sql.Tx
}

// exec runs a write and returns how many rows it changed.
func (t *tx) exec(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := t.sql.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, classify(err)
	}

	return res.RowsAffected()
}

func (t *tx) SetupToken(ctx context.Context) (port.TokenHash, error) {
	var claimed bool
	var hash []byte
	if err := t.sql.QueryRowContext(ctx, `SELECT claimed, token_hash FROM setup`).Scan(&claimed, &hash); err != nil {
		return port.TokenHash{}, fmt.Errorf("setup token: %w", classify(err))
	}
	if claimed {
		return port.TokenHash{}, port.ErrSetupClaimed
	}

	var h port.TokenHash
	if err := hashColumn(h[:]).Scan(hash); err != nil {
		return port.TokenHash{}, fmt.Errorf("setup token: %w", err)
	}

	return h, nil
}

func (t *tx) PutSetupToken(ctx context.Context, h port.TokenHash) error {
	n, err := t.exec(ctx, `
		INSERT INTO setup (id, token_hash, claimed) VALUES (1, ?, 0)
		ON CONFLICT (id) DO UPDATE SET token_hash = excluded.token_hash WHERE claimed = 0`, h[:])
	if err != nil {
		return fmt.Errorf("put setup token: %w", err)
	}
	if n == 0 {
		return port.ErrSetupClaimed
	}

	return nil
}

func (t *tx) ClaimSetup(ctx context.Context) error {
	n, err := t.exec(ctx, `
		INSERT INTO setup (id, token_hash, claimed) VALUES (1, NULL, 1)
		ON CONFLICT (id) DO UPDATE SET token_hash = NULL, claimed = 1 WHERE claimed = 0`)
	if err != nil {
		return fmt.Errorf("claim setup: %w", err)
	}
	if n == 0 {
		return port.ErrSetupClaimed
	}

	return nil
}

func (t *tx) CreateAccount(ctx context.Context, a port.Account, h port.PasswordHash) error {
	_, err := t.exec(ctx, `
		INSERT INTO accounts (id, email, name, role, password_hash, created_at, email_confirmed, sso_created) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		string(a.ID), a.Email, a.Name, string(a.Role), string(h), timeText(a.CreatedAt), a.EmailConfirmed, a.SSOCreated)
	if err != nil {
		return fmt.Errorf("create account %s: %w", a.ID, err)
	}

	return nil
}

func (t *tx) Account(ctx context.Context, id port.AccountID) (port.Account, error) {
	var a port.Account
	err := t.sql.QueryRowContext(ctx, `SELECT id, email, name, role, created_at, email_confirmed, sso_created FROM accounts WHERE id = ?`, string(id)).
		Scan(&a.ID, &a.Email, &a.Name, &a.Role, timeColumn(&a.CreatedAt), &a.EmailConfirmed, &a.SSOCreated)
	if err != nil {
		return port.Account{}, fmt.Errorf("account %s: %w", id, classify(err))
	}

	return a, nil
}

func (t *tx) AccountByEmail(ctx context.Context, email string) (port.Account, port.PasswordHash, error) {
	var a port.Account
	var h port.PasswordHash
	err := t.sql.QueryRowContext(ctx, `
		SELECT id, email, name, role, created_at, email_confirmed, sso_created, password_hash FROM accounts WHERE email = ?`, email).
		Scan(&a.ID, &a.Email, &a.Name, &a.Role, timeColumn(&a.CreatedAt), &a.EmailConfirmed, &a.SSOCreated, &h)
	if err != nil {
		return port.Account{}, "", fmt.Errorf("account by email: %w", classify(err))
	}

	return a, h, nil
}

const sessionColumns = `s.id, s.account_id, s.access_hash, s.access_expires_at, s.refresh_hash, s.refresh_expires_at, s.revoked`

func (t *tx) CreateSession(ctx context.Context, s port.SessionRecord) error {
	_, err := t.exec(ctx, `
		INSERT INTO sessions (id, account_id, access_hash, access_expires_at, refresh_hash, refresh_expires_at, revoked)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		string(s.ID), string(s.AccountID),
		s.Current.AccessHash[:], timeText(s.Current.AccessExpiresAt),
		s.Current.RefreshHash[:], timeText(s.Current.RefreshExpiresAt),
		s.Revoked)
	if err != nil {
		return fmt.Errorf("create session %s: %w", s.ID, err)
	}

	return nil
}

func (t *tx) SessionByAccess(ctx context.Context, h port.TokenHash) (port.SessionRecord, error) {
	s, err := scanSession(t.sql.QueryRowContext(ctx, `
		SELECT `+sessionColumns+` FROM sessions s WHERE s.access_hash = ?`, h[:]))
	if err != nil {
		return port.SessionRecord{}, fmt.Errorf("session by access token: %w", err)
	}

	return s, nil
}

func (t *tx) Session(ctx context.Context, id port.SessionID) (port.SessionRecord, error) {
	s, err := scanSession(t.sql.QueryRowContext(ctx, `
		SELECT `+sessionColumns+` FROM sessions s WHERE s.id = ?`, string(id)))
	if err != nil {
		return port.SessionRecord{}, fmt.Errorf("session %s: %w", id, err)
	}

	return s, nil
}

func (t *tx) SessionByRefresh(ctx context.Context, h port.TokenHash) (port.SessionRecord, error) {
	s, err := scanSession(t.sql.QueryRowContext(ctx, `
		SELECT `+sessionColumns+`
		FROM session_refresh_hashes r JOIN sessions s ON s.id = r.session_id
		WHERE r.hash = ?`, h[:]))
	if err != nil {
		return port.SessionRecord{}, fmt.Errorf("session by refresh token: %w", err)
	}

	return s, nil
}

func scanSession(row *sql.Row) (port.SessionRecord, error) {
	var s port.SessionRecord
	err := row.Scan(&s.ID, &s.AccountID,
		hashColumn(s.Current.AccessHash[:]), timeColumn(&s.Current.AccessExpiresAt),
		hashColumn(s.Current.RefreshHash[:]), timeColumn(&s.Current.RefreshExpiresAt),
		&s.Revoked)
	if err != nil {
		return port.SessionRecord{}, classify(err)
	}

	return s, nil
}

// RotateSession checks the session's own access hash itself, since the
// UNIQUE constraint lets a row keep its value while CreateSession counts that
// hash as taken.
func (t *tx) RotateSession(ctx context.Context, id port.SessionID, next port.SessionHashes) error {
	var keepsAccessHash bool
	err := t.sql.QueryRowContext(ctx, `SELECT access_hash = ? FROM sessions WHERE id = ?`, next.AccessHash[:], string(id)).
		Scan(&keepsAccessHash)
	if err != nil {
		return fmt.Errorf("rotate session %s: %w", id, classify(err))
	}
	if keepsAccessHash {
		return fmt.Errorf("rotate session %s: next access hash is the current one: %w", id, port.ErrConflict)
	}

	_, err = t.exec(ctx, `
		UPDATE sessions SET access_hash = ?, access_expires_at = ?, refresh_hash = ?, refresh_expires_at = ?
		WHERE id = ?`,
		next.AccessHash[:], timeText(next.AccessExpiresAt),
		next.RefreshHash[:], timeText(next.RefreshExpiresAt),
		string(id))
	if err != nil {
		return fmt.Errorf("rotate session %s: %w", id, err)
	}

	return nil
}

func (t *tx) RevokeSession(ctx context.Context, id port.SessionID) error {
	var revoked bool
	if err := t.sql.QueryRowContext(ctx, `SELECT revoked FROM sessions WHERE id = ?`, string(id)).Scan(&revoked); err != nil {
		return fmt.Errorf("revoke session %s: %w", id, classify(err))
	}
	if revoked {
		return fmt.Errorf("revoke session %s: already revoked: %w", id, port.ErrConflict)
	}

	if _, err := t.exec(ctx, `UPDATE sessions SET revoked = 1 WHERE id = ?`, string(id)); err != nil {
		return fmt.Errorf("revoke session %s: %w", id, err)
	}

	return nil
}

func (t *tx) CreateInvite(ctx context.Context, inv port.InviteRecord) error {
	_, err := t.exec(ctx, `
		INSERT INTO invites (id, code_hash, email, role, expires_at, created_by, accepted, team, team_role)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(inv.ID), inv.CodeHash[:], inv.Email, string(inv.Role), timeText(inv.ExpiresAt), string(inv.CreatedBy),
		inv.Accepted, nullable(inv.Team), nullable(inv.TeamRole))
	if err != nil {
		return fmt.Errorf("create invite %s: %w", inv.ID, err)
	}

	return nil
}

func (t *tx) InviteByCode(ctx context.Context, h port.TokenHash) (port.InviteRecord, error) {
	var (
		inv            port.InviteRecord
		team, teamRole sql.NullString
	)
	err := t.sql.QueryRowContext(ctx, `
		SELECT id, code_hash, email, role, expires_at, created_by, accepted, team, team_role FROM invites WHERE code_hash = ?`, h[:]).
		Scan(&inv.ID, hashColumn(inv.CodeHash[:]), &inv.Email, &inv.Role, timeColumn(&inv.ExpiresAt), &inv.CreatedBy,
			&inv.Accepted, &team, &teamRole)
	if err != nil {
		return port.InviteRecord{}, fmt.Errorf("invite by code: %w", classify(err))
	}

	inv.Team, inv.TeamRole = port.TeamID(team.String), port.TeamRole(teamRole.String)

	return inv, nil
}

func (t *tx) AcceptInvite(ctx context.Context, id port.InviteID) error {
	var accepted bool
	if err := t.sql.QueryRowContext(ctx, `SELECT accepted FROM invites WHERE id = ?`, string(id)).Scan(&accepted); err != nil {
		return fmt.Errorf("accept invite %s: %w", id, classify(err))
	}
	if accepted {
		return fmt.Errorf("accept invite %s: already accepted: %w", id, port.ErrConflict)
	}

	if _, err := t.exec(ctx, `UPDATE invites SET accepted = 1 WHERE id = ?`, string(id)); err != nil {
		return fmt.Errorf("accept invite %s: %w", id, err)
	}

	return nil
}

const computerColumns = `owner, state, since, detail, failure_cause, failure_fix, checkpoint, held_sites, held_tabs`

func (t *tx) Computer(ctx context.Context, owner port.AccountID) (port.ComputerRecord, error) {
	rec, err := scanComputer(t.sql.QueryRowContext(ctx, `SELECT `+computerColumns+` FROM computers WHERE owner = ?`, string(owner)))
	if err != nil {
		return port.ComputerRecord{}, fmt.Errorf("computer of %s: %w", owner, classify(err))
	}

	return rec, nil
}

func (t *tx) PutComputer(ctx context.Context, rec port.ComputerRecord) error {
	var cause, fix sql.NullString
	if f := rec.Status.Failure; f != nil {
		cause = sql.NullString{String: string(f.Cause), Valid: true}
		fix = sql.NullString{String: f.Fix, Valid: true}
	}

	sites, err := json.Marshal(append([]string{}, rec.HeldSites...))
	if err != nil {
		return fmt.Errorf("put computer of %s: %w", rec.Owner, err)
	}

	tabs, err := json.Marshal(append([]port.TabID{}, rec.HeldTabs...))
	if err != nil {
		return fmt.Errorf("put computer of %s: %w", rec.Owner, err)
	}

	_, err = t.exec(ctx, `
		INSERT INTO computers (`+computerColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (owner) DO UPDATE SET state = excluded.state, since = excluded.since, detail = excluded.detail,
			failure_cause = excluded.failure_cause, failure_fix = excluded.failure_fix, checkpoint = excluded.checkpoint,
			held_sites = excluded.held_sites, held_tabs = excluded.held_tabs`,
		string(rec.Owner), string(rec.Status.State), timeText(rec.Status.Since), string(rec.Status.Detail),
		cause, fix, string(rec.Checkpoint), string(sites), string(tabs))
	if err != nil {
		return fmt.Errorf("put computer of %s: %w", rec.Owner, err)
	}

	return nil
}

func (t *tx) Computers(ctx context.Context) ([]port.ComputerRecord, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+computerColumns+` FROM computers ORDER BY owner`)
	if err != nil {
		return nil, fmt.Errorf("computers: %w", classify(err))
	}
	defer func() { _ = rows.Close() }()

	var records []port.ComputerRecord
	for rows.Next() {
		rec, err := scanComputer(rows)
		if err != nil {
			return nil, fmt.Errorf("computers: %w", err)
		}
		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("computers: %w", classify(err))
	}

	return records, nil
}

func scanComputer(row interface{ Scan(dest ...any) error }) (port.ComputerRecord, error) {
	var (
		rec         port.ComputerRecord
		cause, fix  sql.NullString
		sites, tabs string
	)
	err := row.Scan(&rec.Owner, &rec.Status.State, timeColumn(&rec.Status.Since), &rec.Status.Detail, &cause, &fix,
		&rec.Checkpoint, &sites, &tabs)
	if err != nil {
		return port.ComputerRecord{}, err
	}
	if err := json.Unmarshal([]byte(sites), &rec.HeldSites); err != nil {
		return port.ComputerRecord{}, fmt.Errorf("held sites of %s: %w", rec.Owner, err)
	}
	if len(rec.HeldSites) == 0 {
		rec.HeldSites = nil
	}
	if err := json.Unmarshal([]byte(tabs), &rec.HeldTabs); err != nil {
		return port.ComputerRecord{}, fmt.Errorf("held tabs of %s: %w", rec.Owner, err)
	}
	if len(rec.HeldTabs) == 0 {
		rec.HeldTabs = nil
	}
	if cause.Valid {
		rec.Status.Failure = &port.ComputerFailure{Cause: port.FailureCause(cause.String), Fix: fix.String}
	}

	return rec, nil
}

// AppendEvents inserts the events in one statement, so a taken ID appends
// none of them.
func (t *tx) AppendEvents(ctx context.Context, events ...port.Event) error {
	if len(events) == 0 {
		return nil
	}

	const row = "(?, ?, ?, ?, ?, ?, ?, ?, ?)"
	args := make([]any, 0, 9*len(events))
	for _, e := range events {
		args = append(args, string(e.ID), e.Stream, string(e.Kind), e.KindVersion, timeText(e.Time), e.Actor,
			string(e.Payload), string(e.Team), e.Recorded)
	}

	_, err := t.exec(ctx, `INSERT INTO events (id, stream, kind, kind_version, time, actor, payload, team, recorded) VALUES `+
		strings.Repeat(row+", ", len(events)-1)+row, args...)
	if err != nil {
		return fmt.Errorf("append %d events: %w", len(events), err)
	}

	return nil
}

func (t *tx) Events(ctx context.Context, after int64, limit int) ([]port.Event, error) {
	events, err := t.events(ctx, limit, `
		SELECT seq, id, stream, kind, kind_version, time, actor, payload, team, recorded FROM events
		WHERE seq > ? ORDER BY seq LIMIT ?`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("events after %d: %w", after, err)
	}

	return events, nil
}

func (t *tx) StreamEvents(ctx context.Context, stream string, after int64, limit int) ([]port.Event, error) {
	events, err := t.events(ctx, limit, `
		SELECT seq, id, stream, kind, kind_version, time, actor, payload, team, recorded FROM events
		WHERE stream = ? AND seq > ? ORDER BY seq LIMIT ?`, stream, after, limit)
	if err != nil {
		return nil, fmt.Errorf("events of %s after %d: %w", stream, after, err)
	}

	return events, nil
}

// events runs query, whose last argument is limit, and scans the events it
// selects.
func (t *tx) events(ctx context.Context, limit int, query string, args ...any) ([]port.Event, error) {
	// SQLite reads a negative LIMIT as no limit at all.
	if limit <= 0 {
		return nil, nil
	}

	rows, err := t.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, classify(err)
	}
	defer func() { _ = rows.Close() }()

	var events []port.Event
	for rows.Next() {
		var e port.Event
		var payload string
		if err := rows.Scan(&e.Seq, &e.ID, &e.Stream, &e.Kind, &e.KindVersion, timeColumn(&e.Time), &e.Actor,
			&payload, &e.Team, &e.Recorded); err != nil {
			return nil, err
		}
		e.Payload = json.RawMessage(payload)
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(err)
	}

	return events, nil
}

func timeText(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// timeColumn scans the text timeText stored into *t.
func timeColumn(t *time.Time) sql.Scanner {
	return (*timeScanner)(t)
}

type timeScanner time.Time

func (s *timeScanner) Scan(src any) error {
	text, ok := src.(string)
	if !ok {
		return fmt.Errorf("time column holds %T, want text", src)
	}

	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return fmt.Errorf("time column: %w", err)
	}
	*s = timeScanner(t)

	return nil
}

// hashColumn scans a SHA-256 sized hash, a token hash or a call digest,
// into the array dst slices, and refuses a value of any other length, which
// copying would pad or cut without a word.
func hashColumn(dst []byte) sql.Scanner {
	return hashScanner(dst)
}

type hashScanner []byte

func (s hashScanner) Scan(src any) error {
	b, ok := src.([]byte)
	if !ok || len(b) != len(s) {
		return fmt.Errorf("hash column holds %T of %d bytes, want %d bytes", src, len(b), len(s))
	}
	copy(s, b)

	return nil
}
