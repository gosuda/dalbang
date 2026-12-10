package dal

import (
	"context"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func (t *tx) ChangeAccountEmail(ctx context.Context, id port.AccountID, email string) error {
	n, err := t.exec(ctx, `UPDATE accounts SET email = ?, email_confirmed = 0 WHERE id = ?`, email, string(id))
	if err != nil {
		return fmt.Errorf("change the email of account %s: %w", id, err)
	}

	if n == 0 {
		return port.ErrNotFound
	}

	return nil
}

func (t *tx) ConfirmAccountEmail(ctx context.Context, id port.AccountID) error {
	n, err := t.exec(ctx, `UPDATE accounts SET email_confirmed = 1 WHERE id = ?`, string(id))
	if err != nil {
		return fmt.Errorf("confirm the email of account %s: %w", id, err)
	}

	if n == 0 {
		return port.ErrNotFound
	}

	return nil
}

func (t *tx) CreateEmailConfirmation(ctx context.Context, rec port.EmailConfirmationRecord) error {
	if _, err := t.exec(ctx, `INSERT INTO email_confirmations (hash, account, email, expires_at) VALUES (?, ?, ?, ?)`,
		rec.Hash[:], string(rec.Account), rec.Email, timeText(rec.ExpiresAt)); err != nil {
		return fmt.Errorf("create email confirmation: %w", err)
	}

	return nil
}

func (t *tx) TakeEmailConfirmation(ctx context.Context, h port.TokenHash) (port.EmailConfirmationRecord, error) {
	rec := port.EmailConfirmationRecord{Hash: h}

	err := t.sql.QueryRowContext(ctx, `
		DELETE FROM email_confirmations WHERE hash = ? RETURNING account, email, expires_at`, h[:]).
		Scan(&rec.Account, &rec.Email, timeColumn(&rec.ExpiresAt))
	if err != nil {
		return port.EmailConfirmationRecord{}, fmt.Errorf("take email confirmation: %w", classify(err))
	}

	return rec, nil
}

// DeleteLapsedEmailConfirmations compares in Go, since stored times differ in
// width.
func (t *tx) DeleteLapsedEmailConfirmations(ctx context.Context, now time.Time) error {
	rows, err := t.sql.QueryContext(ctx, `SELECT hash, expires_at FROM email_confirmations`)
	links, err := scanAll(rows, err, func(s scanner) (port.EmailConfirmationRecord, error) {
		var (
			rec  port.EmailConfirmationRecord
			hash []byte
		)

		err := s.Scan(&hash, timeColumn(&rec.ExpiresAt))
		copy(rec.Hash[:], hash)

		return rec, err
	})
	if err != nil {
		return fmt.Errorf("delete lapsed email confirmations: %w", err)
	}

	for _, rec := range links {
		if rec.ExpiresAt.After(now) {
			continue
		}

		if _, err := t.exec(ctx, `DELETE FROM email_confirmations WHERE hash = ?`, rec.Hash[:]); err != nil {
			return fmt.Errorf("delete lapsed email confirmations: %w", err)
		}
	}

	return nil
}

func (t *tx) CountEmailConfirmationsOf(ctx context.Context, account port.AccountID) (int, error) {
	var n int
	if err := t.sql.QueryRowContext(ctx, `SELECT count(*) FROM email_confirmations WHERE account = ?`, string(account)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count email confirmations of an account: %w", classify(err))
	}

	return n, nil
}

// CountEmailConfirmationsTo compares the column as it is declared, ignoring
// ASCII letter case.
func (t *tx) CountEmailConfirmationsTo(ctx context.Context, email string) (int, error) {
	var n int
	if err := t.sql.QueryRowContext(ctx, `SELECT count(*) FROM email_confirmations WHERE email = ?`, email).Scan(&n); err != nil {
		return 0, fmt.Errorf("count email confirmations to an address: %w", classify(err))
	}

	return n, nil
}
