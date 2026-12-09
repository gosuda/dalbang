package dal

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

// checkMemoryEntry refuses an entry that breaks the fields' rules or whose
// state does not follow from its bot's owner and proposer. Each refusal is a
// storage failure, since the record was the app's, not a client's.
func (t *tx) checkMemoryEntry(ctx context.Context, e port.MemoryEntry) error {
	if (port.MemoryInput{Kind: e.Kind, Text: e.Text}).Validate() != nil || e.Source.Validate() != nil {
		return fmt.Errorf("memory entry %s breaks port.MemoryInput.Validate or port.MemorySource.Validate", e.ID)
	}

	var owner port.AccountID
	if err := t.sql.QueryRowContext(ctx, `SELECT owner FROM bots WHERE id = ?`, string(e.Bot)).Scan(&owner); err != nil {
		return fmt.Errorf("bot %s of memory entry %s: %w", e.Bot, e.ID, err)
	}

	if want := port.InitialMemoryState(owner, e.ProposedBy); e.State != want {
		return fmt.Errorf("memory entry %s is %s, but an entry %s proposed for %s's bot starts %s", e.ID, e.State, e.ProposedBy, owner, want)
	}

	return nil
}

func (t *tx) CreateMemoryEntry(ctx context.Context, e port.MemoryEntry) error {
	if err := t.checkMemoryEntry(ctx, e); err != nil {
		return fmt.Errorf("create memory entry: %w", err)
	}

	if _, err := t.exec(ctx, `
		INSERT INTO memory_entries (`+memoryColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(e.ID), string(e.Bot), string(e.Kind), e.Text, string(e.Source.Kind), string(e.Source.Task),
		string(e.Source.Call), string(e.ProposedBy), string(e.State), e.Untrusted, timeText(e.CreatedAt),
		timeText(e.UpdatedAt)); err != nil {
		return fmt.Errorf("create memory entry %s: %w", e.ID, err)
	}

	return nil
}

const memoryColumns = `id, bot, kind, text, source_kind, source_task, source_call, proposed_by, state, untrusted, created_at, updated_at`

func scanMemoryEntry(row scanner) (port.MemoryEntry, error) {
	var e port.MemoryEntry

	err := row.Scan(&e.ID, &e.Bot, &e.Kind, &e.Text, &e.Source.Kind, &e.Source.Task, &e.Source.Call, &e.ProposedBy, &e.State,
		&e.Untrusted, timeColumn(&e.CreatedAt), timeColumn(&e.UpdatedAt))

	return e, err
}

func (t *tx) MemoryEntry(ctx context.Context, id port.MemoryEntryID) (port.MemoryEntry, error) {
	e, err := scanMemoryEntry(t.sql.QueryRowContext(ctx, `SELECT `+memoryColumns+` FROM memory_entries WHERE id = ?`, string(id)))
	if err != nil {
		return port.MemoryEntry{}, fmt.Errorf("memory entry %s: %w", id, classify(err))
	}

	return e, nil
}

// MemoryEntries sorts in Go, for the reason Bots does.
func (t *tx) MemoryEntries(ctx context.Context, bot port.BotID) ([]port.MemoryEntry, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+memoryColumns+` FROM memory_entries WHERE bot = ?`, string(bot))
	entries, err := scanAll(rows, err, scanMemoryEntry)
	if err != nil {
		return nil, fmt.Errorf("memory of bot %s: %w", bot, err)
	}

	slices.SortFunc(entries, func(a, b port.MemoryEntry) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return entries, nil
}

func (t *tx) UpdateMemoryEntry(ctx context.Context, e port.MemoryEntry) error {
	if _, err := t.MemoryEntry(ctx, e.ID); err != nil {
		return fmt.Errorf("update %w", err)
	}

	if (port.MemoryInput{Kind: e.Kind, Text: e.Text}).Validate() != nil {
		return fmt.Errorf("update memory entry %s: it breaks port.MemoryInput.Validate", e.ID)
	}

	if _, err := t.exec(ctx, `UPDATE memory_entries SET kind = ?, text = ?, untrusted = ?, updated_at = ? WHERE id = ?`,
		string(e.Kind), e.Text, e.Untrusted, timeText(e.UpdatedAt), string(e.ID)); err != nil {
		return fmt.Errorf("update memory entry %s: %w", e.ID, err)
	}

	return nil
}

func (t *tx) DecideMemoryEntry(ctx context.Context, id port.MemoryEntryID, d port.MemoryDecision) error {
	stored, err := t.MemoryEntry(ctx, id)
	if err != nil {
		return fmt.Errorf("decide %w", err)
	}

	if err := decideMemory(stored.State, d.State); err != nil {
		return fmt.Errorf("decide memory entry %s: %w", id, err)
	}

	if _, err := t.exec(ctx, `UPDATE memory_entries SET state = ?, updated_at = ? WHERE id = ?`,
		string(d.State), timeText(d.At), string(id)); err != nil {
		return fmt.Errorf("decide memory entry %s: %w", id, err)
	}

	return nil
}

// decideMemory applies port.CheckMemoryDecision, passing on its conflict and
// turning its refusal of a state that is no decision into a storage
// failure, since the decision was the app's, not a client's.
func decideMemory(from, to port.MemoryState) error {
	err := port.CheckMemoryDecision(from, to)
	if errors.Is(err, port.ErrConflict) || err == nil {
		return err
	}

	return fmt.Errorf("%s is no decision on a memory entry", to)
}

func (t *tx) DeleteMemoryEntry(ctx context.Context, id port.MemoryEntryID) error {
	return t.deleteRow(ctx, `DELETE FROM memory_entries WHERE id = ?`, "memory entry", string(id))
}
