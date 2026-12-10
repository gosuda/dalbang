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
	// Memory, routines, skills, MCP servers and pages. A run's times are Unix
	// nanoseconds, as usage's are, so the run window compares as numbers. A
	// run keeps its account and outlives its routine, so deleting a routine
	// does not lift its account's hourly limit.
	// Every sealed column holds an age v1 file, as the vault's do; the client
	// secret's check spells the header as text, the same bytes. A page ID
	// is the 26 base32 letters of port.NewPageID. Vault items that triggers
	// and servers name sit inside their JSON, so deleting an item leaves the
	// reference, which then fails at use.
	{name: "create-automation", sql: `
		CREATE TABLE memory_entries (
			id TEXT PRIMARY KEY,
			bot TEXT NOT NULL REFERENCES bots (id),
			kind TEXT NOT NULL CHECK (kind IN ('preference', 'rule', 'fact', 'work_log')),
			text TEXT NOT NULL,
			source_kind TEXT NOT NULL CHECK (source_kind IN ('chat', 'tool_call')),
			source_task TEXT NOT NULL REFERENCES tasks (id),
			source_call TEXT NOT NULL,
			proposed_by TEXT NOT NULL REFERENCES accounts (id),
			state TEXT NOT NULL CHECK (state IN ('pending', 'active', 'rejected')),
			untrusted INTEGER NOT NULL CHECK (untrusted IN (0, 1)),
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			CHECK ((source_kind = 'chat') = (source_call = ''))
		) STRICT;
		CREATE INDEX memory_entries_by_bot ON memory_entries (bot);
		CREATE TABLE routines (
			id TEXT PRIMARY KEY,
			bot TEXT NOT NULL REFERENCES bots (id),
			name TEXT NOT NULL,
			instructions TEXT NOT NULL,
			paused TEXT NOT NULL CHECK (paused IN ('', 'owner', 'run_limit', 'budget')),
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		) STRICT;
		CREATE INDEX routines_by_bot ON routines (bot);
		CREATE TABLE routine_triggers (
			id TEXT PRIMARY KEY,
			routine TEXT NOT NULL REFERENCES routines (id) ON DELETE CASCADE,
			position INTEGER NOT NULL,
			kind TEXT NOT NULL CHECK (kind IN ('schedule', 'webhook', 'page_watch', 'email')),
			spec TEXT NOT NULL CHECK (json_valid(spec)),
			key_hash BLOB UNIQUE CHECK (length(key_hash) = 32),
			cursor TEXT NOT NULL,
			checked_at TEXT,
			UNIQUE (routine, position),
			CHECK ((kind = 'webhook') = (key_hash IS NOT NULL))
		) STRICT;
		CREATE TABLE routine_runs (
			id TEXT PRIMARY KEY,
			routine TEXT NOT NULL,
			account TEXT NOT NULL REFERENCES accounts (id),
			trigger_id TEXT NOT NULL,
			test INTEGER NOT NULL CHECK (test IN (0, 1)),
			task TEXT UNIQUE REFERENCES tasks (id),
			started_at INTEGER NOT NULL,
			ended_at INTEGER,
			outcome TEXT NOT NULL CHECK (outcome IN ('running', 'succeeded', 'stopped', 'failed', 'skipped')),
			failure_cause TEXT,
			failure_fix TEXT,
			skip TEXT NOT NULL,
			CHECK ((test = 1) = (trigger_id = '')),
			CHECK ((outcome = 'running') = (ended_at IS NULL)),
			CHECK ((outcome = 'failed') = (failure_cause IS NOT NULL) AND (failure_cause IS NULL) = (failure_fix IS NULL)),
			CHECK ((outcome = 'skipped') = (skip <> ''))
		) STRICT;
		CREATE INDEX routine_runs_by_routine ON routine_runs (routine, started_at);
		CREATE INDEX routine_runs_by_account ON routine_runs (account, started_at);
		CREATE TABLE skills (
			id TEXT PRIMARY KEY,
			owner TEXT NOT NULL REFERENCES accounts (id),
			name TEXT NOT NULL,
			description TEXT NOT NULL,
			instructions TEXT NOT NULL,
			files TEXT NOT NULL CHECK (json_valid(files)),
			team TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE (owner, name)
		) STRICT;
		CREATE TABLE mcp_servers (
			id TEXT PRIMARY KEY,
			owner TEXT NOT NULL REFERENCES accounts (id),
			name TEXT NOT NULL,
			transport TEXT NOT NULL CHECK (json_valid(transport)),
			auth TEXT NOT NULL CHECK (json_valid(auth)),
			enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
			state TEXT NOT NULL CHECK (state IN ('ready', 'needs_sign_in', 'failed')),
			problem TEXT NOT NULL,
			tools TEXT NOT NULL CHECK (json_valid(tools)),
			oauth_issuer TEXT,
			oauth_client_id TEXT,
			oauth_redirect_uri TEXT,
			oauth_client_secret BLOB CHECK (substr(oauth_client_secret, 1, 22) = CAST('age-encryption.org/v1' || char(10) AS BLOB)),
			oauth_tokens BLOB CHECK (substr(oauth_tokens, 1, 22) = X'6167652D656E6372797074696F6E2E6F72672F76310A'),
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE (owner, name),
			CHECK ((oauth_issuer IS NULL) = (oauth_client_id IS NULL) AND (oauth_issuer IS NULL) = (oauth_redirect_uri IS NULL)),
			CHECK (oauth_issuer IS NOT NULL OR (oauth_client_secret IS NULL AND oauth_tokens IS NULL))
		) STRICT;
		CREATE TABLE mcp_sign_ins (
			state_hash BLOB PRIMARY KEY CHECK (length(state_hash) = 32),
			server TEXT NOT NULL REFERENCES mcp_servers (id) ON DELETE CASCADE,
			verifier BLOB NOT NULL CHECK (substr(verifier, 1, 22) = X'6167652D656E6372797074696F6E2E6F72672F76310A'),
			redirect_uri TEXT NOT NULL,
			expires_at TEXT NOT NULL
		) STRICT, WITHOUT ROWID;
		CREATE TABLE pages (
			id TEXT PRIMARY KEY CHECK (length(id) = 26 AND id NOT GLOB '*[^A-Z2-7]*'),
			bot TEXT NOT NULL REFERENCES bots (id),
			title TEXT NOT NULL,
			format TEXT NOT NULL CHECK (format IN ('markdown', 'html')),
			body TEXT NOT NULL,
			access TEXT NOT NULL CHECK (access IN ('private', 'account', 'link')),
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		) STRICT;
		CREATE INDEX pages_by_bot ON pages (bot)`},
	// held_sites is the JSON array of port.ComputerRecord.HeldSites. A
	// checkpoint saved before it was kept restores holding nothing.
	{name: "add-computer-held-sites", sql: `
		ALTER TABLE computers ADD COLUMN held_sites TEXT NOT NULL DEFAULT '[]' CHECK (json_type(held_sites) = 'array')`},
	// A subscription has no account column: its session names the account,
	// so the two cannot disagree. An attention's end is its three columns,
	// all NULL while it is open; next_at is NULL on the ladder's last rung.
	// Times are RFC 3339 text of varying width, so due attentions are
	// compared in Go, not by an index on next_at.
	{name: "create-native-attention", sql: `
		CREATE TABLE app_codes (
			hash BLOB PRIMARY KEY CHECK (length(hash) = 32),
			account TEXT NOT NULL REFERENCES accounts (id),
			redirect TEXT NOT NULL,
			challenge TEXT NOT NULL CHECK (length(challenge) = 43),
			expires_at TEXT NOT NULL
		) STRICT, WITHOUT ROWID;
		CREATE TABLE push_key (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			pkcs8 BLOB NOT NULL
		) STRICT;
		CREATE TABLE push_subscriptions (
			id TEXT PRIMARY KEY,
			session TEXT NOT NULL REFERENCES sessions (id),
			endpoint TEXT NOT NULL UNIQUE,
			p256dh BLOB NOT NULL CHECK (length(p256dh) = 65),
			auth BLOB NOT NULL CHECK (length(auth) = 16),
			created_at TEXT NOT NULL
		) STRICT;
		CREATE INDEX push_subscriptions_by_session ON push_subscriptions (session);
		CREATE TABLE attentions (
			id TEXT PRIMARY KEY,
			bot TEXT NOT NULL REFERENCES bots (id),
			kind TEXT NOT NULL,
			subject TEXT NOT NULL,
			title TEXT NOT NULL,
			body TEXT NOT NULL,
			stage TEXT NOT NULL CHECK (stage IN ('notified', 'pushed', 'emailed')),
			raised_at TEXT NOT NULL,
			next_at TEXT,
			outcome TEXT CHECK (outcome IN ('acknowledged', 'resolved')),
			ended_at TEXT,
			ended_by TEXT,
			CHECK ((outcome IS NULL) = (ended_at IS NULL)),
			CHECK ((ended_by IS NOT NULL) = (outcome IS 'acknowledged'))
		) STRICT;
		CREATE INDEX attentions_open_by_bot ON attentions (bot) WHERE outcome IS NULL`},
	// Notification email goes only to an address that someone else named: the
	// operator who claimed the instance, or the invite that made the account.
	// The log holds both facts for every account made before this step, so an
	// upgrade keeps the email of those the rule allows and mails no other.
	{name: "add-account-email-named", sql: `
		ALTER TABLE accounts ADD COLUMN email_named INTEGER NOT NULL DEFAULT 0 CHECK (email_named IN (0, 1));
		UPDATE accounts SET email_named = 1 WHERE id IN (
			SELECT json_extract(payload, '$.account_id') FROM events WHERE kind = 'setup.claimed'
			UNION
			SELECT json_extract(e.payload, '$.account_id') FROM events e
			JOIN invites i ON i.id = json_extract(e.payload, '$.invite_id')
			WHERE e.kind = 'invite.accepted' AND i.email <> ''
		)`},
	// An address is confirmed when the operator or an invite named it, which
	// the step above recorded as email_named, or when its holder opened the
	// link the server mailed to it. The column keeps its values under the
	// name of what they mean now. Each link names the account and the address
	// it confirms, and storage keeps only the hash of its token.
	{name: "add-email-confirmations", sql: `
		ALTER TABLE accounts RENAME COLUMN email_named TO email_confirmed;
		CREATE TABLE email_confirmations (
			hash BLOB PRIMARY KEY CHECK (length(hash) = 32),
			account TEXT NOT NULL REFERENCES accounts (id),
			email TEXT NOT NULL COLLATE NOCASE,
			expires_at TEXT NOT NULL
		) STRICT, WITHOUT ROWID;
		CREATE INDEX email_confirmations_by_account ON email_confirmations (account);
		CREATE INDEX email_confirmations_by_email ON email_confirmations (email)`},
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
