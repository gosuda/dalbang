// Package dal is dalbang's storage: port.Repo on one SQLite database file,
// with the schema migrated forward when the database is opened.
package dal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"gosuda.org/dalbang/internal/port"
)

// Repo is the database behind port.Repo. Until Migrate succeeds, Tx and
// Ready fail with port.ErrUnavailable, so nothing runs on a schema this
// binary has not checked. Close it when done.
type Repo struct {
	db       *sql.DB
	path     string
	steps    []step
	migrated atomic.Bool
}

var errNotMigrated = fmt.Errorf("the database is not migrated: %w", port.ErrUnavailable)

// Open opens the database file at path, creating it readable by its owner
// only when it is missing. It runs no SQL: call Migrate before the first Tx.
// Open takes no context because the connection pool it starts lives until
// Close, past any request or signal context.
func Open(path string) (*Repo, error) {
	return open(path, schema)
}

func open(path string, steps []step) (*Repo, error) {
	path = filepath.Clean(path)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	db, err := sql.Open("sqlite", dataSource(path))
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	// Every transaction writes, and SQLite lets one writer in at a time, so a
	// second connection would only move the queue from Go into SQLite's
	// sleeping busy handler.
	db.SetMaxOpenConns(1)

	return &Repo{db: db, path: path, steps: steps}, nil
}

// Migrate applies every migration step the database lacks. It refuses a
// database that a newer dalbang migrated.
func (r *Repo) Migrate(ctx context.Context) error {
	if err := migrate(ctx, r.db, r.path, r.steps); err != nil {
		return err
	}
	r.migrated.Store(true)

	return nil
}

// dataSource names path as an SQLite URI, so no character of it is taken for
// a parameter, with the settings every connection needs. BEGIN IMMEDIATE
// takes the write lock up front: a transaction that read under a shared lock
// could otherwise fail on its first write instead of waiting its turn.
func dataSource(path string) string {
	q := url.Values{}
	q.Set("_busy_timeout", "5000")
	q.Set("_foreign_keys", "1")
	q.Set("_journal_mode", "WAL")
	q.Set("_txlock", "immediate")

	return (&url.URL{Scheme: "file", Path: path, OmitHost: true, RawQuery: q.Encode()}).String()
}

// Tx implements port.Repo.
func (r *Repo) Tx(ctx context.Context, fn func(ctx context.Context, tx port.RepoTx) error) error {
	if !r.migrated.Load() {
		return fmt.Errorf("begin transaction: %w", errNotMigrated)
	}

	sqlTx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w: %w", port.ErrUnavailable, err)
	}

	committed := false
	defer func() {
		if !committed {
			_ = sqlTx.Rollback()
		}
	}()

	if err := fn(ctx, &tx{sql: sqlTx}); err != nil {
		return err
	}

	committed = true
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", classify(err))
	}

	return nil
}

// Ready implements port.Repo. It reads the record of steps again, since a
// restore or a newer dalbang can change the file after Migrate.
func (r *Repo) Ready(ctx context.Context) error {
	if !r.migrated.Load() {
		return errNotMigrated
	}

	pending, err := pendingSteps(ctx, r.db, r.steps)
	if err != nil {
		return fmt.Errorf("check migration steps: %w: %w", port.ErrUnavailable, err)
	}
	if len(pending) > 0 {
		return fmt.Errorf("migration step %q is not applied: %w", pending[0].name, port.ErrUnavailable)
	}

	return nil
}

// Close closes the database; a Tx or Ready after it fails with
// port.ErrUnavailable.
func (r *Repo) Close() error {
	return r.db.Close()
}

// classify gives a storage error its port error: a lookup that found no row
// is ErrNotFound, a taken key ErrConflict, and a lock held elsewhere past the
// busy timeout ErrUnavailable, whichever statement SQLite reports it on.
// Other constraint failures, such as a missing password hash, stay storage
// failures, since no caller can fix them.
func classify(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %w", port.ErrNotFound, err)
	}

	sqliteErr, ok := errors.AsType[*sqlite.Error](err)
	if !ok {
		return err
	}

	switch code := sqliteErr.Code(); {
	case code == sqlite3.SQLITE_CONSTRAINT_UNIQUE, code == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		return fmt.Errorf("%w: %w", port.ErrConflict, err)
	case code&0xff == sqlite3.SQLITE_BUSY:
		return fmt.Errorf("%w: %w", port.ErrUnavailable, err)
	default:
		return err
	}
}
