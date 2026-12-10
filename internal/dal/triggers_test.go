package dal_test

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/dal"
)

// TestRepo_triggersBackTheSharingRules: dal checks each sharing rule before
// it writes, so only a write that skips dal reaches the triggers; each such
// write fails, and the rows stay as they were.
func TestRepo_triggersBackTheSharingRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	at := time.Now().UTC().Format(time.RFC3339Nano)
	repo, err := dal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path+"?_foreign_keys=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	for _, q := range []string{
		"INSERT INTO accounts (id, email, name, role, password_hash, created_at) VALUES ('acc-o', 'o@example.com', 'O', 'member', 'hash', ?1)",
		"INSERT INTO accounts (id, email, name, role, password_hash, created_at) VALUES ('acc-m', 'm@example.com', 'M', 'member', 'hash', ?1)",
		"INSERT INTO accounts (id, email, name, role, password_hash, created_at) VALUES ('acc-x', 'x@example.com', 'X', 'member', 'hash', ?1)",
		"INSERT INTO teams VALUES ('team-1', 'Team', '{}', ?1)",
		"INSERT INTO team_members VALUES ('acc-o', 'team-1', 'owner', ?1)",
		"INSERT INTO team_members VALUES ('acc-m', 'team-1', 'member', ?1)",
		"INSERT INTO bots (id, owner, name, avatar, model_provider, model_id, instructions, status, created_at, team) VALUES ('bot-t', 'acc-o', 'T', '', 'xai', 'grok-4.7', '', 'active', ?1, 'team-1')",
		"INSERT INTO bots (id, owner, name, avatar, model_provider, model_id, instructions, status, created_at, team_bot) VALUES ('bot-c', 'acc-m', 'T', '', 'xai', 'grok-4.7', '', 'active', ?1, 'bot-t')",
		"INSERT INTO skills VALUES ('skill-1', 'acc-m', 'weekly', 'd', 'i', '[]', 'team-1', ?1, ?1)",
	} {
		if _, err := db.ExecContext(t.Context(), q, at); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	for name, q := range map[string]string{
		"demote the last owner":            "UPDATE team_members SET role = 'manager' WHERE account = 'acc-o'",
		"remove the last owner":            "DELETE FROM team_members WHERE account = 'acc-o'",
		"move a membership":                "UPDATE team_members SET team = 'team-1', account = 'acc-x' WHERE account = 'acc-m'",
		"remove a member who shares":       "DELETE FROM team_members WHERE account = 'acc-m'",
		"share a stranger's bot":           "INSERT INTO bots (id, owner, name, avatar, model_provider, model_id, instructions, status, created_at, team) VALUES ('bot-x', 'acc-x', 'X', '', 'xai', 'grok-4.7', '', 'active', '" + at + "', 'team-1')",
		"open a stranger's chat":           "INSERT INTO bots (id, owner, name, avatar, model_provider, model_id, instructions, status, created_at, team_bot) VALUES ('bot-y', 'acc-x', 'Y', '', 'xai', 'grok-4.7', '', 'active', '" + at + "', 'bot-t')",
		"hand a shared bot to a stranger":  "UPDATE bots SET owner = 'acc-x' WHERE id = 'bot-t'",
		"turn a chat into another's chat":  "UPDATE bots SET team_bot = NULL WHERE id = 'bot-c'",
		"publish a stranger's skill":       "INSERT INTO skills VALUES ('skill-x', 'acc-x', 'weekly', 'd', 'i', '[]', 'team-1', '" + at + "', '" + at + "')",
		"hand a published skill elsewhere": "UPDATE skills SET owner = 'acc-x' WHERE id = 'skill-1'",
	} {
		if _, err := db.ExecContext(t.Context(), q); err == nil {
			t.Errorf("%s: the write succeeded", name)
		}
	}
}
