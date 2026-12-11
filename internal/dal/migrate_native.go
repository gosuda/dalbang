package dal

// nativeSteps are the steps of the native apps: the app sign-in codes, Web
// Push, the escalation of attentions and the confirmation of an email
// address. They follow every step of coreSteps in schema.
var nativeSteps = []step{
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
	// The messages retention sweep reads each bot's ended attentions to drop
	// the old ones, so they get the index that open ones have.
	{name: "index-ended-attentions", sql: `
		CREATE INDEX attentions_ended_by_bot ON attentions (bot) WHERE outcome IS NOT NULL`},
	// lapses_at is when what an attention is about lapses by itself, as an MCP
	// server's question does with its call, and NULL when nothing makes it
	// lapse. Each rung of the ladder comes due before it.
	{name: "add-attention-lapse", sql: `
		ALTER TABLE attentions ADD COLUMN lapses_at TEXT`},
}
