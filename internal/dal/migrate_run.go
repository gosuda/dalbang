package dal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// migrate applies the steps the database lacks, in order, in one
// transaction, after backing up a database that holds anything.
func migrate(ctx context.Context, db *sql.DB, path string, steps []step) error {
	var objects int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema`).Scan(&objects); err != nil {
		return fmt.Errorf("read schema of %s: %w", path, err)
	}

	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS migration_steps (name TEXT PRIMARY KEY) STRICT`); err != nil {
		return fmt.Errorf("create migration record in %s: %w", path, err)
	}

	pending, err := pendingSteps(ctx, db, steps)
	if err != nil {
		return fmt.Errorf("migrate %s: %w", path, err)
	}
	if len(pending) == 0 {
		return nil
	}

	if objects > 0 {
		if err := backup(ctx, db, path, pending[0].name); err != nil {
			return err
		}
	}

	if err := apply(ctx, db, steps); err != nil {
		return fmt.Errorf("migrate %s: %w", path, err)
	}

	return nil
}

// apply runs under the write lock and reads the record again there, since
// another process may have migrated the database since migrate read it.
func apply(ctx context.Context, db *sql.DB, steps []step) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	pending, err := pendingSteps(ctx, tx, steps)
	if err != nil {
		return err
	}

	for _, s := range pending {
		if _, err := tx.ExecContext(ctx, s.sql); err != nil {
			return fmt.Errorf("step %s: %w", s.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO migration_steps (name) VALUES (?)`, s.name); err != nil {
			return fmt.Errorf("record step %s: %w", s.name, err)
		}
	}

	return tx.Commit()
}

// backup copies the database next to its file before the step named before
// runs, so an operator can go back to the copy if the migration goes wrong.
func backup(ctx context.Context, db *sql.DB, path, before string) error {
	name := filepath.Clean(fmt.Sprintf("%s.%s.before-%s.bak", path, time.Now().UTC().Format("20060102T150405Z"), before))

	// VACUUM INTO accepts an empty file, and creating it here keeps the copy
	// of the password hashes as private as the database.
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create backup: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("create backup: %w", err)
	}

	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, name); err != nil {
		return fmt.Errorf("back up %s to %s: %w", path, name, errors.Join(err, os.Remove(name)))
	}

	slog.InfoContext(ctx, "backed up the database before migrating it", "backup", name, "next_step", before)

	return nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// pendingSteps returns the steps the database lacks, in order. It refuses a
// database that records a step steps does not hold, since only a newer
// dalbang writes one and this binary cannot know what that step changed.
func pendingSteps(ctx context.Context, q querier, steps []step) ([]step, error) {
	applied, err := appliedSteps(ctx, q)
	if err != nil {
		return nil, err
	}

	known := make(map[string]bool, len(steps))
	var pending []step
	for _, s := range steps {
		known[s.name] = true
		if !applied[s.name] {
			pending = append(pending, s)
		}
	}

	for name := range applied {
		if !known[name] {
			return nil, fmt.Errorf("the database records migration step %q, which this dalbang does not have: "+
				"the binary is older than the database. Run the dalbang release that migrated it or a newer one, "+
				"or restore the backup taken before that step", name)
		}
	}

	return pending, nil
}

func appliedSteps(ctx context.Context, q querier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM migration_steps`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	applied := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		applied[name] = true
	}

	return applied, rows.Err()
}
