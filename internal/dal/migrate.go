package dal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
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
// every time.Time and reads in a database shell. The steps come in the order
// their waves merged: the core steps, those of the native apps, then each wave
// that has not shipped, appended in turn: the voice steps and the channel
// steps.
var schema = slices.Concat(coreSteps, nativeSteps, voiceSteps, channelSteps)

// coreSteps are every step but those of the waves that follow them in schema.
// A step that has shipped is never edited.
var coreSteps = []step{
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
	// Teams, Team Bots, SSO, retention and the telemetry export. An account
	// is in at most one team: team_members is keyed by account. Triggers keep
	// an owner in every team, keep a member who shares a bot or skill in the
	// team, and keep each shared bot's and skill's owner, and each chat's
	// owner when it opens, in the bot's team; dal checks each of those first
	// and answers ErrConflict, so a trigger firing is a storage failure. A
	// policy holds the JSON of port.TeamPolicy; the client secret's check
	// spells the age header as text, as create-automation's does. Transcript messages stored
	// before this step age from the time it ran, so no sweep takes them for
	// older than they can be.
	{name: "create-teams", sql: `
		CREATE TABLE teams (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			policy TEXT NOT NULL CHECK (json_valid(policy)),
			created_at TEXT NOT NULL
		) STRICT;
		CREATE TABLE team_members (
			account TEXT PRIMARY KEY REFERENCES accounts (id),
			team TEXT NOT NULL REFERENCES teams (id),
			role TEXT NOT NULL CHECK (role IN ('owner', 'manager', 'member')),
			since TEXT NOT NULL
		) STRICT;
		CREATE INDEX team_members_by_team ON team_members (team);
		CREATE TRIGGER team_members_stay_in_their_team BEFORE UPDATE OF account, team ON team_members BEGIN
			SELECT RAISE(ABORT, 'a membership never moves');
		END;
		CREATE TRIGGER team_members_keep_an_owner_on_change BEFORE UPDATE OF role ON team_members
		WHEN OLD.role = 'owner' AND NEW.role <> 'owner'
			AND (SELECT count(*) FROM team_members WHERE team = OLD.team AND role = 'owner') = 1 BEGIN
			SELECT RAISE(ABORT, 'a team keeps an owner');
		END;
		CREATE TRIGGER team_members_keep_an_owner_on_removal BEFORE DELETE ON team_members
		WHEN OLD.role = 'owner' AND (SELECT count(*) FROM team_members WHERE team = OLD.team AND role = 'owner') = 1 BEGIN
			SELECT RAISE(ABORT, 'a team keeps an owner');
		END;
		ALTER TABLE invites ADD COLUMN team TEXT REFERENCES teams (id);
		ALTER TABLE invites ADD COLUMN team_role TEXT
			CHECK ((team_role IS NULL) = (team IS NULL) AND (team_role IS NULL OR (team_role IN ('manager', 'member') AND role = 'member')));
		ALTER TABLE bots ADD COLUMN team TEXT REFERENCES teams (id);
		ALTER TABLE bots ADD COLUMN team_bot TEXT REFERENCES bots (id) CHECK (team IS NULL OR team_bot IS NULL);
		CREATE INDEX bots_by_team ON bots (team) WHERE team IS NOT NULL;
		CREATE UNIQUE INDEX bots_one_chat_per_member ON bots (team_bot, owner) WHERE team_bot IS NOT NULL;
		CREATE TRIGGER bots_shared_by_a_member BEFORE INSERT ON bots
		WHEN NEW.team IS NOT NULL AND NOT EXISTS (SELECT 1 FROM team_members WHERE account = NEW.owner AND team = NEW.team) BEGIN
			SELECT RAISE(ABORT, 'a bot is shared only with its owner''s team');
		END;
		CREATE TRIGGER bots_shared_by_a_member_on_change BEFORE UPDATE OF team, owner ON bots
		WHEN NEW.team IS NOT NULL AND NOT EXISTS (SELECT 1 FROM team_members WHERE account = NEW.owner AND team = NEW.team) BEGIN
			SELECT RAISE(ABORT, 'a bot is shared only with its owner''s team');
		END;
		CREATE TRIGGER bots_chat_of_a_member BEFORE INSERT ON bots
		WHEN NEW.team_bot IS NOT NULL AND NOT EXISTS (
			SELECT 1 FROM bots shared JOIN team_members m ON m.team = shared.team
			WHERE shared.id = NEW.team_bot AND m.account = NEW.owner) BEGIN
			SELECT RAISE(ABORT, 'a chat opens only on a Team Bot of its owner''s team');
		END;
		CREATE TRIGGER bots_chat_stays_a_chat BEFORE UPDATE OF team_bot ON bots BEGIN
			SELECT RAISE(ABORT, 'a chat stays the chat it opened as');
		END;
		CREATE TRIGGER skills_published_by_a_member BEFORE INSERT ON skills
		WHEN NEW.team <> '' AND NOT EXISTS (SELECT 1 FROM team_members WHERE account = NEW.owner AND team = NEW.team) BEGIN
			SELECT RAISE(ABORT, 'a skill is published only to its owner''s team');
		END;
		CREATE TRIGGER skills_published_by_a_member_on_change BEFORE UPDATE OF team, owner ON skills
		WHEN NEW.team <> '' AND NOT EXISTS (SELECT 1 FROM team_members WHERE account = NEW.owner AND team = NEW.team) BEGIN
			SELECT RAISE(ABORT, 'a skill is published only to its owner''s team');
		END;
		CREATE TRIGGER team_members_leave_nothing_shared BEFORE DELETE ON team_members
		WHEN EXISTS (SELECT 1 FROM bots WHERE owner = OLD.account AND team = OLD.team)
			OR EXISTS (SELECT 1 FROM skills WHERE owner = OLD.account AND team = OLD.team) BEGIN
			SELECT RAISE(ABORT, 'a member who shares a bot or a skill stays in the team');
		END;
		CREATE TABLE sso_providers (
			team TEXT PRIMARY KEY REFERENCES teams (id),
			issuer TEXT NOT NULL,
			client_id TEXT NOT NULL,
			client_secret BLOB NOT NULL CHECK (substr(client_secret, 1, 22) = CAST('age-encryption.org/v1' || char(10) AS BLOB)),
			email_domain TEXT NOT NULL UNIQUE,
			updated_at TEXT NOT NULL
		) STRICT;
		CREATE TABLE sso_identities (
			issuer TEXT NOT NULL,
			subject TEXT NOT NULL,
			account TEXT NOT NULL REFERENCES accounts (id),
			created_at TEXT NOT NULL,
			PRIMARY KEY (issuer, subject),
			UNIQUE (issuer, account)
		) STRICT, WITHOUT ROWID;
		CREATE TABLE sso_flows (
			state_hash BLOB PRIMARY KEY CHECK (length(state_hash) = 32),
			team TEXT NOT NULL REFERENCES teams (id),
			nonce TEXT NOT NULL,
			verifier BLOB NOT NULL CHECK (substr(verifier, 1, 22) = X'6167652D656E6372797074696F6E2E6F72672F76310A'),
			client_challenge TEXT NOT NULL CHECK (length(client_challenge) = 43),
			link TEXT REFERENCES accounts (id),
			return_to TEXT NOT NULL CHECK (return_to IN ('web', 'app')),
			expires_at TEXT NOT NULL
		) STRICT, WITHOUT ROWID;
		CREATE TABLE sso_grants (
			code_hash BLOB PRIMARY KEY CHECK (length(code_hash) = 32),
			account TEXT NOT NULL REFERENCES accounts (id),
			client_challenge TEXT NOT NULL CHECK (length(client_challenge) = 43),
			expires_at TEXT NOT NULL
		) STRICT, WITHOUT ROWID;
		ALTER TABLE transcript_messages ADD COLUMN appended_at TEXT NOT NULL DEFAULT '';
		UPDATE transcript_messages SET appended_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now');
		CREATE TABLE export_cursor (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			seq INTEGER NOT NULL CHECK (seq >= 0)
		) STRICT`},
	// A blob keeps when it was last put and a kept image when it was last
	// kept, as Unix nanoseconds like usage.at, so the retention sweep
	// compares them in the one statement that also reads which refs are
	// named. Blobs and images stored before this step age from the time it
	// ran.
	{name: "add-blob-put-and-image-kept-times", sql: `
		ALTER TABLE blobs ADD COLUMN put_at INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE account_images ADD COLUMN kept_at INTEGER NOT NULL DEFAULT 0;
		UPDATE blobs SET put_at = CAST(unixepoch('subsec') * 1000000000 AS INTEGER);
		UPDATE account_images SET kept_at = CAST(unixepoch('subsec') * 1000000000 AS INTEGER)`},
	// read_outside is port.Bot.ReadOutside, which the messages retention
	// sweep sets when it drops outside content from a transcript.
	{name: "add-bot-read-outside", sql: `
		ALTER TABLE bots ADD COLUMN read_outside INTEGER NOT NULL DEFAULT 0 CHECK (read_outside IN (0, 1))`},
	// message_images holds each image ref a stored or held message names,
	// kept by triggers as messages come and go, so the blob and image
	// sweeps read an index instead of walking every message's JSON. held
	// tells held_messages' seqs from transcript_messages'. Only an image
	// part has the key png, always with a ref: a tool call's arguments and a
	// continuation are stored as strings, so json_tree sees no key of theirs.
	{name: "index-message-images", sql: `
		CREATE TABLE message_images (
			held INTEGER NOT NULL CHECK (held IN (0, 1)),
			seq INTEGER NOT NULL,
			bot TEXT NOT NULL,
			ref TEXT NOT NULL
		) STRICT;
		CREATE INDEX message_images_by_message ON message_images (held, seq);
		CREATE INDEX message_images_by_bot ON message_images (bot);
		CREATE TRIGGER transcript_messages_index_images AFTER INSERT ON transcript_messages BEGIN
			INSERT INTO message_images SELECT 0, NEW.seq, NEW.bot, j.value FROM json_tree(NEW.message) j WHERE j.key = 'png';
		END;
		CREATE TRIGGER transcript_messages_unindex_images AFTER DELETE ON transcript_messages BEGIN
			DELETE FROM message_images WHERE held = 0 AND seq = OLD.seq;
		END;
		CREATE TRIGGER held_messages_index_images AFTER INSERT ON held_messages BEGIN
			INSERT INTO message_images SELECT 1, NEW.seq, NEW.bot, j.value FROM json_tree(NEW.message) j WHERE j.key = 'png';
		END;
		CREATE TRIGGER held_messages_unindex_images AFTER DELETE ON held_messages BEGIN
			DELETE FROM message_images WHERE held = 1 AND seq = OLD.seq;
		END;
		CREATE TRIGGER transcript_messages_stay_as_written BEFORE UPDATE OF message, bot ON transcript_messages BEGIN
			SELECT RAISE(ABORT, 'a stored message never changes');
		END;
		CREATE TRIGGER held_messages_stay_as_written BEFORE UPDATE OF message, bot ON held_messages BEGIN
			SELECT RAISE(ABORT, 'a held message never changes');
		END;
		INSERT INTO message_images SELECT 0, m.seq, m.bot, j.value FROM transcript_messages m, json_tree(m.message) j WHERE j.key = 'png';
		INSERT INTO message_images SELECT 1, h.seq, h.bot, j.value FROM held_messages h, json_tree(h.message) j WHERE j.key = 'png'`},
	// team and recorded are port.Event.Team and Recorded, stamped when an
	// event is appended. An event stored before this step concerned no
	// team, since teams came in the same release, and recorded nothing.
	{name: "add-event-team-and-recording", sql: `
		ALTER TABLE events ADD COLUMN team TEXT NOT NULL DEFAULT '';
		ALTER TABLE events ADD COLUMN recorded INTEGER NOT NULL DEFAULT 0 CHECK (recorded IN (0, 1))`},
	// An archived bot is shared with no team: archiving a Team Bot makes it
	// private first.
	{name: "keep-archived-bots-private", sql: `
		CREATE TRIGGER bots_archived_stay_private BEFORE UPDATE OF status, team ON bots
		WHEN NEW.status = 'archived' AND NEW.team IS NOT NULL BEGIN
			SELECT RAISE(ABORT, 'an archived bot is shared with no team');
		END;
		CREATE TRIGGER bots_archived_created_private BEFORE INSERT ON bots
		WHEN NEW.status = 'archived' AND NEW.team IS NOT NULL BEGIN
			SELECT RAISE(ABORT, 'an archived bot is shared with no team');
		END`},
	// task_blobs is port.BlobHoldStore: the blobs a task's calls made,
	// which the blob sweep spares until the task ends. Before this step the
	// sweep spared every blob put since the oldest task that had not ended
	// began, so each task that has not ended now holds the blobs put since it
	// began, which is what it may still name. ref has no foreign key, since
	// HoldBlobs does not read blobs.
	{name: "create-task-blobs", sql: `
		CREATE TABLE task_blobs (
			task TEXT NOT NULL REFERENCES tasks (id),
			ref TEXT NOT NULL,
			PRIMARY KEY (task, ref)
		) STRICT, WITHOUT ROWID;
		INSERT INTO task_blobs (task, ref)
			SELECT t.id, b.ref FROM tasks t JOIN blobs b
				ON b.put_at >= CAST(unixepoch(t.created_at, 'subsec') * 1000000000 AS INTEGER)
			WHERE t.state NOT IN ('done', 'failed')`},
	// A sign-in's redirect lands once and parks its sealed code, with the hash
	// of the handoff secret that finishes it, in mcp_landings. The server is
	// the key, so a server parks at most one landing, which bounds the table.
	{name: "park-mcp-sign-in-landings", sql: `
		ALTER TABLE mcp_sign_ins ADD COLUMN return_to TEXT NOT NULL DEFAULT 'web' CHECK (return_to IN ('web', 'app'));
		CREATE TABLE mcp_landings (
			server TEXT PRIMARY KEY REFERENCES mcp_servers (id) ON DELETE CASCADE,
			state_hash BLOB NOT NULL UNIQUE CHECK (length(state_hash) = 32),
			verifier BLOB NOT NULL CHECK (substr(verifier, 1, 22) = X'6167652D656E6372797074696F6E2E6F72672F76310A'),
			redirect_uri TEXT NOT NULL,
			code BLOB NOT NULL CHECK (substr(code, 1, 22) = X'6167652D656E6372797074696F6E2E6F72672F76310A'),
			handoff_hash BLOB NOT NULL CHECK (length(handoff_hash) = 32),
			expires_at TEXT NOT NULL
		) STRICT, WITHOUT ROWID`},
	// held_tabs is the JSON array of port.ComputerRecord.HeldTabs: the tabs of
	// the checkpoint's browser that a fill held. A checkpoint saved before it
	// was kept names its sites in held_sites and no tab, and restores holding
	// every tab.
	{name: "add-computer-held-tabs", sql: `
		ALTER TABLE computers ADD COLUMN held_tabs TEXT NOT NULL DEFAULT '[]' CHECK (json_type(held_tabs) = 'array')`},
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
