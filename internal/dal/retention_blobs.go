package dal

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// namedBlobs selects every ref a stored record names. message_images holds
// what json_tree finds in each message at every depth, an image inside a
// tool result too, since only an image part has the key png. A NULL among
// the refs would make NOT IN keep every blob, which errs on keeping.
const namedBlobs = `
	SELECT ref FROM message_images
	UNION SELECT avatar FROM bots
	UNION SELECT json_extract(f.value, '$.blob') FROM skills s, json_each(s.files) f
	UNION SELECT ref FROM account_images`

// heldBlobs selects every ref a task that has not ended holds.
const heldBlobs = `
	SELECT h.ref FROM task_blobs h JOIN tasks t ON t.id = h.task WHERE t.state NOT IN ('done', 'failed')`

// SweepBlobs deletes in one statement, so a transaction that names a blob
// commits either before it, and the blob stays, or after it, and names a
// blob put after before; a task that holds a blob and ends meanwhile only
// lets the next sweep take it. The holds of tasks that ended go in a second
// statement, which no blob depends on.
func (r *Repo) SweepBlobs(ctx context.Context, before time.Time) (int, error) {
	if !r.migrated.Load() {
		return 0, fmt.Errorf("sweep blobs: %w", errNotMigrated)
	}

	res, err := r.db.ExecContext(ctx, `DELETE FROM blobs WHERE put_at < ? AND ref NOT IN (`+namedBlobs+`) AND ref NOT IN (`+heldBlobs+`)`,
		before.UnixNano())
	if err != nil {
		return 0, fmt.Errorf("sweep blobs: %w: %w", port.ErrUnavailable, err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sweep blobs: %w: %w", port.ErrUnavailable, err)
	}

	_, err = r.db.ExecContext(ctx, `DELETE FROM task_blobs WHERE task IN (SELECT id FROM tasks WHERE state IN ('done', 'failed'))`)
	if err != nil {
		return 0, fmt.Errorf("forget the holds of ended tasks: %w: %w", port.ErrUnavailable, err)
	}

	return int(n), nil
}

func (t *tx) HoldBlobs(ctx context.Context, task port.TaskID, refs ...port.BlobRef) error {
	if len(refs) == 0 {
		return nil
	}

	args := make([]any, 0, 2*len(refs))
	for _, ref := range refs {
		args = append(args, string(task), string(ref))
	}

	const row = "(?, ?)"
	_, err := t.exec(ctx, `INSERT INTO task_blobs (task, ref) VALUES `+strings.Repeat(row+", ", len(refs)-1)+row+` ON CONFLICT (task, ref) DO NOTHING`, args...)
	if err != nil {
		return fmt.Errorf("hold %d blobs for task %s: %w", len(refs), task, err)
	}

	return nil
}

// imagesNamedBy selects every ref the bots of account ?1 name, as
// namedBlobs reads them.
const imagesNamedBy = `
	SELECT i.ref FROM message_images i JOIN bots b ON b.id = i.bot WHERE b.owner = ?1
	UNION SELECT avatar FROM bots WHERE owner = ?1`

func (t *tx) DropOldImages(ctx context.Context, account port.AccountID, before time.Time) (int, error) {
	n, err := t.exec(ctx, `DELETE FROM account_images WHERE account = ?1 AND kept_at < ?2 AND ref NOT IN (`+imagesNamedBy+`)`,
		string(account), before.UnixNano())
	if err != nil {
		return 0, fmt.Errorf("drop old images of %s: %w", account, err)
	}

	return int(n), nil
}
