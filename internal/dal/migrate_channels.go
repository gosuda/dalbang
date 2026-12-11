package dal

// channelSteps are the steps of the bots' channels, and any step added after
// them. They follow every step of voiceSteps in schema, so a new step goes at
// the end of this list and every step main ships stays an exact prefix.
var channelSteps = []step{
	// A channel's owner is its bot's, which dal checks on write; the partial
	// index keeps one X channel per account, and x_user_id one account per
	// X user. A message keeps the task that took it up, at most one per
	// task, and goes with its channel.
	{name: "create-channels", sql: `
		CREATE TABLE channels (
			id TEXT PRIMARY KEY,
			owner TEXT NOT NULL REFERENCES accounts (id),
			bot TEXT NOT NULL REFERENCES bots (id),
			kind TEXT NOT NULL CHECK (kind IN ('slack', 'teams', 'mailbox', 'x')),
			spec TEXT NOT NULL CHECK (json_valid(spec)),
			x_user_id TEXT UNIQUE,
			enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
			state TEXT NOT NULL CHECK (state IN ('ready', 'failed')),
			problem TEXT NOT NULL CHECK (problem IN ('', 'credentials', 'vault_item', 'unreachable')),
			cursor TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE (bot, kind),
			CHECK ((kind = 'x') = (x_user_id IS NOT NULL)),
			CHECK ((state = 'failed') = (problem <> ''))
		) STRICT;
		CREATE UNIQUE INDEX channels_one_x_per_owner ON channels (owner) WHERE kind = 'x';
		CREATE INDEX channels_by_owner ON channels (owner);
		CREATE TABLE channel_messages (
			id TEXT PRIMARY KEY,
			channel TEXT NOT NULL REFERENCES channels (id) ON DELETE CASCADE,
			external_id TEXT NOT NULL CHECK (external_id <> ''),
			sender TEXT NOT NULL,
			text TEXT NOT NULL,
			reply_to TEXT NOT NULL CHECK (json_valid(reply_to)),
			received_at TEXT NOT NULL,
			task TEXT UNIQUE REFERENCES tasks (id),
			UNIQUE (channel, external_id)
		) STRICT;
		CREATE INDEX channel_messages_waiting ON channel_messages (channel) WHERE task IS NULL;
		CREATE TABLE x_sign_ins (
			state_hash BLOB PRIMARY KEY CHECK (length(state_hash) = 32),
			account TEXT NOT NULL REFERENCES accounts (id),
			bot TEXT NOT NULL REFERENCES bots (id),
			verifier BLOB NOT NULL CHECK (substr(verifier, 1, 22) = X'6167652D656E6372797074696F6E2E6F72672F76310A'),
			redirect_uri TEXT NOT NULL,
			expires_at TEXT NOT NULL
		) STRICT, WITHOUT ROWID;
		CREATE TABLE x_mentions (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			since_id TEXT NOT NULL CHECK (since_id <> '')
		) STRICT`},
	// An X link's redirect lands once and parks the X account it traded the
	// code for, with the hash of the handoff secret that finishes it, in
	// x_landings. The account is the key, so an account parks at most one
	// landing, which bounds the table.
	{name: "park-x-link-landings", sql: `
		ALTER TABLE x_sign_ins ADD COLUMN return_to TEXT NOT NULL DEFAULT 'web' CHECK (return_to IN ('web', 'app'));
		CREATE TABLE x_landings (
			account TEXT PRIMARY KEY REFERENCES accounts (id),
			state_hash BLOB NOT NULL UNIQUE CHECK (length(state_hash) = 32),
			bot TEXT NOT NULL REFERENCES bots (id),
			user_id TEXT NOT NULL,
			username TEXT NOT NULL,
			handoff_hash BLOB NOT NULL CHECK (length(handoff_hash) = 32),
			expires_at TEXT NOT NULL
		) STRICT, WITHOUT ROWID`},
	// sso_created is port.Account.SSOCreated: a sign-in created the account, so
	// its password is one no one knows. Nothing recorded that before this step.
	// A sign-in stamped the identity it linked with the account's creation time,
	// and a link from a session came after the account, so the step reads that
	// once, for the accounts already stored. Nothing else reads it: from here
	// on the column says it.
	{name: "add-account-sso-created", sql: `
		ALTER TABLE accounts ADD COLUMN sso_created INTEGER NOT NULL DEFAULT 0 CHECK (sso_created IN (0, 1));
		UPDATE accounts SET sso_created = 1 WHERE EXISTS (
			SELECT 1 FROM sso_identities i WHERE i.account = accounts.id AND i.created_at = accounts.created_at
		)`},
}
