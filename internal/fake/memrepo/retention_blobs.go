package memrepo

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// SweepBlobs takes the turn as PutBlob does, so it sees only committed
// data and no transaction or put runs beside it.
func (r *Repo) SweepBlobs(ctx context.Context, before time.Time) (int, error) {
	if err := r.turn.Acquire(ctx, 1); err != nil {
		return 0, fmt.Errorf("memrepo: sweep blobs: %w: %w", port.ErrUnavailable, context.Cause(ctx))
	}
	defer r.turn.Release(1)

	named, err := r.data.namedBlobs(func(port.Bot) bool { return true })
	if err != nil {
		return 0, err
	}

	for _, s := range r.data.skills {
		for _, f := range s.Files {
			named[f.Blob] = true
		}
	}

	for key := range r.data.images {
		named[key.ref] = true
	}

	swept := 0
	for ref, stored := range r.blobs {
		if stored.put.Before(before) && !named[ref] {
			delete(r.blobs, ref)
			swept++
		}
	}

	return swept, nil
}

func (t *tx) DropOldImages(_ context.Context, account port.AccountID, before time.Time) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	named, err := d.namedBlobs(func(b port.Bot) bool { return b.Owner == account })
	if err != nil {
		return 0, err
	}

	dropped := 0
	for key, kept := range d.images {
		if key.account == account && kept.Before(before) && !named[key.ref] {
			delete(d.images, key)
			dropped++
		}
	}

	return dropped, nil
}

// namedBlobs returns the refs named by the avatar, the transcript and the
// held messages of each bot that keep selects.
func (d *data) namedBlobs(keep func(port.Bot) bool) (map[port.BlobRef]bool, error) {
	named := map[port.BlobRef]bool{}

	for id, b := range d.bots {
		if !keep(b) {
			continue
		}

		named[b.Avatar] = true

		encoded := d.held[id]
		for _, m := range d.messages[id] {
			encoded = append(slices.Clip(encoded), m.encoded)
		}

		for _, e := range encoded {
			var m port.Message
			if err := json.Unmarshal(e, &m); err != nil {
				return nil, fmt.Errorf("memrepo: a message of bot %s: %w", id, err)
			}

			imagesIn(m.Parts, named)
		}
	}

	return named, nil
}

// imagesIn adds the refs of the images in parts to named, those inside tool
// results too.
func imagesIn(parts []port.Part, named map[port.BlobRef]bool) {
	for _, p := range parts {
		switch p := p.(type) {
		case port.ImagePart:
			named[p.PNG] = true
		case port.ToolResultPart:
			imagesIn(p.Parts, named)
		}
	}
}
