package dal

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func (t *tx) CreateAppCode(ctx context.Context, rec port.AppCodeRecord) error {
	if rec.Redirect.Validate() != nil || rec.Challenge.Validate() != nil {
		return errors.New("create app code: its redirect or challenge breaks port.AppRedirect.Validate or port.CodeChallenge.Validate")
	}

	if _, err := t.exec(ctx, `INSERT INTO app_codes (hash, account, redirect, challenge, expires_at) VALUES (?, ?, ?, ?, ?)`,
		rec.Hash[:], string(rec.Account), string(rec.Redirect), string(rec.Challenge), timeText(rec.ExpiresAt)); err != nil {
		return fmt.Errorf("create app code: %w", err)
	}

	return nil
}

func (t *tx) TakeAppCode(ctx context.Context, h port.TokenHash) (port.AppCodeRecord, error) {
	rec := port.AppCodeRecord{Hash: h}

	err := t.sql.QueryRowContext(ctx, `
		DELETE FROM app_codes WHERE hash = ? RETURNING account, redirect, challenge, expires_at`, h[:]).
		Scan(&rec.Account, &rec.Redirect, &rec.Challenge, timeColumn(&rec.ExpiresAt))
	if err != nil {
		return port.AppCodeRecord{}, fmt.Errorf("take app code: %w", classify(err))
	}

	return rec, nil
}

// DeleteLapsedAppCodes compares in Go, since stored times differ in width.
func (t *tx) DeleteLapsedAppCodes(ctx context.Context, now time.Time) error {
	rows, err := t.sql.QueryContext(ctx, `SELECT hash, expires_at FROM app_codes`)
	codes, err := scanAll(rows, err, func(s scanner) (port.AppCodeRecord, error) {
		var (
			rec  port.AppCodeRecord
			hash []byte
		)

		err := s.Scan(&hash, timeColumn(&rec.ExpiresAt))
		copy(rec.Hash[:], hash)

		return rec, err
	})
	if err != nil {
		return fmt.Errorf("delete lapsed app codes: %w", err)
	}

	for _, rec := range codes {
		if rec.ExpiresAt.After(now) {
			continue
		}

		if _, err := t.exec(ctx, `DELETE FROM app_codes WHERE hash = ?`, rec.Hash[:]); err != nil {
			return fmt.Errorf("delete lapsed app codes: %w", err)
		}
	}

	return nil
}

func (t *tx) CountAppCodes(ctx context.Context, account port.AccountID) (int, error) {
	var n int
	if err := t.sql.QueryRowContext(ctx, `SELECT count(*) FROM app_codes WHERE account = ?`, string(account)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count app codes: %w", classify(err))
	}

	return n, nil
}

func (t *tx) PushKey(ctx context.Context) (port.PushKey, error) {
	var k port.PushKey
	if err := t.sql.QueryRowContext(ctx, `SELECT pkcs8 FROM push_key WHERE id = 1`).Scan(&k.PKCS8); err != nil {
		return port.PushKey{}, fmt.Errorf("push key: %w", classify(err))
	}

	return k, nil
}

func (t *tx) CreatePushKey(ctx context.Context, k port.PushKey) error {
	if _, err := k.Private(); err != nil {
		return errors.New("create push key: it is no ECDSA P-256 key in PKCS #8")
	}

	if _, err := t.exec(ctx, `INSERT INTO push_key (id, pkcs8) VALUES (1, ?)`, k.PKCS8); err != nil {
		return fmt.Errorf("create push key: %w", err)
	}

	return nil
}

const pushColumns = `id, session, endpoint, p256dh, auth, created_at`

// PutPushSubscription checks the ID before it deletes by endpoint, so a
// conflict changes nothing.
func (t *tx) PutPushSubscription(ctx context.Context, s port.PushSubscription) error {
	if s.Check() != nil {
		return fmt.Errorf("put push subscription %s: it breaks port.PushSubscription.Check", s.ID)
	}

	var endpoint string
	err := t.sql.QueryRowContext(ctx, `SELECT endpoint FROM push_subscriptions WHERE id = ?`, string(s.ID)).Scan(&endpoint)

	switch {
	case err == nil && endpoint != s.Endpoint:
		return fmt.Errorf("put push subscription %s: %w", s.ID, port.ErrConflict)
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("put push subscription %s: %w", s.ID, err)
	}

	if _, err := t.exec(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, s.Endpoint); err != nil {
		return fmt.Errorf("put push subscription %s: %w", s.ID, err)
	}

	if _, err := t.exec(ctx, `INSERT INTO push_subscriptions (`+pushColumns+`) VALUES (?, ?, ?, ?, ?, ?)`,
		string(s.ID), string(s.Session), s.Endpoint, s.P256DH, s.Auth, timeText(s.CreatedAt)); err != nil {
		return fmt.Errorf("put push subscription %s: %w", s.ID, err)
	}

	return nil
}

func scanPushSubscription(row scanner) (port.PushSubscription, error) {
	var s port.PushSubscription
	err := row.Scan(&s.ID, &s.Session, &s.Endpoint, &s.P256DH, &s.Auth, timeColumn(&s.CreatedAt))

	return s, err
}

// PushSubscriptions sorts in Go, for the reason Bots does.
func (t *tx) PushSubscriptions(ctx context.Context, account port.AccountID) ([]port.PushSubscription, error) {
	rows, err := t.sql.QueryContext(ctx, `
		SELECT p.id, p.session, p.endpoint, p.p256dh, p.auth, p.created_at
		FROM push_subscriptions AS p JOIN sessions AS s ON s.id = p.session WHERE s.account_id = ?`, string(account))
	subs, err := scanAll(rows, err, scanPushSubscription)
	if err != nil {
		return nil, fmt.Errorf("push subscriptions of %s: %w", account, err)
	}

	slices.SortFunc(subs, func(a, b port.PushSubscription) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return subs, nil
}

func (t *tx) DeletePushSubscription(ctx context.Context, id port.PushSubscriptionID) error {
	return t.deleteRow(ctx, `DELETE FROM push_subscriptions WHERE id = ?`, "push subscription", string(id))
}

const attentionColumns = `id, bot, kind, subject, title, body, stage, raised_at, lapses_at, next_at, outcome, ended_at, ended_by`

func (t *tx) CreateAttention(ctx context.Context, a port.Attention) error {
	if a.Check() != nil || a.End != nil {
		return fmt.Errorf("create attention %s: it fails port.Attention.Check or has ended", a.ID)
	}

	if _, err := t.exec(ctx, `INSERT INTO attentions (`+attentionColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, NULL)`,
		string(a.ID), string(a.Bot), string(a.Kind), a.Subject, a.Title, a.Body, string(a.Stage),
		timeText(a.RaisedAt), timeOrNull(a.LapsesAt), timeOrNull(a.NextAt)); err != nil {
		return fmt.Errorf("create attention %s: %w", a.ID, err)
	}

	return nil
}

func scanAttention(row scanner) (port.Attention, error) {
	var (
		a                             port.Attention
		lapses, next, outcome, at, by sql.NullString
	)

	if err := row.Scan(&a.ID, &a.Bot, &a.Kind, &a.Subject, &a.Title, &a.Body, &a.Stage, timeColumn(&a.RaisedAt),
		&lapses, &next, &outcome, &at, &by); err != nil {
		return port.Attention{}, err
	}

	if err := errors.Join(scanTimeOrNull(lapses, &a.LapsesAt), scanTimeOrNull(next, &a.NextAt)); err != nil {
		return port.Attention{}, err
	}

	if outcome.Valid {
		end := port.AttentionEnd{Outcome: port.AttentionOutcome(outcome.String), By: port.SessionID(by.String)}
		if err := scanTimeOrNull(at, &end.At); err != nil {
			return port.Attention{}, err
		}
		a.End = &end
	}

	return a, nil
}

func (t *tx) Attention(ctx context.Context, id port.AttentionID) (port.Attention, error) {
	a, err := scanAttention(t.sql.QueryRowContext(ctx, `SELECT `+attentionColumns+` FROM attentions WHERE id = ?`, string(id)))
	if err != nil {
		return port.Attention{}, fmt.Errorf("attention %s: %w", id, classify(err))
	}

	return a, nil
}

func (t *tx) EscalateAttention(ctx context.Context, id port.AttentionID, to port.AttentionStage, next time.Time) error {
	a, err := t.Attention(ctx, id)
	if err != nil {
		return fmt.Errorf("escalate: %w", err)
	}

	if want, ok := port.NextStage(a.Kind, a.Stage); a.End != nil || !ok || want != to {
		return fmt.Errorf("escalate attention %s to %s from %s: %w", id, to, a.Stage, port.ErrConflict)
	}

	a.Stage, a.NextAt = to, next
	if a.Check() != nil {
		return fmt.Errorf("escalate attention %s to %s: the result breaks port.Attention.Check", id, to)
	}

	if _, err := t.exec(ctx, `UPDATE attentions SET stage = ?, next_at = ? WHERE id = ?`, string(to), timeOrNull(next), string(id)); err != nil {
		return fmt.Errorf("escalate attention %s: %w", id, err)
	}

	return nil
}

func (t *tx) EndAttention(ctx context.Context, id port.AttentionID, end port.AttentionEnd) error {
	if end.Check() != nil {
		return fmt.Errorf("end attention %s: the end breaks port.AttentionEnd.Check", id)
	}

	a, err := t.Attention(ctx, id)
	if err != nil {
		return fmt.Errorf("end: %w", err)
	}

	if a.End != nil {
		return fmt.Errorf("end attention %s: %w", id, port.ErrConflict)
	}

	if _, err := t.exec(ctx, `UPDATE attentions SET outcome = ?, ended_at = ?, ended_by = ? WHERE id = ?`,
		string(end.Outcome), timeText(end.At), nullText(string(end.By)), string(id)); err != nil {
		return fmt.Errorf("end attention %s: %w", id, err)
	}

	return nil
}

// DueAttentions filters and sorts in Go, since stored times differ in width.
func (t *tx) DueAttentions(ctx context.Context, at time.Time, limit int) ([]port.Attention, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+attentionColumns+` FROM attentions WHERE outcome IS NULL AND next_at IS NOT NULL`)
	open, err := scanAll(rows, err, scanAttention)
	if err != nil {
		return nil, fmt.Errorf("due attentions: %w", err)
	}

	due := slices.DeleteFunc(open, func(a port.Attention) bool { return a.NextAt.After(at) })
	slices.SortFunc(due, func(a, b port.Attention) int {
		return cmp.Or(a.NextAt.Compare(b.NextAt), cmp.Compare(a.ID, b.ID))
	})

	return due[:min(max(limit, 0), len(due))], nil
}

func (t *tx) OpenAttentions(ctx context.Context, bot port.BotID) ([]port.Attention, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+attentionColumns+` FROM attentions WHERE bot = ? AND outcome IS NULL`, string(bot))
	open, err := scanAll(rows, err, scanAttention)
	if err != nil {
		return nil, fmt.Errorf("open attentions of %s: %w", bot, err)
	}

	slices.SortFunc(open, func(a, b port.Attention) int {
		return cmp.Or(a.RaisedAt.Compare(b.RaisedAt), cmp.Compare(a.ID, b.ID))
	})

	return open, nil
}
