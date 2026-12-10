package dal_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/dal"
	"gosuda.org/dalbang/internal/port"
)

var (
	oldExpiry  = time.Date(2026, 12, 8, 10, 0, 0, 123, time.UTC)
	oldDecided = oldExpiry.Add(-time.Minute)
	oldDigest  = port.CallDigest{7}
)

// TestRepo_Migrate_keepsApprovals: the rebuild of approvals keeps every card
// and decision an older dalbang stored, with none of the new fields set, and
// a task stored before tasks kept their origin reads as a chat task, the
// only kind there was.
func TestRepo_Migrate_keepsApprovals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	writeOldApproval(t, path)

	repo := openRepo(t, path)

	var (
		rec  port.ApprovalRecord
		task port.TaskRecord
	)
	if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if rec, err = tx.Approval(ctx, "card-1"); err != nil {
			return err
		}

		task, err = tx.Task(ctx, "task-1")

		return err
	}); err != nil {
		t.Fatalf("read the card after the migration: %v", err)
	}

	want := port.ApprovalCard{
		ID: "card-1", Task: "task-1", Call: "call-1", Tool: "send", Digest: oldDigest, Action: "Send an email",
		Target: "bob@example.com", ExpiresAt: oldExpiry,
	}
	wantDecision := port.CardDecision{Verdict: port.VerdictAllowOnce, Source: port.DecidedByPerson, At: oldDecided}

	if rec.Card != want || rec.Decision == nil || *rec.Decision != wantDecision {
		t.Errorf("after the migration: card %+v, decision %+v; want %+v and %+v", rec.Card, rec.Decision, want, wantDecision)
	}

	if task.Origin != port.OriginChat {
		t.Errorf("after the migration the task's origin is %q, want chat", task.Origin)
	}
}

// writeOldApproval migrates path to the steps before the rebuild of
// approvals and stores a decided card there, as the dalbang released before
// it would have.
func writeOldApproval(t *testing.T, path string) {
	t.Helper()

	old, err := dal.OpenBefore(path, "rebuild-approvals-for-rules-and-review")
	if err != nil {
		t.Fatal(err)
	}

	if err := old.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path+"?_foreign_keys=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	at := oldDecided.Format(time.RFC3339Nano)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO accounts VALUES ('acc-1', 'ada@example.com', 'Ada', 'member', 'hash', ?)`, []any{at}},
		{`INSERT INTO bots VALUES ('bot-1', 'acc-1', 'Scout', '', 'xai', 'grok-4.7', '', 'active', ?)`, []any{at}},
		{`INSERT INTO tasks VALUES ('task-1', 'bot-1', 'waiting', '', 0, ?)`, []any{at}},
		{`INSERT INTO tool_calls (task, id, tool, effect, digest, status, approval, result_bytes)
			VALUES ('task-1', 'call-1', 'send', 'gated', ?, 'running', 'card-1', 0)`, []any{oldDigest[:]}},
		{
			`INSERT INTO approvals VALUES ('card-1', 'task-1', 'call-1', 'send', ?, 'Send an email', 'bob@example.com', ?, 'allow_once', 'person', ?)`,
			[]any{oldDigest[:], oldExpiry.Format(time.RFC3339Nano), at},
		},
	} {
		if _, err := db.ExecContext(t.Context(), q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
}

// TestRepo_Migrate_addsNativeAttentionToAFilledDatabase: the step of the
// native apps lands on a database an older dalbang filled, after a backup,
// and its tables take records of the sessions and bots that were there.
func TestRepo_Migrate_addsNativeAttentionToAFilledDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")

	old, err := dal.OpenBefore(path, "create-native-attention")
	if err != nil {
		t.Fatal(err)
	}

	if err := old.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	account := port.Account{ID: "acc-1", Email: "ada@example.com", Name: "Ada", Role: port.RoleAdmin, CreatedAt: oldDecided}
	bot := port.Bot{
		ID: "bot-1", Owner: account.ID, Name: "Scout", Model: port.ModelRef{Provider: port.ProviderXAI, ID: "grok-4.7"},
		Status: port.BotActive, CreatedAt: oldDecided,
	}
	session := port.SessionRecord{ID: "ses-1", AccountID: account.ID, Current: port.SessionHashes{
		AccessHash: port.TokenHash{1}, AccessExpiresAt: oldExpiry, RefreshHash: port.TokenHash{2}, RefreshExpiresAt: oldExpiry,
	}}
	if err := old.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.CreateAccount(ctx, account, "hash"), tx.CreateBot(ctx, bot), tx.CreateSession(ctx, session))
	}); err != nil {
		t.Fatalf("fill the older database: %v", err)
	}

	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	repo := openRepo(t, path)

	backups, err := filepath.Glob(path + ".*.before-create-native-attention.bak")
	if err != nil || len(backups) != 1 {
		t.Errorf("backups before the step: %v, %v; want one", backups, err)
	}

	attention := port.Attention{
		ID: "att-1", Bot: bot.ID, Kind: port.AttentionApproval, Subject: "apr-1", Title: "Scout needs your approval: Send an email",
		Stage: port.StageNotified, RaisedAt: oldDecided, NextAt: oldDecided.Add(time.Minute),
	}
	code := port.AppCodeRecord{
		Hash: port.TokenHash{3}, Account: account.ID, Redirect: port.AppSchemeRedirect,
		Challenge: port.CodeVerifier("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk").Challenge(), ExpiresAt: oldExpiry,
	}
	if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.CreateAttention(ctx, attention), tx.CreateAppCode(ctx, code))
	}); err != nil {
		t.Errorf("use the migrated database: %v", err)
	}
}

// TestRepo_Migrate_addsAutomationToAFilledDatabase: the automation step
// lands on a database an older dalbang filled, after a backup, and its
// tables take records of the bots that were there.
func TestRepo_Migrate_addsAutomationToAFilledDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")

	old, err := dal.OpenBefore(path, "create-automation")
	if err != nil {
		t.Fatal(err)
	}

	if err := old.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	bot := port.Bot{
		ID: "bot-1", Owner: "acc-1", Name: "Scout", Model: port.ModelRef{Provider: port.ProviderXAI, ID: "grok-4.7"},
		Status: port.BotActive, CreatedAt: oldDecided,
	}
	if err := old.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		account := port.Account{ID: "acc-1", Email: "ada@example.com", Name: "Ada", Role: port.RoleAdmin, CreatedAt: oldDecided}

		return errors.Join(tx.CreateAccount(ctx, account, "hash"), tx.CreateBot(ctx, bot))
	}); err != nil {
		t.Fatalf("fill the older database: %v", err)
	}

	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	repo := openRepo(t, path)

	backups, err := filepath.Glob(path + ".*.before-create-automation.bak")
	if err != nil || len(backups) != 1 {
		t.Errorf("backups before the step: %v, %v; want one", backups, err)
	}

	page := port.Page{
		ID: port.NewPageID(), Bot: bot.ID, Title: "Notes", Format: port.PageMarkdown, Body: "# Notes", Access: port.AccessPrivate,
		CreatedAt: oldDecided, UpdatedAt: oldDecided,
	}
	if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.CreatePage(ctx, page); err != nil {
			return err
		}

		_, err := tx.Bot(ctx, bot.ID)

		return err
	}); err != nil {
		t.Errorf("use the migrated database: %v", err)
	}
}
