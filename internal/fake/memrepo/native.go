package memrepo

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func (t *tx) CreateAppCode(_ context.Context, rec port.AppCodeRecord) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case rec.Redirect.Validate() != nil || rec.Challenge.Validate() != nil:
		return errors.New("memrepo: an app code's redirect or challenge breaks Validate")
	case hasKey(d.appCodes, rec.Hash):
		return port.ErrConflict
	case !hasKey(d.accounts, rec.Account):
		return fmt.Errorf("memrepo: app code names account %s, which is not stored", rec.Account)
	default:
		d.appCodes[rec.Hash] = rec

		return nil
	}
}

func (t *tx) TakeAppCode(_ context.Context, h port.TokenHash) (port.AppCodeRecord, error) {
	d, err := t.live()
	if err != nil {
		return port.AppCodeRecord{}, err
	}

	rec, ok := d.appCodes[h]
	if !ok {
		return port.AppCodeRecord{}, port.ErrNotFound
	}

	delete(d.appCodes, h)

	return rec, nil
}

func (t *tx) DeleteLapsedAppCodes(_ context.Context, now time.Time) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	maps.DeleteFunc(d.appCodes, func(_ port.TokenHash, rec port.AppCodeRecord) bool { return !rec.ExpiresAt.After(now) })

	return nil
}

func (t *tx) CountAppCodes(_ context.Context, account port.AccountID) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	n := 0

	for _, rec := range d.appCodes {
		if rec.Account == account {
			n++
		}
	}

	return n, nil
}

func (t *tx) PushKey(context.Context) (port.PushKey, error) {
	d, err := t.live()

	switch {
	case err != nil:
		return port.PushKey{}, err
	case d.pushKey == nil:
		return port.PushKey{}, port.ErrNotFound
	default:
		return port.PushKey{PKCS8: bytes.Clone(d.pushKey)}, nil
	}
}

func (t *tx) CreatePushKey(_ context.Context, k port.PushKey) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	if _, err := k.Private(); err != nil {
		return errors.New("memrepo: the push key is no ECDSA P-256 key")
	}

	if d.pushKey != nil {
		return port.ErrConflict
	}

	d.pushKey = bytes.Clone(k.PKCS8)

	return nil
}

// ownKeys gives s keys of its own, so a caller that changes the keys it put
// or got changes nothing stored.
func ownKeys(s port.PushSubscription) port.PushSubscription {
	s.P256DH, s.Auth = bytes.Clone(s.P256DH), bytes.Clone(s.Auth)

	return s
}

func (t *tx) PutPushSubscription(_ context.Context, s port.PushSubscription) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, taken := d.pushSubs[s.ID]

	switch {
	case s.Check() != nil:
		return errors.New("memrepo: the push subscription fails port.PushSubscription.Check")
	case taken && stored.Endpoint != s.Endpoint:
		return port.ErrConflict
	case !hasKey(d.sessions, s.Session):
		return fmt.Errorf("memrepo: push subscription %s names session %s, which is not stored", s.ID, s.Session)
	}

	maps.DeleteFunc(d.pushSubs, func(_ port.PushSubscriptionID, old port.PushSubscription) bool { return old.Endpoint == s.Endpoint })
	d.pushSubs[s.ID] = ownKeys(s)

	return nil
}

func (t *tx) PushSubscriptions(_ context.Context, account port.AccountID) ([]port.PushSubscription, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var subs []port.PushSubscription
	for _, s := range d.pushSubs {
		if d.sessions[s.Session].AccountID == account {
			subs = append(subs, ownKeys(s))
		}
	}

	slices.SortFunc(subs, func(a, b port.PushSubscription) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return subs, nil
}

func (t *tx) DeletePushSubscription(_ context.Context, id port.PushSubscriptionID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.pushSubs, id):
		return port.ErrNotFound
	default:
		delete(d.pushSubs, id)

		return nil
	}
}

// ownEnd gives a an end of its own, for the reason ownKeys copies keys.
func ownEnd(a port.Attention) port.Attention {
	if a.End != nil {
		end := *a.End
		a.End = &end
	}

	return a
}

func (t *tx) CreateAttention(_ context.Context, a port.Attention) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case a.Check() != nil || a.End != nil:
		return fmt.Errorf("memrepo: attention %s fails port.Attention.Check or has ended", a.ID)
	case hasKey(d.attention, a.ID):
		return port.ErrConflict
	case !hasKey(d.bots, a.Bot):
		return fmt.Errorf("memrepo: attention %s names bot %s, which is not stored", a.ID, a.Bot)
	default:
		d.attention[a.ID] = a

		return nil
	}
}

func (t *tx) Attention(_ context.Context, id port.AttentionID) (port.Attention, error) {
	return lookup(t, func(d *data) (port.Attention, bool) {
		a, ok := d.attention[id]

		return ownEnd(a), ok
	})
}

func (t *tx) EscalateAttention(_ context.Context, id port.AttentionID, to port.AttentionStage, next time.Time) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	a, ok := d.attention[id]
	if !ok {
		return port.ErrNotFound
	}

	if want, more := port.NextStage(a.Kind, a.Stage); a.End != nil || !more || want != to {
		return port.ErrConflict
	}

	a.Stage, a.NextAt = to, next
	if a.Check() != nil {
		return fmt.Errorf("memrepo: escalating attention %s would break port.Attention.Check", id)
	}

	d.attention[id] = a

	return nil
}

func (t *tx) EndAttention(_ context.Context, id port.AttentionID, end port.AttentionEnd) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	a, ok := d.attention[id]

	switch {
	case end.Check() != nil:
		return fmt.Errorf("memrepo: the end of attention %s fails port.AttentionEnd.Check", id)
	case !ok:
		return port.ErrNotFound
	case a.End != nil:
		return port.ErrConflict
	default:
		a.End = &end
		d.attention[id] = a

		return nil
	}
}

func (t *tx) DueAttentions(_ context.Context, at time.Time, limit int) ([]port.Attention, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var due []port.Attention
	for _, a := range d.attention {
		if a.End == nil && !a.NextAt.IsZero() && !a.NextAt.After(at) {
			due = append(due, a)
		}
	}

	slices.SortFunc(due, func(a, b port.Attention) int {
		return cmp.Or(a.NextAt.Compare(b.NextAt), cmp.Compare(a.ID, b.ID))
	})

	return due[:min(max(limit, 0), len(due))], nil
}

func (t *tx) OpenAttentions(_ context.Context, bot port.BotID) ([]port.Attention, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var open []port.Attention
	for _, a := range d.attention {
		if a.Bot == bot && a.End == nil {
			open = append(open, a)
		}
	}

	slices.SortFunc(open, func(a, b port.Attention) int {
		return cmp.Or(a.RaisedAt.Compare(b.RaisedAt), cmp.Compare(a.ID, b.ID))
	})

	return open, nil
}
