package dal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// step is one forward-only schema change. Its name is what the database
// records, so a released step keeps its name and its SQL for good; a change
// to the schema is a new step at the end of the list.
type step struct {
	name string
	sql  string
}

// Times are stored as RFC 3339 text in UTC, which keeps every nanosecond of
// every time.Time and reads in a database shell.
var schema = []step{
	{name: "create-setup", sql: `
		CREATE TABLE setup (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			token_hash BLOB,
			claimed INTEGER NOT NULL CHECK (claimed IN (0, 1)),
			CHECK ((token_hash IS NULL) = (claimed = 1))
		) STRICT`},
	{name: "create-accounts", sql: `
		CREATE TABLE accounts (
			id TEXT PRIMARY KEY,
			email TEXT NOT NULL COLLATE NOCASE UNIQUE,
			name TEXT NOT NULL,
			role TEXT NOT NULL,
			password_hash TEXT NOT NULL CHECK (password_hash <> ''),
			created_at TEXT NOT NULL
		) STRICT`},
	// session_refresh_hashes holds every refresh hash a session has had, the
	// current one included, so one primary key keeps each hash unique across
	// all sessions and their history. The triggers fill it, which keeps a
	// session write and its history one statement that succeeds or fails whole.
	{name: "create-sessions", sql: `
		CREATE TABLE sessions (
			id TEXT PRIMARY KEY,
			account_id TEXT NOT NULL REFERENCES accounts (id),
			access_hash BLOB NOT NULL UNIQUE,
			access_expires_at TEXT NOT NULL,
			refresh_hash BLOB NOT NULL,
			refresh_expires_at TEXT NOT NULL,
			revoked INTEGER NOT NULL DEFAULT 0 CHECK (revoked IN (0, 1))
		) STRICT;
		CREATE TABLE session_refresh_hashes (
			hash BLOB PRIMARY KEY,
			session_id TEXT NOT NULL REFERENCES sessions (id)
		) STRICT, WITHOUT ROWID;
		CREATE TRIGGER sessions_keep_created_refresh_hash AFTER INSERT ON sessions BEGIN
			INSERT INTO session_refresh_hashes (hash, session_id) VALUES (NEW.refresh_hash, NEW.id);
		END;
		CREATE TRIGGER sessions_keep_rotated_refresh_hash AFTER UPDATE OF refresh_hash ON sessions BEGIN
			INSERT INTO session_refresh_hashes (hash, session_id) VALUES (NEW.refresh_hash, NEW.id);
		END`},
	{name: "create-invites", sql: `
		CREATE TABLE invites (
			id TEXT PRIMARY KEY,
			code_hash BLOB NOT NULL UNIQUE,
			email TEXT NOT NULL,
			role TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			created_by TEXT NOT NULL REFERENCES accounts (id),
			accepted INTEGER NOT NULL DEFAULT 0 CHECK (accepted IN (0, 1))
		) STRICT`},
	// AUTOINCREMENT never hands out a seq again, and with one writer at a time
	// seqs rise in commit order.
	{name: "create-event-log", sql: `
		CREATE TABLE events (
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			id TEXT NOT NULL UNIQUE,
			stream TEXT NOT NULL,
			kind TEXT NOT NULL,
			kind_version INTEGER NOT NULL,
			time TEXT NOT NULL,
			actor TEXT NOT NULL,
			payload TEXT NOT NULL CHECK (json_valid(payload))
		) STRICT`},
	// A failure is its two columns, both NULL when the computer has none. An
	// empty checkpoint means none, as port.ComputerRecord has it.
	{name: "create-computers", sql: `
		CREATE TABLE computers (
			owner TEXT PRIMARY KEY REFERENCES accounts (id),
			state TEXT NOT NULL,
			since TEXT NOT NULL,
			detail TEXT NOT NULL,
			failure_cause TEXT,
			failure_fix TEXT,
			checkpoint TEXT NOT NULL,
			CHECK ((failure_cause IS NULL) = (failure_fix IS NULL))
		) STRICT`},
	{name: "create-blobs", sql: `
		CREATE TABLE blobs (
			ref TEXT PRIMARY KEY,
			data BLOB NOT NULL
		) STRICT`},
	{name: "create-bots", sql: `
		CREATE TABLE bots (
			id TEXT PRIMARY KEY,
			owner TEXT NOT NULL REFERENCES accounts (id),
			name TEXT NOT NULL,
			avatar TEXT NOT NULL,
			model_provider TEXT NOT NULL,
			model_id TEXT NOT NULL,
			instructions TEXT NOT NULL,
			status TEXT NOT NULL,
			created_at TEXT NOT NULL
		) STRICT;
		CREATE INDEX bots_by_owner ON bots (owner)`},
	// The partial index lets a bot hold any number of ended tasks and at most
	// one that has not ended, the states port.TaskState.Ended names.
	{name: "create-tasks", sql: `
		CREATE TABLE tasks (
			id TEXT PRIMARY KEY,
			bot TEXT NOT NULL REFERENCES bots (id),
			state TEXT NOT NULL,
			problem TEXT NOT NULL,
			stopped INTEGER NOT NULL CHECK (stopped IN (0, 1)),
			created_at TEXT NOT NULL
		) STRICT;
		CREATE UNIQUE INDEX tasks_one_open_per_bot ON tasks (bot) WHERE state NOT IN ('done', 'failed')`},
	// seq keeps the order messages were appended. It is an explicit INTEGER
	// PRIMARY KEY because VACUUM, which every backup runs, may renumber the
	// rowids of a table without one.
	{name: "create-transcripts", sql: `
		CREATE TABLE transcript_messages (
			seq INTEGER PRIMARY KEY,
			bot TEXT NOT NULL REFERENCES bots (id),
			message TEXT NOT NULL CHECK (json_valid(message))
		) STRICT;
		CREATE INDEX transcript_messages_by_bot ON transcript_messages (bot)`},
	// seq keeps the order calls were created, for the reason transcripts
	// have theirs.
	{name: "create-tool-calls", sql: `
		CREATE TABLE tool_calls (
			seq INTEGER PRIMARY KEY,
			task TEXT NOT NULL REFERENCES tasks (id),
			id TEXT NOT NULL,
			tool TEXT NOT NULL,
			effect TEXT NOT NULL,
			digest BLOB NOT NULL,
			status TEXT NOT NULL,
			approval TEXT NOT NULL,
			result_bytes INTEGER NOT NULL,
			UNIQUE (task, id)
		) STRICT`},
	// A decision is its three columns, all NULL while the card waits. Only a
	// person allows: a lapse, a stop or an abandoned call denies.
	{name: "create-approvals", sql: `
		CREATE TABLE approvals (
			id TEXT PRIMARY KEY,
			task TEXT NOT NULL,
			call_id TEXT NOT NULL,
			tool TEXT NOT NULL,
			digest BLOB NOT NULL,
			action TEXT NOT NULL,
			target TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			verdict TEXT CHECK (verdict IN ('allow_once', 'deny')),
			source TEXT CHECK (source IN ('person', 'expiry', 'stop', 'abandoned')),
			decided_at TEXT,
			FOREIGN KEY (task, call_id) REFERENCES tool_calls (task, id),
			CHECK ((verdict IS NULL) = (source IS NULL) AND (verdict IS NULL) = (decided_at IS NULL)),
			CHECK (verdict IS NOT 'allow_once' OR source = 'person')
		) STRICT`},
	// at is Unix nanoseconds rather than text, so a budget's range compares
	// as numbers.
	{name: "create-usage", sql: `
		CREATE TABLE usage (
			account TEXT NOT NULL REFERENCES accounts (id),
			bot TEXT NOT NULL REFERENCES bots (id),
			task TEXT NOT NULL REFERENCES tasks (id),
			model_provider TEXT NOT NULL,
			model_id TEXT NOT NULL,
			input INTEGER NOT NULL,
			cached_input INTEGER NOT NULL,
			output INTEGER NOT NULL,
			at INTEGER NOT NULL
		) STRICT;
		CREATE INDEX usage_by_account ON usage (account, at);
		CREATE INDEX usage_by_task ON usage (task)`},
	{name: "create-account-images", sql: `
		CREATE TABLE account_images (
			account TEXT NOT NULL REFERENCES accounts (id),
			ref TEXT NOT NULL,
			PRIMARY KEY (account, ref)
		) STRICT, WITHOUT ROWID`},
	// seq keeps the order messages were held, for the reason transcripts
	// have theirs.
	{name: "create-held-messages", sql: `
		CREATE TABLE held_messages (
			seq INTEGER PRIMARY KEY,
			bot TEXT NOT NULL REFERENCES bots (id),
			message TEXT NOT NULL CHECK (json_valid(message))
		) STRICT;
		CREATE INDEX held_messages_by_bot ON held_messages (bot)`},
	// A database that a dalbang which built this index in create-event-log
	// migrated already has it, hence IF NOT EXISTS.
	{name: "index-events-by-stream", sql: `
		CREATE INDEX IF NOT EXISTS events_by_stream ON events (stream, seq)`},
	// approvals is rebuilt because SQLite cannot change a CHECK in place: a
	// card now carries its vault item, Auto Review verdict, taint and the
	// rule scope an always_allow saves, a chat card has no expiry, and a
	// decision may be always_allow, which names the rule it saved. review and
	// scope hold the JSON of port.AutoReview and port.RuleScope. Nothing
	// references approvals, so dropping the old table checks no foreign key.
	{name: "rebuild-approvals-for-rules-and-review", sql: `
		CREATE TABLE approvals_next (
			id TEXT PRIMARY KEY,
			task TEXT NOT NULL,
			call_id TEXT NOT NULL,
			tool TEXT NOT NULL,
			digest BLOB NOT NULL,
			action TEXT NOT NULL,
			target TEXT NOT NULL,
			vault_item TEXT NOT NULL,
			review TEXT CHECK (json_valid(review)),
			taint TEXT NOT NULL,
			scope TEXT CHECK (json_valid(scope)),
			expires_at TEXT,
			verdict TEXT CHECK (verdict IN ('allow_once', 'always_allow', 'deny')),
			source TEXT CHECK (source IN ('person', 'expiry', 'stop', 'abandoned')),
			decided_at TEXT,
			rule TEXT,
			FOREIGN KEY (task, call_id) REFERENCES tool_calls (task, id),
			CHECK ((verdict IS NULL) = (source IS NULL) AND (verdict IS NULL) = (decided_at IS NULL)),
			CHECK (verdict NOT IN ('allow_once', 'always_allow') OR source = 'person'),
			CHECK ((verdict IS 'always_allow') = (rule IS NOT NULL))
		) STRICT;
		INSERT INTO approvals_next (id, task, call_id, tool, digest, action, target, vault_item, taint, expires_at,
			verdict, source, decided_at)
		SELECT id, task, call_id, tool, digest, action, target, '', '', expires_at, verdict, source, decided_at
		FROM approvals;
		DROP TABLE approvals;
		ALTER TABLE approvals_next RENAME TO approvals`},
	// scope holds the JSON of port.RuleScope.
	{name: "create-rules", sql: `
		CREATE TABLE rules (
			id TEXT PRIMARY KEY,
			owner TEXT NOT NULL REFERENCES accounts (id),
			kind TEXT NOT NULL CHECK (kind IN ('allow', 'ask_first')),
			scope TEXT NOT NULL CHECK (json_valid(scope)),
			created_at TEXT NOT NULL
		) STRICT;
		CREATE INDEX rules_by_owner ON rules (owner)`},
	// Every key and value column holds an age v1 file, whose first 22 bytes
	// are its header line, so the table itself refuses plaintext. origins
	// holds a JSON array of port.Origin; task is NULL for an item that serves
	// no one task.
	{name: "create-vault", sql: `
		CREATE TABLE vault_keys (
			account TEXT PRIMARY KEY REFERENCES accounts (id),
			wrapped BLOB NOT NULL CHECK (substr(wrapped, 1, 22) = X'6167652D656E6372797074696F6E2E6F72672F76310A'),
			created_at TEXT NOT NULL
		) STRICT;
		CREATE TABLE vault_items (
			id TEXT PRIMARY KEY,
			owner TEXT NOT NULL REFERENCES accounts (id),
			name TEXT NOT NULL,
			kind TEXT NOT NULL,
			origins TEXT NOT NULL CHECK (json_valid(origins)),
			username TEXT NOT NULL,
			card_last4 TEXT NOT NULL,
			env_name TEXT NOT NULL,
			task TEXT REFERENCES tasks (id),
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			sealed BLOB NOT NULL CHECK (substr(sealed, 1, 22) = X'6167652D656E6372797074696F6E2E6F72672F76310A'),
			UNIQUE (owner, name)
		) STRICT`},
	// A closure is its three columns, NULL while the request waits, and only
	// a submission names an item.
	{name: "create-secure-forms", sql: `
		CREATE TABLE secure_forms (
			id TEXT PRIMARY KEY,
			task TEXT NOT NULL REFERENCES tasks (id),
			kind TEXT NOT NULL,
			name TEXT NOT NULL,
			origins TEXT NOT NULL CHECK (json_valid(origins)),
			env_name TEXT NOT NULL,
			reason TEXT NOT NULL,
			expires_at TEXT,
			outcome TEXT CHECK (outcome IN ('submitted', 'declined', 'expired', 'stopped')),
			item TEXT,
			closed_at TEXT,
			CHECK ((outcome IS NULL) = (closed_at IS NULL)),
			CHECK ((outcome IS 'submitted') = (item IS NOT NULL))
		) STRICT`},
	// Sealed values that left the vault, kept for the output scrubber.
	{name: "create-vault-retired", sql: `
		CREATE TABLE vault_retired (
			seq INTEGER PRIMARY KEY,
			owner TEXT NOT NULL REFERENCES accounts (id),
			sealed BLOB NOT NULL CHECK (substr(sealed, 1, 22) = X'6167652D656E6372797074696F6E2E6F72672F76310A')
		) STRICT;
		CREATE INDEX vault_retired_owner ON vault_retired (owner, seq)`},
	// Every task stored before origins were kept started from a chat
	// message, the only way a task started then.
	{name: "add-task-origin", sql: `
		ALTER TABLE tasks ADD COLUMN origin TEXT NOT NULL DEFAULT 'chat' CHECK (origin IN ('chat', 'background'))`},
}

// migrate applies the steps the database lacks, in order, in one
// transaction, after backing up a database that holds anything.
func migrate(ctx context.Context, db *sql.DB, path string, steps []step) error {
	var objects int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema`).Scan(&objects); err != nil {
		return fmt.Errorf("read schema of %s: %w", path, err)
	}

	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS migration_steps (name TEXT PRIMARY KEY) STRICT`); err != nil {
		return fmt.Errorf("create migration record in %s: %w", path, err)
	}

	pending, err := pendingSteps(ctx, db, steps)
	if err != nil {
		return fmt.Errorf("migrate %s: %w", path, err)
	}
	if len(pending) == 0 {
		return nil
	}

	if objects > 0 {
		if err := backup(ctx, db, path, pending[0].name); err != nil {
			return err
		}
	}

	if err := apply(ctx, db, steps); err != nil {
		return fmt.Errorf("migrate %s: %w", path, err)
	}

	return nil
}

// apply runs under the write lock and reads the record again there, since
// another process may have migrated the database since migrate read it.
func apply(ctx context.Context, db *sql.DB, steps []step) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	pending, err := pendingSteps(ctx, tx, steps)
	if err != nil {
		return err
	}

	for _, s := range pending {
		if _, err := tx.ExecContext(ctx, s.sql); err != nil {
			return fmt.Errorf("step %s: %w", s.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO migration_steps (name) VALUES (?)`, s.name); err != nil {
			return fmt.Errorf("record step %s: %w", s.name, err)
		}
	}

	return tx.Commit()
}

// backup copies the database next to its file before the step named before
// runs, so an operator can go back to the copy if the migration goes wrong.
func backup(ctx context.Context, db *sql.DB, path, before string) error {
	name := filepath.Clean(fmt.Sprintf("%s.%s.before-%s.bak", path, time.Now().UTC().Format("20060102T150405Z"), before))

	// VACUUM INTO accepts an empty file, and creating it here keeps the copy
	// of the password hashes as private as the database.
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create backup: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("create backup: %w", err)
	}

	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, name); err != nil {
		return fmt.Errorf("back up %s to %s: %w", path, name, errors.Join(err, os.Remove(name)))
	}

	slog.InfoContext(ctx, "backed up the database before migrating it", "backup", name, "next_step", before)

	return nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// pendingSteps returns the steps the database lacks, in order. It refuses a
// database that records a step steps does not hold, since only a newer
// dalbang writes one and this binary cannot know what that step changed.
func pendingSteps(ctx context.Context, q querier, steps []step) ([]step, error) {
	applied, err := appliedSteps(ctx, q)
	if err != nil {
		return nil, err
	}

	known := make(map[string]bool, len(steps))
	var pending []step
	for _, s := range steps {
		known[s.name] = true
		if !applied[s.name] {
			pending = append(pending, s)
		}
	}

	for name := range applied {
		if !known[name] {
			return nil, fmt.Errorf("the database records migration step %q, which this dalbang does not have: "+
				"the binary is older than the database. Run the dalbang release that migrated it or a newer one, "+
				"or restore the backup taken before that step", name)
		}
	}

	return pending, nil
}

func appliedSteps(ctx context.Context, q querier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM migration_steps`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	applied := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		applied[name] = true
	}

	return applied, rows.Err()
}
