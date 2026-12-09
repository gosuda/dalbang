package memrepo

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

func (t *tx) CreateRule(_ context.Context, rec port.RuleRecord) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case hasKey(d.rules, rec.ID):
		return port.ErrConflict
	case !hasKey(d.accounts, rec.Owner):
		return fmt.Errorf("memrepo: rule %s names account %s, which is not stored", rec.ID, rec.Owner)
	case port.RuleInput{Kind: rec.Kind, Scope: rec.Scope}.Validate() != nil:
		return fmt.Errorf("memrepo: rule %s breaks port.RuleInput.Validate", rec.ID)
	default:
		d.rules[rec.ID] = rec

		return nil
	}
}

func (t *tx) Rule(_ context.Context, id port.RuleID) (port.RuleRecord, error) {
	return lookup(t, func(d *data) (port.RuleRecord, bool) {
		rec, ok := d.rules[id]

		return rec, ok
	})
}

func (t *tx) Rules(_ context.Context, owner port.AccountID) ([]port.RuleRecord, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var recs []port.RuleRecord
	for _, rec := range d.rules {
		if rec.Owner == owner {
			recs = append(recs, rec)
		}
	}

	slices.SortFunc(recs, func(a, b port.RuleRecord) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return recs, nil
}

func (t *tx) UpdateRule(_ context.Context, rec port.RuleRecord) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.rules[rec.ID]

	switch {
	case !ok:
		return port.ErrNotFound
	case port.RuleInput{Kind: rec.Kind, Scope: rec.Scope}.Validate() != nil:
		return fmt.Errorf("memrepo: rule %s breaks port.RuleInput.Validate", rec.ID)
	default:
		stored.Kind, stored.Scope = rec.Kind, rec.Scope
		d.rules[rec.ID] = stored

		return nil
	}
}

func (t *tx) DeleteRule(_ context.Context, id port.RuleID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.rules, id):
		return port.ErrNotFound
	default:
		delete(d.rules, id)

		return nil
	}
}

func (t *tx) CreateAccountKey(_ context.Context, rec port.AccountKeyRecord) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case hasKey(d.vaultKeys, rec.Account):
		return port.ErrConflict
	case !hasKey(d.accounts, rec.Account):
		return fmt.Errorf("memrepo: vault key of account %s, which is not stored", rec.Account)
	case rec.Wrapped.Validate() != nil:
		return fmt.Errorf("memrepo: the vault key of account %s is not sealed", rec.Account)
	default:
		rec.Wrapped = slices.Clone(rec.Wrapped)
		d.vaultKeys[rec.Account] = rec

		return nil
	}
}

func (t *tx) AccountKey(_ context.Context, account port.AccountID) (port.AccountKeyRecord, error) {
	rec, err := lookup(t, func(d *data) (port.AccountKeyRecord, bool) {
		rec, ok := d.vaultKeys[account]

		return rec, ok
	})
	rec.Wrapped = slices.Clone(rec.Wrapped)

	return rec, err
}

func (t *tx) CreateVaultItem(_ context.Context, rec port.VaultRecord) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case hasKey(d.vault, rec.Item.ID), d.vaultNameTaken(rec.Item):
		return port.ErrConflict
	case !hasKey(d.accounts, rec.Item.Owner), !d.taskStoredOrNone(rec.Item.Task):
		return fmt.Errorf("memrepo: vault item %s names account %s or task %s, which is not stored", rec.Item.ID, rec.Item.Owner, rec.Item.Task)
	case rec.Values.Validate() != nil:
		return fmt.Errorf("memrepo: the values of vault item %s are not sealed", rec.Item.ID)
	default:
		d.vault[rec.Item.ID] = ownVaultRecord(rec)

		return nil
	}
}

func (t *tx) VaultItem(_ context.Context, id port.VaultItemID) (port.VaultRecord, error) {
	rec, err := lookup(t, func(d *data) (port.VaultRecord, bool) {
		rec, ok := d.vault[id]

		return rec, ok
	})

	return ownVaultRecord(rec), err
}

func (t *tx) VaultItems(_ context.Context, owner port.AccountID) ([]port.VaultRecord, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var recs []port.VaultRecord
	for _, rec := range d.vault {
		if rec.Item.Owner == owner {
			recs = append(recs, ownVaultRecord(rec))
		}
	}

	slices.SortFunc(recs, func(a, b port.VaultRecord) int { return cmp.Compare(a.Item.Name, b.Item.Name) })

	return recs, nil
}

func (t *tx) UpdateVaultItem(_ context.Context, rec port.VaultRecord) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.vault[rec.Item.ID]
	if !ok {
		return port.ErrNotFound
	}

	rec.Item.Owner, rec.Item.Kind, rec.Item.CreatedAt = stored.Item.Owner, stored.Item.Kind, stored.Item.CreatedAt

	switch {
	case d.vaultNameTaken(rec.Item):
		return port.ErrConflict
	case !d.taskStoredOrNone(rec.Item.Task):
		return fmt.Errorf("memrepo: vault item %s names task %s, which is not stored", rec.Item.ID, rec.Item.Task)
	case rec.Values.Validate() != nil:
		return fmt.Errorf("memrepo: the values of vault item %s are not sealed", rec.Item.ID)
	default:
		d.vault[rec.Item.ID] = ownVaultRecord(rec)

		return nil
	}
}

func (t *tx) DeleteVaultItem(_ context.Context, id port.VaultItemID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.vault, id):
		return port.ErrNotFound
	default:
		delete(d.vault, id)

		return nil
	}
}

func (t *tx) RetireVaultValues(_ context.Context, owner port.AccountID, sealed port.Sealed) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.accounts, owner):
		return fmt.Errorf("memrepo: retired vault values name account %s, which is not stored", owner)
	case sealed.Validate() != nil:
		return fmt.Errorf("memrepo: retired vault values of %s are not sealed", owner)
	default:
		d.retired[owner] = append(slices.Clip(d.retired[owner]), slices.Clone(sealed))

		return nil
	}
}

func (t *tx) RetiredVaultValues(_ context.Context, owner port.AccountID) ([]port.Sealed, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	sealed := make([]port.Sealed, len(d.retired[owner]))
	for i, s := range d.retired[owner] {
		sealed[i] = slices.Clone(s)
	}

	return sealed, nil
}

// vaultNameTaken reports whether another item of item's owner has its name.
func (d *data) vaultNameTaken(item port.VaultItem) bool {
	for _, other := range d.vault {
		if other.Item.ID != item.ID && other.Item.Owner == item.Owner && other.Item.Name == item.Name {
			return true
		}
	}

	return false
}

// taskStoredOrNone reports whether task is empty or stored.
func (d *data) taskStoredOrNone(task port.TaskID) bool {
	return task == "" || hasKey(d.tasks, task)
}

// ownVaultRecord copies the slices of rec, so neither the caller nor the
// store changes what the other holds.
func ownVaultRecord(rec port.VaultRecord) port.VaultRecord {
	rec.Item.Origins = slices.Clone(rec.Item.Origins)
	rec.Values = slices.Clone(rec.Values)

	return rec
}

func (t *tx) CreateSecureForm(_ context.Context, req port.SecureFormRequest) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case hasKey(d.forms, req.ID):
		return port.ErrConflict
	case !hasKey(d.tasks, req.Task):
		return fmt.Errorf("memrepo: secure form %s names task %s, which is not stored", req.ID, req.Task)
	default:
		req.Origins = slices.Clone(req.Origins)
		d.forms[req.ID] = port.SecureFormRecord{Request: req}

		return nil
	}
}

func (t *tx) SecureForm(_ context.Context, id port.SecureFormID) (port.SecureFormRecord, error) {
	rec, err := lookup(t, func(d *data) (port.SecureFormRecord, bool) {
		rec, ok := d.forms[id]

		return rec, ok
	})

	rec.Request.Origins = slices.Clone(rec.Request.Origins)
	if rec.Closure != nil {
		closure := *rec.Closure
		rec.Closure = &closure
	}

	return rec, err
}

func (t *tx) WaitingSecureForms(_ context.Context, task port.TaskID) ([]port.SecureFormRequest, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var reqs []port.SecureFormRequest
	for _, rec := range d.forms {
		if rec.Request.Task == task && rec.Closure == nil {
			req := rec.Request
			req.Origins = slices.Clone(req.Origins)
			reqs = append(reqs, req)
		}
	}

	slices.SortFunc(reqs, func(a, b port.SecureFormRequest) int { return cmp.Compare(a.ID, b.ID) })

	return reqs, nil
}

func (t *tx) CloseSecureForm(_ context.Context, c port.SecureFormClosure) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	rec, ok := d.forms[c.ID]

	switch {
	case !ok:
		return port.ErrNotFound
	case rec.Closure != nil:
		return port.ErrConflict
	case c.Validate() != nil || c.Task != rec.Request.Task:
		return fmt.Errorf("memrepo: the closure of secure form %s breaks port.SecureFormClosure.Validate or names another task", c.ID)
	default:
		rec.Closure = &c
		d.forms[c.ID] = rec

		return nil
	}
}
