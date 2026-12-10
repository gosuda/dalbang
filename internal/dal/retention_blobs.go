package dal

import (
	"context"
	"fmt"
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

// SweepBlobs deletes in one statement, so a transaction that names a blob
// commits either before it, and the blob stays, or after it, and names a
// blob put after before.
func (r *Repo) SweepBlobs(ctx context.Context, before time.Time) (int, error) {
	if !r.migrated.Load() {
		return 0, fmt.Errorf("sweep blobs: %w", errNotMigrated)
	}

	res, err := r.db.ExecContext(ctx, `DELETE FROM blobs WHERE put_at < ? AND ref NOT IN (`+namedBlobs+`)`, before.UnixNano())
	if err != nil {
		return 0, fmt.Errorf("sweep blobs: %w: %w", port.ErrUnavailable, err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sweep blobs: %w: %w", port.ErrUnavailable, err)
	}

	return int(n), nil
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
