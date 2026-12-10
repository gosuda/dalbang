package memrepo

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

// checkPage refuses what dal's checkPage refuses.
func checkPage(pg port.Page) error {
	if pg.ID.Validate() != nil || (port.PageInput{Title: pg.Title, Format: pg.Format, Body: pg.Body, Access: pg.Access}).Validate() != nil {
		return fmt.Errorf("memrepo: page %q breaks port.PageID.Validate or port.PageInput.Validate", pg.ID)
	}

	return nil
}

func (t *tx) CreatePage(_ context.Context, pg port.Page) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case checkPage(pg) != nil:
		return checkPage(pg)
	case hasKey(d.pages, pg.ID):
		return port.ErrConflict
	case !hasKey(d.bots, pg.Bot):
		return fmt.Errorf("memrepo: page %s names bot %s, which is not stored", pg.ID, pg.Bot)
	default:
		d.pages[pg.ID] = pg

		return nil
	}
}

func (t *tx) Page(_ context.Context, id port.PageID) (port.Page, error) {
	return lookup(t, func(d *data) (port.Page, bool) {
		pg, ok := d.pages[id]

		return pg, ok
	})
}

func (t *tx) Pages(_ context.Context, owner port.AccountID) ([]port.Page, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var pages []port.Page
	for _, pg := range d.pages {
		if d.bots[pg.Bot].Owner == owner {
			pages = append(pages, pg)
		}
	}

	slices.SortFunc(pages, func(a, b port.Page) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return pages, nil
}

func (t *tx) UpdatePage(_ context.Context, pg port.Page) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.pages[pg.ID]

	switch {
	case !ok:
		return port.ErrNotFound
	case checkPage(pg) != nil:
		return checkPage(pg)
	default:
		pg.Bot, pg.CreatedAt = stored.Bot, stored.CreatedAt
		d.pages[pg.ID] = pg

		return nil
	}
}

func (t *tx) DeletePage(_ context.Context, id port.PageID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.pages, id):
		return port.ErrNotFound
	default:
		delete(d.pages, id)

		return nil
	}
}
