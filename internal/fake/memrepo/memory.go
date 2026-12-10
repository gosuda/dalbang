package memrepo

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

func (t *tx) CreateMemoryEntry(_ context.Context, e port.MemoryEntry) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	b, stored := d.bots[e.Bot]

	switch {
	case !stored || !hasKey(d.tasks, e.Source.Task) || !hasKey(d.accounts, e.ProposedBy):
		return fmt.Errorf("memrepo: memory entry %s names bot %s, task %s or account %s, which is not stored", e.ID, e.Bot, e.Source.Task, e.ProposedBy)
	case (port.MemoryInput{Kind: e.Kind, Text: e.Text}).Validate() != nil || e.Source.Validate() != nil:
		return fmt.Errorf("memrepo: memory entry %s breaks port.MemoryInput.Validate or port.MemorySource.Validate", e.ID)
	case e.State != port.InitialMemoryState(b.Owner, e.ProposedBy):
		return fmt.Errorf("memrepo: memory entry %s starts %s, not as its owner and proposer give", e.ID, e.State)
	case hasKey(d.memory, e.ID):
		return port.ErrConflict
	default:
		d.memory[e.ID] = e

		return nil
	}
}

func (t *tx) MemoryEntry(_ context.Context, id port.MemoryEntryID) (port.MemoryEntry, error) {
	return lookup(t, func(d *data) (port.MemoryEntry, bool) {
		e, ok := d.memory[id]

		return e, ok
	})
}

func (t *tx) MemoryEntries(_ context.Context, bot port.BotID) ([]port.MemoryEntry, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var entries []port.MemoryEntry
	for _, e := range d.memory {
		if e.Bot == bot {
			entries = append(entries, e)
		}
	}

	slices.SortFunc(entries, func(a, b port.MemoryEntry) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return entries, nil
}

func (t *tx) UpdateMemoryEntry(_ context.Context, e port.MemoryEntry) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.memory[e.ID]

	switch {
	case !ok:
		return port.ErrNotFound
	case (port.MemoryInput{Kind: e.Kind, Text: e.Text}).Validate() != nil:
		return fmt.Errorf("memrepo: memory entry %s breaks port.MemoryInput.Validate", e.ID)
	default:
		stored.Kind, stored.Text, stored.Untrusted, stored.UpdatedAt = e.Kind, e.Text, e.Untrusted, e.UpdatedAt
		d.memory[e.ID] = stored

		return nil
	}
}

func (t *tx) DecideMemoryEntry(_ context.Context, id port.MemoryEntryID, dec port.MemoryDecision) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.memory[id]
	if !ok {
		return port.ErrNotFound
	}

	switch err := port.CheckMemoryDecision(stored.State, dec.State); {
	case errors.Is(err, port.ErrConflict):
		return err
	case err != nil:
		return fmt.Errorf("memrepo: %s is no decision on a memory entry", dec.State)
	default:
		stored.State, stored.UpdatedAt = dec.State, dec.At
		d.memory[id] = stored

		return nil
	}
}

func (t *tx) DeleteMemoryEntry(_ context.Context, id port.MemoryEntryID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.memory, id):
		return port.ErrNotFound
	default:
		delete(d.memory, id)

		return nil
	}
}
