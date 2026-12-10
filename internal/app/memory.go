package app

import (
	"context"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var _ port.Memory = (*App)(nil)

func (a *agent) ListMemory(ctx context.Context, p port.Principal, bot port.BotID) ([]port.MemoryEntry, error) {
	var entries []port.MemoryEntry

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := ownedBot(ctx, tx, p, bot); err != nil {
			return err
		}

		var err error

		entries, err = tx.MemoryEntries(ctx, bot)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list memory: %w", err)
	}

	return entries, nil
}

func (a *agent) EditMemoryEntry(ctx context.Context, p port.Principal, id port.MemoryEntryID, in port.MemoryInput) (port.MemoryEntry, error) {
	if err := in.Validate(); err != nil {
		return port.MemoryEntry{}, fmt.Errorf("edit memory entry: %w", err)
	}

	var e port.MemoryEntry

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var (
			b   port.Bot
			err error
		)

		if e, b, err = ownedEntry(ctx, tx, p, id); err != nil {
			return err
		}

		if b.Status == port.BotArchived {
			return errArchived
		}

		e.Kind, e.Text, e.Untrusted, e.UpdatedAt = in.Kind, in.Text, false, time.Now()

		return tx.UpdateMemoryEntry(ctx, e)
	})
	if err != nil {
		return port.MemoryEntry{}, fmt.Errorf("edit memory entry: %w", err)
	}

	return e, nil
}

func (a *agent) DecideMemoryEntry(ctx context.Context, p port.Principal, id port.MemoryEntryID, approve bool) (port.MemoryEntry, error) {
	d := port.MemoryDecision{State: port.MemoryRejected, At: time.Now()}
	if approve {
		d.State = port.MemoryActive
	}

	var e port.MemoryEntry

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if e, _, err = ownedEntry(ctx, tx, p, id); err != nil {
			return err
		}

		if err := tx.DecideMemoryEntry(ctx, id, d); err != nil {
			return err
		}

		e.State, e.UpdatedAt = d.State, d.At
		decided := fact{botStream(e.Bot), port.MemoryDecided{Entry: id, State: d.State}}

		ended, err := resolve(ctx, tx, about{bot: e.Bot, kind: port.AttentionMemoryEntry, subject: string(id)})
		if err != nil {
			return err
		}

		return appendEvents(ctx, tx, sessionStream(p.SessionID), append([]fact{decided}, ended...)...)
	})
	if err != nil {
		return port.MemoryEntry{}, fmt.Errorf("decide memory entry: %w", err)
	}

	return e, nil
}

func (a *agent) DeleteMemoryEntry(ctx context.Context, p port.Principal, id port.MemoryEntryID) error {
	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		e, _, err := ownedEntry(ctx, tx, p, id)
		if err != nil {
			return err
		}

		if err := tx.DeleteMemoryEntry(ctx, id); err != nil {
			return err
		}

		ended, err := resolve(ctx, tx, about{bot: e.Bot, kind: port.AttentionMemoryEntry, subject: string(id)})
		if err != nil || len(ended) == 0 {
			return err
		}

		return appendEvents(ctx, tx, sessionStream(p.SessionID), ended...)
	})
	if err != nil {
		return fmt.Errorf("delete memory entry: %w", err)
	}

	return nil
}

// ownedEntry returns p's entry id with its bot, and fails for another
// account's as for an unknown one, with ErrNotFound.
func ownedEntry(ctx context.Context, tx port.RepoTx, p port.Principal, id port.MemoryEntryID) (port.MemoryEntry, port.Bot, error) {
	e, err := tx.MemoryEntry(ctx, id)
	if err != nil {
		return port.MemoryEntry{}, port.Bot{}, err
	}

	b, err := ownedBot(ctx, tx, p, e.Bot)
	if err != nil {
		return port.MemoryEntry{}, port.Bot{}, fmt.Errorf("memory entry %s: %w", id, port.ErrNotFound)
	}

	return e, b, nil
}
