package dal

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

const pageColumns = `id, bot, title, format, body, access, created_at, updated_at`

// checkPage refuses a page whose ID or fields break their Validate, as a
// storage failure.
func checkPage(pg port.Page) error {
	if pg.ID.Validate() != nil || (port.PageInput{Title: pg.Title, Format: pg.Format, Body: pg.Body, Access: pg.Access}).Validate() != nil {
		return fmt.Errorf("page %q breaks port.PageID.Validate or port.PageInput.Validate", pg.ID)
	}

	return nil
}

func (t *tx) CreatePage(ctx context.Context, pg port.Page) error {
	if err := checkPage(pg); err != nil {
		return fmt.Errorf("create page: %w", err)
	}

	if _, err := t.exec(ctx, `INSERT INTO pages (`+pageColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		string(pg.ID), string(pg.Bot), pg.Title, string(pg.Format), string(pg.Body), string(pg.Access),
		timeText(pg.CreatedAt), timeText(pg.UpdatedAt)); err != nil {
		return fmt.Errorf("create page %s: %w", pg.ID, err)
	}

	return nil
}

func scanPage(row scanner) (port.Page, error) {
	var pg port.Page

	err := row.Scan(&pg.ID, &pg.Bot, &pg.Title, &pg.Format, &pg.Body, &pg.Access, timeColumn(&pg.CreatedAt), timeColumn(&pg.UpdatedAt))

	return pg, err
}

func (t *tx) Page(ctx context.Context, id port.PageID) (port.Page, error) {
	pg, err := scanPage(t.sql.QueryRowContext(ctx, `SELECT `+pageColumns+` FROM pages WHERE id = ?`, string(id)))
	if err != nil {
		return port.Page{}, fmt.Errorf("page %s: %w", id, classify(err))
	}

	return pg, nil
}

// Pages sorts in Go, for the reason Bots does.
func (t *tx) Pages(ctx context.Context, owner port.AccountID) ([]port.Page, error) {
	rows, err := t.sql.QueryContext(ctx, `
		SELECT p.id, p.bot, p.title, p.format, p.body, p.access, p.created_at, p.updated_at
		FROM pages AS p JOIN bots AS b ON b.id = p.bot WHERE b.owner = ?`, string(owner))
	pages, err := scanAll(rows, err, scanPage)
	if err != nil {
		return nil, fmt.Errorf("pages of %s: %w", owner, err)
	}

	slices.SortFunc(pages, func(a, b port.Page) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return pages, nil
}

func (t *tx) UpdatePage(ctx context.Context, pg port.Page) error {
	if err := checkPage(pg); err != nil {
		return fmt.Errorf("update page: %w", err)
	}

	n, err := t.exec(ctx, `UPDATE pages SET title = ?, format = ?, body = ?, access = ?, updated_at = ? WHERE id = ?`,
		pg.Title, string(pg.Format), string(pg.Body), string(pg.Access), timeText(pg.UpdatedAt), string(pg.ID))

	switch {
	case err != nil:
		return fmt.Errorf("update page %s: %w", pg.ID, err)
	case n == 0:
		return fmt.Errorf("update page %s: %w", pg.ID, port.ErrNotFound)
	default:
		return nil
	}
}

func (t *tx) DeletePage(ctx context.Context, id port.PageID) error {
	return t.deleteRow(ctx, `DELETE FROM pages WHERE id = ?`, "page", string(id))
}
