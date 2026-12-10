package dal_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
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

// TestRepo_Migrate_addsAutomationToAFilledDatabase: the automation step
// lands on a database an older dalbang filled, after a backup, and its
// tables take records of the bots that were there.
func TestRepo_Migrate_addsAutomationToAFilledDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")

	at := oldDecided.Format(time.RFC3339Nano)
	fillBefore(t, path, "create-automation",
		query{`INSERT INTO accounts VALUES ('acc-1', 'ada@example.com', 'Ada', 'admin', 'hash', ?)`, []any{at}},
		query{`INSERT INTO bots VALUES ('bot-1', 'acc-1', 'Scout', '', 'xai', 'grok-4.7', '', 'active', ?)`, []any{at}})

	bot := port.Bot{ID: "bot-1"}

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

// query is one SQL statement with its arguments.
type query struct {
	sql  string
	args []any
}

// fillBefore migrates path to the steps before the one named before, as the
// dalbang released before it would, and runs queries on it in that
// dalbang's schema.
func fillBefore(t *testing.T, path, before string, queries ...query) {
	t.Helper()

	old, err := dal.OpenBefore(path, before)
	if err != nil {
		t.Fatal(err)
	}

	migrateAndRun(t, path, old, queries)
}

// fillNamed migrates path to the steps that names lists and no others, as
// the dalbang that had those steps would, and runs queries on it in that
// dalbang's schema.
func fillNamed(t *testing.T, path string, names []string, queries ...query) {
	t.Helper()

	old, err := dal.OpenNamed(path, names)
	if err != nil {
		t.Fatal(err)
	}

	migrateAndRun(t, path, old, queries)
}

func migrateAndRun(t *testing.T, path string, old *dal.Repo, queries []query) {
	t.Helper()

	if err := errors.Join(old.Migrate(t.Context()), old.Close()); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path+"?_foreign_keys=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	for _, q := range queries {
		if _, err := db.ExecContext(t.Context(), q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
}

// TestRepo_Migrate_agesOldBlobsAndImagesFromTheirStep: blobs and kept
// images an older dalbang stored age from the time the step that times them
// ran, so no sweep with an earlier cutoff takes them, and one with a later
// cutoff takes those nothing names.
func TestRepo_Migrate_agesOldBlobsAndImagesFromTheirStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	at := oldDecided.Format(time.RFC3339Nano)
	kept, orphan := port.BlobRefOf([]byte("kept")), port.BlobRefOf([]byte("orphan"))

	fillBefore(t, path, "add-blob-put-and-image-kept-times",
		query{`INSERT INTO accounts VALUES ('acc-1', 'ada@example.com', 'Ada', 'admin', 'hash', ?)`, []any{at}},
		query{`INSERT INTO blobs (ref, data) VALUES (?, X'01'), (?, X'02')`, []any{string(kept), string(orphan)}},
		query{`INSERT INTO account_images (account, ref) VALUES ('acc-1', ?)`, []any{string(kept)}})

	migrating := time.Now().Truncate(time.Millisecond)
	repo := openRepo(t, path)
	later := time.Now().Add(time.Millisecond)

	sweep := func(before time.Time) int {
		n, err := repo.SweepBlobs(t.Context(), before)
		if err != nil {
			t.Fatalf("SweepBlobs: %v", err)
		}

		return n
	}
	dropImages := func(before time.Time) int {
		var n int
		if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			var err error
			n, err = tx.DropOldImages(ctx, "acc-1", before)

			return err
		}); err != nil {
			t.Fatalf("DropOldImages: %v", err)
		}

		return n
	}

	if n := sweep(migrating); n != 0 {
		t.Errorf("a sweep before the migration deleted %d blobs, want none", n)
	}
	if n := dropImages(migrating); n != 0 {
		t.Errorf("an aging before the migration dropped %d images, want none", n)
	}
	if n := sweep(later); n != 1 {
		t.Errorf("a sweep after the migration deleted %d blobs, want the orphan", n)
	}
	if n := dropImages(later); n != 1 {
		t.Errorf("an aging after the migration dropped %d images, want the old one", n)
	}
}

// TestRepo_Migrate_indexesTheImagesOfStoredMessages: an image that a
// transcript or held message stored before the index existed stays named,
// so no sweep after the migration takes it.
func TestRepo_Migrate_indexesTheImagesOfStoredMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	at := oldDecided.Format(time.RFC3339Nano)
	stored, held := port.BlobRefOf([]byte("stored")), port.BlobRefOf([]byte("held"))
	image := func(ref port.BlobRef) string {
		return fmt.Sprintf(`{"role":"user","parts":[{"kind":"image","png":%q}]}`, ref)
	}

	fillBefore(t, path, "index-message-images",
		query{`INSERT INTO accounts VALUES ('acc-1', 'ada@example.com', 'Ada', 'admin', 'hash', ?)`, []any{at}},
		query{`INSERT INTO bots (id, owner, name, avatar, model_provider, model_id, instructions, status, created_at)
			VALUES ('bot-1', 'acc-1', 'Scout', '', 'xai', 'grok-4.7', '', 'active', ?)`, []any{at}},
		query{`INSERT INTO blobs (ref, data, put_at) VALUES (?, X'01', 0), (?, X'02', 0)`, []any{string(stored), string(held)}},
		query{`INSERT INTO transcript_messages (bot, message) VALUES ('bot-1', ?)`, []any{image(stored)}},
		query{`INSERT INTO held_messages (bot, message) VALUES ('bot-1', ?)`, []any{image(held)}})

	repo := openRepo(t, path)

	if n, err := repo.SweepBlobs(t.Context(), time.Now().Add(time.Hour)); err != nil || n != 0 {
		t.Errorf("a sweep after the migration deleted %d blobs, %v; want none, since stored messages name both", n, err)
	}
}

// TestRepo_Migrate_agesOldMessagesFromTheTeamsStep: messages an older
// dalbang stored age from the time the teams step ran, never from before
// it, so the first retention sweep cannot take them for old; the bots that
// were there stay private and can be shared once a team exists.
func TestRepo_Migrate_agesOldMessagesFromTheTeamsStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	at := oldDecided.Format(time.RFC3339Nano)
	encoded, err := json.Marshal(port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "Hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	message := string(encoded)

	fillBefore(t, path, "create-teams",
		query{`INSERT INTO accounts VALUES ('acc-1', 'ada@example.com', 'Ada', 'admin', 'hash', ?)`, []any{at}},
		query{`INSERT INTO bots VALUES ('bot-1', 'acc-1', 'Scout', '', 'xai', 'grok-4.7', '', 'active', ?)`, []any{at}},
		query{`INSERT INTO transcript_messages (bot, message) VALUES ('bot-1', ?), ('bot-1', ?)`, []any{message, message}})

	migrating := time.Now().Truncate(time.Millisecond)
	repo := openRepo(t, path)
	migrated := time.Now()

	var (
		times []time.Time
		bot   port.Bot
	)
	if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error
		if times, err = tx.TranscriptAppendTimes(ctx, "bot-1"); err != nil {
			return err
		}

		team := port.Team{ID: "team-1", Name: "Team", Policy: port.DefaultTeamPolicy, CreatedAt: migrated}
		if err := errors.Join(tx.CreateTeam(ctx, team, "acc-1"), tx.SetBotTeam(ctx, "bot-1", "team-1")); err != nil {
			return err
		}

		bot, err = tx.Bot(ctx, "bot-1")

		return err
	}); err != nil {
		t.Fatalf("use the migrated database: %v", err)
	}

	if len(times) != 2 {
		t.Fatalf("%d append times for 2 messages", len(times))
	}
	for i, appended := range times {
		if appended.Before(migrating) || appended.After(migrated) {
			t.Errorf("message %d aged from %v, want within the migration [%v, %v]", i, appended, migrating, migrated)
		}
	}

	if bot.Team != "team-1" || bot.TeamBot != "" {
		t.Errorf("the old bot after sharing: team %q, chat of %q; want team-1 and no chat", bot.Team, bot.TeamBot)
	}
}

// TestRepo_Migrate_holdsTheBlobsOfOpenTasks: each task that has not ended
// when the step runs holds the blobs put since it began, which the sweep
// before the step spared with its cutoff; a blob put before it began, and a
// task that had ended, hold nothing back.
func TestRepo_Migrate_holdsTheBlobsOfOpenTasks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	began := time.Date(2026, 12, 1, 9, 0, 0, 500, time.UTC)
	at := began.Format(time.RFC3339Nano)
	older, newer := port.BlobRefOf([]byte("put before the task began")), port.BlobRefOf([]byte("put after the task began"))

	fillBefore(t, path, "create-task-blobs",
		query{`INSERT INTO accounts VALUES ('acc-1', 'ada@example.com', 'Ada', 'admin', 'hash', ?)`, []any{at}},
		query{`INSERT INTO bots (id, owner, name, avatar, model_provider, model_id, instructions, status, created_at)
			VALUES ('bot-1', 'acc-1', 'Scout', '', 'xai', 'grok-4.7', '', 'active', ?), ('bot-2', 'acc-1', 'Pilot', '', 'xai', 'grok-4.7', '', 'active', ?)`, []any{at, at}},
		query{`INSERT INTO tasks (id, bot, state, problem, stopped, created_at)
			VALUES ('task-open', 'bot-1', 'waiting', '', 0, ?), ('task-ended', 'bot-2', 'done', '', 0, ?)`, []any{at, at}},
		query{
			`INSERT INTO blobs (ref, data, put_at) VALUES (?, X'01', ?), (?, X'02', ?)`,
			[]any{string(older), began.Add(-time.Hour).UnixNano(), string(newer), began.Add(time.Hour).UnixNano()},
		})

	repo := openRepo(t, path)
	future := time.Now().Add(time.Hour)

	sweep := func() int {
		n, err := repo.SweepBlobs(t.Context(), future)
		if err != nil {
			t.Fatalf("SweepBlobs: %v", err)
		}

		return n
	}

	if n := sweep(); n != 1 {
		t.Errorf("a sweep after the migration deleted %d blobs, want the one put before the open task began", n)
	}

	if _, err := repo.Blob(t.Context(), newer); err != nil {
		t.Errorf("the blob put after the open task began: %v, want it held", err)
	}

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.SetTaskStatus(ctx, "task-open", port.TaskStatus{State: port.TaskDone})
	})
	if err != nil {
		t.Fatalf("end the open task: %v", err)
	}

	if n := sweep(); n != 1 {
		t.Errorf("a sweep once the open task ended deleted %d blobs, want the one it held", n)
	}
}

// mainSteps are the migration steps main ships, in its order. A database
// records the name of each step it applied, and pendingSteps refuses one that
// records a name its binary lacks, as a database that a newer dalbang
// migrated, so a step that main ships keeps its name and its SQL.
var mainSteps = []string{
	"create-setup",
	"create-accounts",
	"create-sessions",
	"create-invites",
	"create-event-log",
	"create-computers",
	"create-blobs",
	"create-bots",
	"create-tasks",
	"create-transcripts",
	"create-tool-calls",
	"create-approvals",
	"create-usage",
	"create-account-images",
	"create-held-messages",
	"index-events-by-stream",
	"rebuild-approvals-for-rules-and-review",
	"create-rules",
	"create-vault",
	"create-secure-forms",
	"create-vault-retired",
	"add-task-origin",
	"create-automation",
	"add-computer-held-sites",
	"create-teams",
	"add-blob-put-and-image-kept-times",
	"add-bot-read-outside",
	"index-message-images",
	"add-event-team-and-recording",
	"keep-archived-bots-private",
	"create-task-blobs",
	"park-mcp-sign-in-landings",
}

// TestRepo_Migrate_startsADatabaseMainMigrated: a database that main's steps
// and no others migrated, whose computer is a checkpoint that main saved,
// starts under this dalbang, which applies the steps main lacks and keeps the
// checkpoint with the sites it held, and names no tab.
func TestRepo_Migrate_startsADatabaseMainMigrated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	at := oldDecided.Format(time.RFC3339Nano)

	fillNamed(t, path, mainSteps,
		query{`INSERT INTO accounts VALUES ('acc-1', 'ada@example.com', 'Ada', 'admin', 'hash', ?)`, []any{at}},
		query{
			`INSERT INTO computers (owner, state, since, detail, checkpoint, held_sites) VALUES ('acc-1', 'hibernated', ?, '', 'ckpt-1', ?)`,
			[]any{at, `["pay.example.com","shop.example.com"]`},
		})

	repo := openRepo(t, path)

	var rec port.ComputerRecord
	if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error
		rec, err = tx.Computer(ctx, "acc-1")

		return err
	}); err != nil {
		t.Fatalf("read the computer after the migration: %v", err)
	}

	if rec.Status.State != port.StateHibernated || rec.Checkpoint != "ckpt-1" {
		t.Errorf("after the migration the computer is %+v, want the hibernated one with checkpoint ckpt-1", rec)
	}

	if want := []string{"pay.example.com", "shop.example.com"}; !slices.Equal(rec.HeldSites, want) || len(rec.HeldTabs) != 0 {
		t.Errorf("after the migration the checkpoint holds sites %q and tabs %q, want the sites %q and no tab", rec.HeldSites, rec.HeldTabs, want)
	}
}
