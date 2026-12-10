package memrepo

import (
	"context"
	"fmt"
	"maps"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func (t *tx) ChangeAccountEmail(_ context.Context, id port.AccountID, email string) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.accounts[id]
	if !ok {
		return port.ErrNotFound
	}

	if owner, taken := d.emails[asciiLower(email)]; taken && owner != id {
		return port.ErrConflict
	}

	delete(d.emails, asciiLower(stored.account.Email))
	d.emails[asciiLower(email)] = id

	stored.account.Email, stored.account.EmailConfirmed = email, false
	d.accounts[id] = stored

	return nil
}

func (t *tx) ConfirmAccountEmail(_ context.Context, id port.AccountID) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.accounts[id]
	if !ok {
		return port.ErrNotFound
	}

	stored.account.EmailConfirmed = true
	d.accounts[id] = stored

	return nil
}

func (t *tx) CreateEmailConfirmation(_ context.Context, rec port.EmailConfirmationRecord) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case hasKey(d.mailLinks, rec.Hash):
		return port.ErrConflict
	case !hasKey(d.accounts, rec.Account):
		return fmt.Errorf("memrepo: email confirmation names account %s, which is not stored", rec.Account)
	default:
		d.mailLinks[rec.Hash] = rec

		return nil
	}
}

func (t *tx) TakeEmailConfirmation(_ context.Context, h port.TokenHash) (port.EmailConfirmationRecord, error) {
	d, err := t.live()
	if err != nil {
		return port.EmailConfirmationRecord{}, err
	}

	rec, ok := d.mailLinks[h]
	if !ok {
		return port.EmailConfirmationRecord{}, port.ErrNotFound
	}

	delete(d.mailLinks, h)

	return rec, nil
}

func (t *tx) DeleteLapsedEmailConfirmations(_ context.Context, now time.Time) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	maps.DeleteFunc(d.mailLinks, func(_ port.TokenHash, rec port.EmailConfirmationRecord) bool { return !rec.ExpiresAt.After(now) })

	return nil
}

func (t *tx) CountEmailConfirmationsOf(_ context.Context, account port.AccountID) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	n := 0

	for _, rec := range d.mailLinks {
		if rec.Account == account {
			n++
		}
	}

	return n, nil
}

func (t *tx) CountEmailConfirmationsTo(_ context.Context, email string) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	n := 0

	for _, rec := range d.mailLinks {
		if asciiLower(rec.Email) == asciiLower(email) {
			n++
		}
	}

	return n, nil
}
