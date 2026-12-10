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

	at := oldDecided.Format(time.RFC3339Nano)
	writeOld(t, path,
		oldRow{`INSERT INTO accounts VALUES ('acc-1', 'ada@example.com', 'Ada', 'member', 'hash', ?)`, []any{at}},
		oldRow{`INSERT INTO bots VALUES ('bot-1', 'acc-1', 'Scout', '', 'xai', 'grok-4.7', '', 'active', ?)`, []any{at}},
		oldRow{`INSERT INTO tasks VALUES ('task-1', 'bot-1', 'waiting', '', 0, ?)`, []any{at}},
		oldRow{`INSERT INTO tool_calls (task, id, tool, effect, digest, status, approval, result_bytes)
			VALUES ('task-1', 'call-1', 'send', 'gated', ?, 'running', 'card-1', 0)`, []any{oldDigest[:]}},
		oldRow{
			`INSERT INTO approvals VALUES ('card-1', 'task-1', 'call-1', 'send', ?, 'Send an email', 'bob@example.com', ?, 'allow_once', 'person', ?)`,
			[]any{oldDigest[:], oldExpiry.Format(time.RFC3339Nano), at},
		},
	)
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

// TestRepo_Migrate_keepsUsage: the rebuild of usage keeps every record an
// older dalbang stored, so the month's budget and each task's step count
// read the same after it.
func TestRepo_Migrate_keepsUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")

	old, err := dal.OpenBefore(path, "rebuild-usage-for-voice")
	if err != nil {
		t.Fatal(err)
	}

	if err := old.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	used := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	writeOld(t, path,
		oldRow{`INSERT INTO accounts VALUES ('acc-1', 'ada@example.com', 'Ada', 'member', 'hash', ?)`, []any{oldDecided.Format(time.RFC3339Nano)}},
		oldRow{`INSERT INTO bots VALUES ('bot-1', 'acc-1', 'Scout', '', 'xai', 'grok-4.7', '', 'active', ?)`, []any{oldDecided.Format(time.RFC3339Nano)}},
		oldRow{`INSERT INTO tasks (id, bot, state, problem, stopped, created_at) VALUES ('task-1', 'bot-1', 'done', '', 0, ?)`, []any{oldDecided.Format(time.RFC3339Nano)}},
		oldRow{`INSERT INTO usage VALUES ('acc-1', 'bot-1', 'task-1', 'xai', 'grok-4.7', 120, 100, 30, ?)`, []any{used.UnixNano()}},
	)

	repo := openRepo(t, path)

	var (
		tokens port.TokenUsage
		calls  int
	)
	if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		from, to := port.UsageMonth(used)

		var err error
		if tokens, err = tx.AccountTokens(ctx, "acc-1", from, to); err != nil {
			return err
		}

		calls, err = tx.TaskModelCalls(ctx, "task-1")

		return err
	}); err != nil {
		t.Fatalf("read usage after the migration: %v", err)
	}

	if want := (port.TokenUsage{Input: 120, CachedInput: 100, Output: 30}); tokens != want || calls != 1 {
		t.Errorf("after the migration: tokens %+v and %d model calls; want %+v and 1", tokens, calls, want)
	}
}

// oldRow is one statement that fills a database an older dalbang migrated.
type oldRow struct {
	sql  string
	args []any
}

// writeOld runs rows on the database at path, outside the repo, as an older
// dalbang would have stored them.
func writeOld(t *testing.T, path string, rows ...oldRow) {
	t.Helper()

	db, err := sql.Open("sqlite", path+"?_foreign_keys=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	for _, r := range rows {
		if _, err := db.ExecContext(t.Context(), r.sql, r.args...); err != nil {
			t.Fatalf("%s: %v", r.sql, err)
		}
	}
}
