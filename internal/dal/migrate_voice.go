package dal

// voiceSteps are the steps of the voice wave. They follow every step of
// nativeSteps in schema.
var voiceSteps = []step{
	// usage is rebuilt because SQLite cannot drop a NOT NULL in place: a
	// realtime voice conversation spends tokens before it hands any task
	// over, so a record names its task or its conversation, exactly one.
	// Conversations are not stored, so voice_session references nothing.
	// Nothing references usage, so dropping the old table checks no foreign
	// key.
	{name: "rebuild-usage-for-voice", sql: `
		CREATE TABLE usage_next (
			account TEXT NOT NULL REFERENCES accounts (id),
			bot TEXT NOT NULL REFERENCES bots (id),
			task TEXT REFERENCES tasks (id),
			voice_session TEXT CHECK (voice_session <> ''),
			model_provider TEXT NOT NULL,
			model_id TEXT NOT NULL,
			input INTEGER NOT NULL,
			cached_input INTEGER NOT NULL,
			output INTEGER NOT NULL,
			at INTEGER NOT NULL,
			CHECK ((task IS NULL) <> (voice_session IS NULL))
		) STRICT;
		INSERT INTO usage_next (account, bot, task, model_provider, model_id, input, cached_input, output, at)
		SELECT account, bot, task, model_provider, model_id, input, cached_input, output, at FROM usage;
		DROP TABLE usage;
		ALTER TABLE usage_next RENAME TO usage;
		CREATE INDEX usage_by_account ON usage (account, at);
		CREATE INDEX usage_by_task ON usage (task)`},
}
