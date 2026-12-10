package dal

// teamSteps are the steps of the teams wave, which follow every step of
// coreSteps.
var teamSteps = []step{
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
}
