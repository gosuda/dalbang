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
