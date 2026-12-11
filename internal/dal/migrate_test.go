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

// TestRepo_Migrate_marksTheEmailsSomeoneNamed: the step that records whether
// an account's email was named reads the log of a database an older dalbang
// filled. The admin of the setup claim and the account of an invite that
// named an email come out named, so an upgrade keeps their email. The account
// of an open invite does not, nor one the log does not explain.
func TestRepo_Migrate_marksTheEmailsSomeoneNamed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	writeOldAccounts(t, path)

	repo := openRepo(t, path)

	backups, err := filepath.Glob(path + ".*.before-add-account-email-named.bak")
	if err != nil || len(backups) != 1 {
		t.Errorf("backups before the step: %v, %v; want one", backups, err)
	}

	for id, want := range map[port.AccountID]bool{"acc-admin": true, "acc-named": true, "acc-open": false, "acc-unlogged": false} {
		var got port.Account
		if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			var err error

			got, err = tx.Account(ctx, id)

			return err
		}); err != nil {
			t.Fatalf("read %s after the migration: %v", id, err)
		}

		if got.EmailConfirmed != want {
			t.Errorf("after the migration %s has a confirmed email: %v, want %v", id, got.EmailConfirmed, want)
		}
	}
}

// writeOldAccounts migrates path to the steps before the one that records
// who named an email, and stores what the dalbang released before it would
// have: an admin who claimed the instance, an account whose invite named its
// email, one whose invite did not, and one no event explains.
func writeOldAccounts(t *testing.T, path string) {
	t.Helper()

	old, err := dal.OpenBefore(path, "add-account-email-named")
	if err != nil {
		t.Fatal(err)
	}

	if err := old.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	for _, a := range []port.Account{
		{ID: "acc-admin", Email: "ada@example.com", Name: "Ada", Role: port.RoleAdmin, CreatedAt: oldDecided},
		{ID: "acc-named", Email: "bob@example.com", Name: "Bob", Role: port.RoleMember, CreatedAt: oldDecided},
		{ID: "acc-open", Email: "cy@example.com", Name: "Cy", Role: port.RoleMember, CreatedAt: oldDecided},
		{ID: "acc-unlogged", Email: "di@example.com", Name: "Di", Role: port.RoleMember, CreatedAt: oldDecided},
	} {
		addOldAccount(t, path, a)
	}

	db, err := sql.Open("sqlite", path+"?_foreign_keys=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	at := oldDecided.Format(time.RFC3339Nano)
	expires := oldExpiry.Format(time.RFC3339Nano)

	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO invites (id, code_hash, email, role, expires_at, created_by, accepted)
			VALUES ('inv-named', X'01', 'bob@example.com', 'member', ?, 'acc-admin', 1)`, []any{expires}},
		{`INSERT INTO invites (id, code_hash, email, role, expires_at, created_by, accepted)
			VALUES ('inv-open', X'02', '', 'member', ?, 'acc-admin', 1)`, []any{expires}},
		{
			`INSERT INTO events (id, stream, kind, kind_version, time, actor, payload)
			VALUES ('evt-1', 'instance', 'setup.claimed', 1, ?, '', '{"account_id":"acc-admin"}')`,
			[]any{at},
		},
		{
			`INSERT INTO events (id, stream, kind, kind_version, time, actor, payload)
			VALUES ('evt-2', 'invite/inv-named', 'invite.accepted', 1, ?, '', '{"invite_id":"inv-named","account_id":"acc-named"}')`,
			[]any{at},
		},
		{
			`INSERT INTO events (id, stream, kind, kind_version, time, actor, payload)
			VALUES ('evt-3', 'invite/inv-open', 'invite.accepted', 1, ?, '', '{"invite_id":"inv-open","account_id":"acc-open"}')`,
			[]any{at},
		},
	} {
		if _, err := db.ExecContext(t.Context(), q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
}

// TestRepo_Migrate_keepsTheConfirmedEmailsUnderTheirNewName: the step that
// lets a holder confirm an address renames the column that recorded who named
// it, and keeps its values: an address the operator or an invite named stays
// confirmed and any other stays unconfirmed. Its table takes a link of each.
func TestRepo_Migrate_keepsTheConfirmedEmailsUnderTheirNewName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	writeNamedAccounts(t, path)

	repo := openRepo(t, path)

	backups, err := filepath.Glob(path + ".*.before-add-email-confirmations.bak")
	if err != nil || len(backups) != 1 {
		t.Errorf("backups before the step: %v, %v; want one", backups, err)
	}

	for id, want := range map[port.AccountID]bool{"acc-named": true, "acc-chosen": false} {
		var got port.Account
		if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			var err error

			got, err = tx.Account(ctx, id)

			return err
		}); err != nil {
			t.Fatalf("read %s after the migration: %v", id, err)
		}

		if got.EmailConfirmed != want {
			t.Errorf("after the migration %s has a confirmed email: %v, want %v", id, got.EmailConfirmed, want)
		}
	}

	rec := port.EmailConfirmationRecord{Hash: port.TokenHash{1}, Account: "acc-chosen", Email: "cy@example.com", ExpiresAt: oldExpiry}

	if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.CreateEmailConfirmation(ctx, rec); err != nil {
			return err
		}

		got, err := tx.TakeEmailConfirmation(ctx, rec.Hash)
		if got != rec {
			t.Errorf("took %+v, want %+v", got, rec)
		}

		return err
	}); err != nil {
		t.Errorf("a link in the table of the step: %v", err)
	}
}

// writeNamedAccounts migrates path to the steps before the one that lets a
// holder confirm an address, and stores what the dalbang released before it
// would have: an account whose email was named, and one whose was not.
func writeNamedAccounts(t *testing.T, path string) {
	t.Helper()

	old, err := dal.OpenBefore(path, "add-email-confirmations")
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

	for _, q := range []string{
		`INSERT INTO accounts (id, email, name, role, password_hash, created_at, email_named) VALUES ('acc-named', 'bob@example.com', 'Bob', 'member', 'hash', ?, 1)`,
		`INSERT INTO accounts (id, email, name, role, password_hash, created_at, email_named) VALUES ('acc-chosen', 'cy@example.com', 'Cy', 'member', 'hash', ?, 0)`,
	} {
		if _, err := db.ExecContext(t.Context(), q, at); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// addOldAccount stores a in the database at path as a dalbang before the step
// add-account-email-named would have. That step adds a column, so
// CreateAccount cannot write an account into a database that lacks it.
func addOldAccount(t *testing.T, path string, a port.Account) {
	t.Helper()

	db, err := sql.Open("sqlite", path+"?_foreign_keys=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.ExecContext(t.Context(), `INSERT INTO accounts VALUES (?, ?, ?, ?, 'hash', ?)`,
		string(a.ID), a.Email, a.Name, string(a.Role), a.CreatedAt.UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("store account %s in the older database: %v", a.ID, err)
	}
}

// TestRepo_Migrate_marksTheAccountsSingleSignOnCreated: the step that records
// which accounts a single sign-on sign-in created reads what an older dalbang
// stored. An identity stamped with its account's creation time marks it. One
// linked from a session after the account, and an account with no identity,
// are not marked.
func TestRepo_Migrate_marksTheAccountsSingleSignOnCreated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	at := oldDecided.Format(time.RFC3339Nano)
	later := oldDecided.Add(time.Hour).Format(time.RFC3339Nano)

	const account = `INSERT INTO accounts (id, email, name, role, password_hash, created_at, email_confirmed) VALUES (?, ?, 'Name', 'member', 'hash', ?, 0)`

	const identity = `INSERT INTO sso_identities (issuer, subject, account, created_at) VALUES ('https://idp.example.com', ?, ?, ?)`

	fillBefore(t, path, "add-account-sso-created",
		query{account, []any{"acc-signed-in", "bo@example.com", at}},
		query{account, []any{"acc-linked", "ada@example.com", at}},
		query{account, []any{"acc-plain", "cy@example.com", at}},
		query{identity, []any{"bo-1", "acc-signed-in", at}},
		query{identity, []any{"ada-1", "acc-linked", later}},
	)

	repo := openRepo(t, path)

	for id, want := range map[port.AccountID]bool{"acc-signed-in": true, "acc-linked": false, "acc-plain": false} {
		var got port.Account
		if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			var err error

			got, err = tx.Account(ctx, id)

			return err
		}); err != nil {
			t.Fatalf("read %s after the migration: %v", id, err)
		}

		if got.SSOCreated != want {
			t.Errorf("after the migration %s is created by single sign-on: %v, want %v", id, got.SSOCreated, want)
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
	addOldAccount(t, path, account)

	if err := old.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.CreateBot(ctx, bot), tx.CreateSession(ctx, session))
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
		oldRow{`INSERT INTO accounts (id, email, name, role, password_hash, created_at) VALUES ('acc-1', 'ada@example.com', 'Ada', 'member', 'hash', ?)`, []any{oldDecided.Format(time.RFC3339Nano)}},
		oldRow{`INSERT INTO bots (id, owner, name, avatar, model_provider, model_id, instructions, status, created_at) VALUES ('bot-1', 'acc-1', 'Scout', '', 'xai', 'grok-4.7', '', 'active', ?)`, []any{oldDecided.Format(time.RFC3339Nano)}},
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
