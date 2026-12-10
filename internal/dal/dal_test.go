package dal_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/dal"
	"gosuda.org/dalbang/internal/port"
	"gosuda.org/dalbang/internal/port/porttest"
)

func TestRepo_conformance(t *testing.T) {
	porttest.Run(t, func(t *testing.T) port.Repo {
		return openRepo(t, filepath.Join(t.TempDir(), "dalbang.db"))
	})
}

// TestRepo_conformanceAcrossProcesses: the port holds when several
// processes share one database file. One handle queues its transactions in
// its connection pool; across handles only SQLite's locking keeps them
// serializable, which is what BEGIN IMMEDIATE is for.
func TestRepo_conformanceAcrossProcesses(t *testing.T) {
	porttest.Run(t, func(t *testing.T) port.Repo {
		path := filepath.Join(t.TempDir(), "dalbang.db")
		p := &processes{}
		for range 4 {
			p.repos = append(p.repos, openRepo(t, path))
		}

		return p
	})
}

// processes is one database file opened by several Repos, as several
// dalbang processes would open it. Each Tx runs on the next Repo in turn.
type processes struct {
	repos []*dal.Repo
	next  atomic.Int64
}

func (p *processes) Tx(ctx context.Context, fn func(context.Context, port.RepoTx) error) error {
	return p.repos[p.next.Add(1)%int64(len(p.repos))].Tx(ctx, fn)
}

// PutBlob, Blob and BlobSize go to different Repos, so a blob put through
// one process is read through another.
func (p *processes) PutBlob(ctx context.Context, data []byte) (port.BlobRef, error) {
	return p.repos[p.next.Add(1)%int64(len(p.repos))].PutBlob(ctx, data)
}

func (p *processes) Blob(ctx context.Context, ref port.BlobRef) ([]byte, error) {
	return p.repos[p.next.Add(1)%int64(len(p.repos))].Blob(ctx, ref)
}

func (p *processes) BlobSize(ctx context.Context, ref port.BlobRef) (int64, error) {
	return p.repos[p.next.Add(1)%int64(len(p.repos))].BlobSize(ctx, ref)
}

func (p *processes) SweepBlobs(ctx context.Context, before time.Time) (int, error) {
	return p.repos[p.next.Add(1)%int64(len(p.repos))].SweepBlobs(ctx, before)
}

func (p *processes) Ready(ctx context.Context) error {
	var errs []error
	for _, repo := range p.repos {
		errs = append(errs, repo.Ready(ctx))
	}

	return errors.Join(errs...)
}

// migrated opens path with extra after the binary's own steps and migrates
// it; the caller closes it.
func migrated(t *testing.T, path string, extra ...dal.Step) *dal.Repo {
	t.Helper()

	repo, err := dal.OpenWithSteps(path, extra...)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if err := repo.Migrate(t.Context()); err != nil {
		_ = repo.Close()
		t.Fatalf("migrate %s: %v", path, err)
	}

	return repo
}

func openRepo(t *testing.T, path string, extra ...dal.Step) *dal.Repo {
	t.Helper()

	repo := migrated(t, path, extra...)
	t.Cleanup(func() {
		if err := repo.Close(); err != nil {
			t.Errorf("close %s: %v", path, err)
		}
	})

	return repo
}

func newHash() port.TokenHash {
	return sha256.Sum256([]byte(rand.Text()))
}

// putSetupToken stores a fresh setup token hash, the smallest write that
// leaves the database holding data, and returns it.
func putSetupToken(t *testing.T, repo port.Repo) port.TokenHash {
	t.Helper()

	h := newHash()
	if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.PutSetupToken(ctx, h)
	}); err != nil {
		t.Fatalf("put setup token: %v", err)
	}

	return h
}

func setupToken(t *testing.T, repo port.Repo) port.TokenHash {
	t.Helper()

	var h port.TokenHash
	if err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error
		h, err = tx.SetupToken(ctx)

		return err
	}); err != nil {
		t.Fatalf("read setup token: %v", err)
	}

	return h
}

func backups(t *testing.T, dir string) []string {
	t.Helper()

	names, err := filepath.Glob(filepath.Join(dir, "*.bak"))
	if err != nil {
		t.Fatal(err)
	}

	return names
}

// TestRepo_Migrate_reopenKeepsData: migrating a migrated database again
// applies nothing, keeps its data, and needs no backup; neither does a new
// one.
func TestRepo_Migrate_reopenKeepsData(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dalbang.db")

	first := migrated(t, path)
	want := putSetupToken(t, first)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	again := openRepo(t, path)
	if err := again.Ready(t.Context()); err != nil {
		t.Errorf("Ready after reopen: %v", err)
	}
	if got := setupToken(t, again); got != want {
		t.Errorf("setup token after reopen = %x, want %x", got, want)
	}
	if b := backups(t, dir); len(b) != 0 {
		t.Errorf("backups %v, want none for a new database and a reopen", b)
	}
}

func ownerOnly(t *testing.T, names ...string) {
	t.Helper()

	for _, name := range names {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("mode of %s = %v, want -rw-------", name, perm)
		}
	}
}

var addNickname = dal.Step{Name: "add-account-nickname", SQL: `ALTER TABLE accounts ADD COLUMN nickname TEXT`}

// TestRepo_Migrate_backsUpBeforeNewStep: a database that holds data is
// copied, with its data and without the new step, before the step runs, and
// both files are readable by their owner only, since they hold password
// hashes.
func TestRepo_Migrate_backsUpBeforeNewStep(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dalbang.db")

	old := migrated(t, path)
	want := putSetupToken(t, old)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	newer := openRepo(t, path, addNickname)
	if err := newer.Ready(t.Context()); err != nil {
		t.Errorf("Ready after the new step: %v", err)
	}

	found := backups(t, dir)
	if len(found) != 1 || !strings.Contains(found[0], addNickname.Name) {
		t.Fatalf("backups %v, want one named for step %s", found, addNickname.Name)
	}
	ownerOnly(t, path, found[0])

	// The binary without the step opens the backup only if the step is not
	// recorded there.
	backup := openRepo(t, found[0])
	if got := setupToken(t, backup); got != want {
		t.Errorf("setup token in the backup = %x, want %x", got, want)
	}
}

// TestRepo_Migrate_failedStepChangesNothing: a step that fails leaves the
// database as it was, so the binary that knows only the older steps still
// opens it.
func TestRepo_Migrate_failedStepChangesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	want := putSetupToken(t, openRepo(t, path))

	broken := dal.Step{Name: "add-nickname-to-missing-table", SQL: `ALTER TABLE missing ADD COLUMN nickname TEXT`}
	repo, err := dal.OpenWithSteps(path, addNickname, broken)
	if err != nil {
		t.Fatal(err)
	}
	err = errors.Join(repo.Migrate(t.Context()), repo.Close())
	if err == nil || !strings.Contains(err.Error(), broken.Name) {
		t.Fatalf("open with a failing step: error %v, want one naming %s", err, broken.Name)
	}

	again := openRepo(t, path)
	if got := setupToken(t, again); got != want {
		t.Errorf("setup token after the failed migration = %x, want %x", got, want)
	}
}

// TestRepo_Migrate_indexesStreamOnUpgrade: a database migrated before the
// index-events-by-stream step reads one stream's events through the
// events_by_stream index, as a fresh database does, whether or not the older
// dalbang built the index in create-event-log.
func TestRepo_Migrate_indexesStreamOnUpgrade(t *testing.T) {
	fresh := filepath.Join(t.TempDir(), "dalbang.db")
	openRepo(t, fresh)
	want := streamPlan(t, fresh)
	if !strings.Contains(want, "events_by_stream") {
		t.Fatalf("fresh database plan %q does not use events_by_stream", want)
	}

	for _, tc := range []struct {
		name     string
		hadIndex bool
	}{
		{name: "without the index", hadIndex: false},
		{name: "with the index", hadIndex: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "dalbang.db")
			if err := migrated(t, path).Close(); err != nil {
				t.Fatal(err)
			}
			olderDatabase(t, path, tc.hadIndex)

			openRepo(t, path)
			if got := streamPlan(t, path); got != want {
				t.Errorf("plan after the upgrade = %q, want %q as on a fresh database", got, want)
			}
		})
	}
}

// olderDatabase turns the migrated database at path into one a dalbang
// without the index-events-by-stream step left, with or without the index.
func olderDatabase(t *testing.T, path string, hadIndex bool) {
	t.Helper()

	stmts := []string{`DELETE FROM migration_steps WHERE name = 'index-events-by-stream'`}
	if !hadIndex {
		stmts = append(stmts, `DROP INDEX events_by_stream`)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, s := range stmts {
		if _, err := db.ExecContext(t.Context(), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// streamPlan returns SQLite's query plan for reading one stream's events.
func streamPlan(t *testing.T, path string) string {
	t.Helper()

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(t.Context(),
		`EXPLAIN QUERY PLAN SELECT seq, id, stream, kind, kind_version, time, actor, payload FROM events
		WHERE stream = ? AND seq > ? ORDER BY seq LIMIT ?`, "bot/b", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()

	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return strings.Join(plan, "; ")
}

// TestOpen_pathTakenLiterally: the path names the database file as given,
// relative or holding characters that mean something in a URI.
func TestOpen_pathTakenLiterally(t *testing.T) {
	odd := filepath.Join(t.TempDir(), "odd ?#% name")
	if err := os.Mkdir(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(odd)

	for _, path := range []string{"dalbang.db", filepath.Join(odd, "absolute.db")} {
		repo := migrated(t, path)
		putSetupToken(t, repo)
		if err := repo.Close(); err != nil {
			t.Fatal(err)
		}

		// Open creates the file empty, so only SQLite's writes give it a size.
		if info, err := os.Stat(filepath.Join(odd, filepath.Base(path))); err != nil || info.Size() == 0 {
			t.Errorf("database %s was not written where its path names it: %v", path, err)
		}
	}
}

// TestOpen_wal: the database runs in WAL mode, so another process can read
// it while dalbang writes.
func TestOpen_wal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	openRepo(t, path)

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var mode string
	if err := db.QueryRowContext(t.Context(), `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal mode = %q (%v), want wal", mode, err)
	}
}

// TestRepo_Migrate_refusesNewerDatabase: a database that a newer binary
// migrated is refused with an error that names the step and the way out,
// and is left unchanged.
func TestRepo_Migrate_refusesNewerDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dalbang.db")
	openRepo(t, path, addNickname)
	before := backups(t, dir)

	repo := openUnmigrated(t, path)
	err := repo.Migrate(t.Context())
	if err == nil {
		t.Fatal("an older binary migrated a database with a step it does not know")
	}
	for _, want := range []string{addNickname.Name, "older than the database", "restore the backup"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
	if after := backups(t, dir); len(after) != len(before) {
		t.Errorf("backups %v after the refusal, want %v", after, before)
	}
	unavailable(t, repo)
}

// openUnmigrated opens path without migrating it and closes it when the
// test ends.
func openUnmigrated(t *testing.T, path string) *dal.Repo {
	t.Helper()

	repo, err := dal.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() {
		if err := repo.Close(); err != nil {
			t.Errorf("close %s: %v", path, err)
		}
	})

	return repo
}

// unavailable checks that repo runs no fn and is not ready, and says so with
// ErrUnavailable, which tells a client to retry.
func unavailable(t *testing.T, repo *dal.Repo) {
	t.Helper()

	ran := false
	err := repo.Tx(t.Context(), func(context.Context, port.RepoTx) error {
		ran = true

		return nil
	})
	if ran || !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("Tx: fn ran %v, error %v; want no run and %v", ran, err, port.ErrUnavailable)
	}
	if err := repo.Ready(t.Context()); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("Ready: error %v, want %v", err, port.ErrUnavailable)
	}
	if _, err := repo.PutBlob(t.Context(), []byte("blob")); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("PutBlob: error %v, want %v", err, port.ErrUnavailable)
	}
	if _, err := repo.Blob(t.Context(), port.BlobRefOf([]byte("blob"))); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("Blob: error %v, want %v", err, port.ErrUnavailable)
	}
}

// TestRepo_unmigratedIsUnavailable: a handle whose Migrate never ran serves
// nothing, even on a database that holds every step, since only Migrate
// checks the schema against the binary.
func TestRepo_unmigratedIsUnavailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	openRepo(t, path)

	unavailable(t, openUnmigrated(t, path))
}

// TestRepo_readyRefusesNewerDatabase: a running server whose database a
// newer dalbang migrated is not ready, since its queries may no longer match
// the schema.
func TestRepo_readyRefusesNewerDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	running := openRepo(t, path)
	openRepo(t, path, addNickname)

	if err := running.Ready(t.Context()); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("Ready after a newer dalbang migrated the database: error %v, want %v", err, port.ErrUnavailable)
	}
}

// holdLock takes the write lock of holder's database, as another process
// would, and returns once the lock is held. release ends the holding
// transaction and waits for it to commit; the test's cleanup calls it too.
func holdLock(t *testing.T, holder *dal.Repo) (release func()) {
	t.Helper()

	holding, released := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := holder.Tx(context.WithoutCancel(t.Context()), func(ctx context.Context, _ port.RepoTx) error {
			close(holding)
			select {
			case <-released:
			case <-ctx.Done():
			}

			return nil
		}); err != nil {
			t.Errorf("holder: %v", err)
		}
	})

	var once sync.Once
	release = func() {
		once.Do(func() {
			close(released)
			wg.Wait()
		})
	}
	t.Cleanup(release)

	select {
	case <-holding:
	case <-t.Context().Done():
		t.Fatal("the holder never took the lock")
	}

	return release
}

// TestRepo_busyIsUnavailable: while another process holds the write lock
// past the busy timeout, a transaction fails with ErrUnavailable, which
// tells the client to retry.
func TestRepo_busyIsUnavailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	holder, waiter := openRepo(t, path), openRepo(t, path)
	release := holdLock(t, holder)

	err := waiter.Tx(t.Context(), func(context.Context, port.RepoTx) error { return nil })
	release()
	if !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("Tx while another process holds the lock: error %v, want %v", err, port.ErrUnavailable)
	}
}

// TestRepo_waitsOutBriefLock: a lock another process holds for a moment,
// such as a backup tool's, delays a transaction rather than failing it.
func TestRepo_waitsOutBriefLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	holder, waiter := openRepo(t, path), openRepo(t, path)
	time.AfterFunc(200*time.Millisecond, holdLock(t, holder))

	if err := waiter.Tx(t.Context(), func(context.Context, port.RepoTx) error { return nil }); err != nil {
		t.Errorf("Tx while another process holds the lock for 200ms: %v", err)
	}
}

// TestRepo_closedIsUnavailable: a closed repo answers ErrUnavailable, so
// /readyz and requests during shutdown report it rather than an internal
// error.
func TestRepo_closedIsUnavailable(t *testing.T) {
	repo := migrated(t, filepath.Join(t.TempDir(), "dalbang.db"))
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}

	unavailable(t, repo)
}

// TestRepo_readyNeedsEveryStep: Ready fails when the database lost the
// record of a step, as after a restore over the running server's file.
func TestRepo_readyNeedsEveryStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	repo := openRepo(t, path, addNickname)

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `DELETE FROM migration_steps WHERE name = ?`, addNickname.Name); err != nil {
		t.Fatal(err)
	}

	if err := repo.Ready(t.Context()); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("Ready without step %s: error %v, want %v", addNickname.Name, err, port.ErrUnavailable)
	}
}
