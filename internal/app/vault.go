package app

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var _ port.Vault = (*App)(nil)

// ListVaultItems returns p's saved items; the values a Secure Form gave one
// task stay with that task.
func (a *agent) ListVaultItems(ctx context.Context, p port.Principal) ([]port.VaultItem, error) {
	if a.keys.server == nil {
		return nil, fmt.Errorf("list vault items: %w", errNoVault)
	}

	var items []port.VaultItem

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		recs, err := tx.VaultItems(ctx, p.Account.ID)

		for _, rec := range recs {
			if rec.Task == "" {
				items = append(items, rec.Item)
			}
		}

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list vault items: %w", err)
	}

	return items, nil
}

func (a *agent) CreateVaultItem(ctx context.Context, p port.Principal, in port.VaultItemInput) (port.VaultItem, error) {
	var item port.VaultItem

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		item, err = a.newItem(ctx, tx, port.VaultRecord{Owner: p.Account.ID}, in)

		return err
	})
	if err != nil {
		return port.VaultItem{}, fmt.Errorf("create vault item: %w", err)
	}

	return item, nil
}

// newItem seals in's values to the key of whose Owner and stores them as a
// new item of that owner's, which serves only whose Task when it is set.
func (a *agent) newItem(ctx context.Context, tx port.RepoTx, whose port.VaultRecord, in port.VaultItemInput) (port.VaultItem, error) {
	if err := in.Validate(); err != nil {
		return port.VaultItem{}, err
	}

	if err := in.RequireValues(); err != nil {
		return port.VaultItem{}, err
	}

	now := time.Now()
	rec := whose
	rec.Item = port.VaultItem{ID: port.VaultItemID(rand.Text()), Kind: in.Kind, CreatedAt: now}
	describe(&rec.Item, in, now)

	if err := nameFree(ctx, tx, rec); err != nil {
		return port.VaultItem{}, err
	}

	var err error
	if rec.Values, err = a.seal(ctx, tx, rec.Owner, in.Values); err != nil {
		return port.VaultItem{}, err
	}

	return rec.Item, tx.CreateVaultItem(ctx, rec)
}

// UpdateVaultItem replaces what in gives of p's saved item id.
func (a *agent) UpdateVaultItem(ctx context.Context, p port.Principal, id port.VaultItemID, in port.VaultItemInput) (port.VaultItem, error) {
	if err := in.Validate(); err != nil {
		return port.VaultItem{}, fmt.Errorf("update vault item: %w", err)
	}

	var item port.VaultItem

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		stored, err := ownedItem(ctx, tx, p, id)
		if err != nil {
			return err
		}

		if in.Kind != stored.Item.Kind {
			return &port.InvalidError{Field: "kind", Reason: fmt.Sprintf("must stay %s", stored.Item.Kind)}
		}

		key, err := a.keys.account(ctx, tx, p.Account.ID)
		if err != nil {
			return err
		}

		values, err := openValues(stored.Values, key)
		if err != nil {
			return err
		}

		if len(in.Values) > 0 {
			if err := tx.RetireVaultValues(ctx, stored.Owner, stored.Values); err != nil {
				return err
			}
		}

		maps.Copy(values, in.Values)

		describe(&stored.Item, port.VaultItemInput{Name: in.Name, Origins: in.Origins, Username: in.Username, EnvName: in.EnvName, Values: values}, time.Now())

		if err := nameFree(ctx, tx, stored); err != nil {
			return err
		}

		if stored.Values, err = a.seal(ctx, tx, stored.Owner, values); err != nil {
			return err
		}

		item = stored.Item

		return tx.UpdateVaultItem(ctx, stored)
	})
	if err != nil {
		return port.VaultItem{}, fmt.Errorf("update vault item: %w", err)
	}

	a.relisten(ctx, p.Account.ID, id)

	return item, nil
}

// DeleteVaultItem deletes p's saved item id, and restarts the listeners
// of the channels that sign in with it, so none listens on with its value.
func (a *agent) DeleteVaultItem(ctx context.Context, p port.Principal, id port.VaultItemID) error {
	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := ownedItem(ctx, tx, p, id)
		if err != nil {
			return err
		}

		return retireItem(ctx, tx, rec)
	})
	if err != nil {
		return fmt.Errorf("delete vault item: %w", err)
	}

	a.relisten(ctx, p.Account.ID, id)

	return nil
}

// ownedItem returns p's saved item id, and fails with ErrNotFound for
// another account's and for the values of one task, as for an unknown one.
// retireItem deletes rec's item and keeps its values for the scrubber
// (Invariant 1): a guest file or process may still hold a copy.
func retireItem(ctx context.Context, tx port.RepoTx, rec port.VaultRecord) error {
	if err := tx.RetireVaultValues(ctx, rec.Owner, rec.Values); err != nil {
		return err
	}

	return tx.DeleteVaultItem(ctx, rec.Item.ID)
}

// nameFree fails with an *InvalidError when another item of rec's owner
// holds the name of rec's item. Names are unique across all of an account's
// items, those that serve one running task included, which no list shows;
// so the error says which kind holds it, and a name a task holds frees when
// that task ends.
func nameFree(ctx context.Context, tx port.RepoTx, rec port.VaultRecord) error {
	recs, err := tx.VaultItems(ctx, rec.Owner)
	if err != nil {
		return err
	}

	i := slices.IndexFunc(recs, func(other port.VaultRecord) bool {
		return other.Item.Name == rec.Item.Name && other.Item.ID != rec.Item.ID
	})

	switch {
	case i < 0:
		return nil
	case recs[i].Task != "":
		return &port.InvalidError{Field: "name", Reason: "is held by a value a running task was given, until that task ends"}
	default:
		return &port.InvalidError{Field: "name", Reason: "is the name of a saved vault item"}
	}
}

func ownedItem(ctx context.Context, tx port.RepoTx, p port.Principal, id port.VaultItemID) (port.VaultRecord, error) {
	rec, err := tx.VaultItem(ctx, id)
	if err != nil {
		return port.VaultRecord{}, err
	}

	if rec.Owner != p.Account.ID || rec.Task != "" {
		return port.VaultRecord{}, fmt.Errorf("vault item %s: %w", id, port.ErrNotFound)
	}

	return rec, nil
}

// seal returns values sealed to owner's key.
func (a *agent) seal(ctx context.Context, tx port.RepoTx, owner port.AccountID, values port.VaultValues) (port.Sealed, error) {
	key, err := a.keys.account(ctx, tx, owner)
	if err != nil {
		return nil, err
	}

	return sealValues(values, key)
}

// describe sets what item shows of in, values whole: its names, origins,
// username and the last four digits of a card's number.
func describe(item *port.VaultItem, in port.VaultItemInput, now time.Time) {
	item.Name, item.Origins, item.Username, item.EnvName, item.UpdatedAt = in.Name, slices.Clone(in.Origins), in.Username, in.EnvName, now
	item.CardLast4 = ""

	if number, ok := in.Values[port.FieldCardNumber]; ok {
		_ = number.Use(func(v []byte) error {
			item.CardLast4 = string(v[max(0, len(v)-4):])

			return nil
		})
	}
}
