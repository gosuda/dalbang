package app

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var _ port.PushSubscriptions = (*App)(nil)

// SubscribePush counts only the live subscriptions of other endpoints
// against the cap, deleting those of ended sessions first, so a device that
// subscribes again, or an account whose old devices signed out, is not
// refused.
func (a *App) SubscribePush(ctx context.Context, p port.Principal, in port.PushSubscriptionInput) (port.PushSubscription, error) {
	if err := in.Validate(); err != nil {
		return port.PushSubscription{}, fmt.Errorf("subscribe push: %w", err)
	}

	if a.notices.pusher == nil {
		return port.PushSubscription{}, fmt.Errorf("subscribe push: this server has no https origin: %w", port.ErrUnavailable)
	}

	sub, err := in.Subscription(port.PushSubscriptionID(rand.Text()), p.SessionID, time.Now())
	if err != nil {
		return port.PushSubscription{}, fmt.Errorf("subscribe push: %w", err)
	}

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		live, err := liveSubscriptions(ctx, tx, p.Account.ID, sub.CreatedAt)
		if err != nil {
			return err
		}

		others := slices.DeleteFunc(live, func(s port.PushSubscription) bool { return s.Endpoint == sub.Endpoint })
		if len(others) >= port.MaxPushSubscriptions {
			return fmt.Errorf("the account has %d push subscriptions: %w", port.MaxPushSubscriptions, port.ErrConflict)
		}

		return tx.PutPushSubscription(ctx, sub)
	})
	if err != nil {
		return port.PushSubscription{}, fmt.Errorf("subscribe push: %w", err)
	}

	return sub, nil
}

func (a *App) UnsubscribePush(ctx context.Context, p port.Principal, id port.PushSubscriptionID) error {
	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		subs, err := tx.PushSubscriptions(ctx, p.Account.ID)
		if err != nil {
			return err
		}

		if !slices.ContainsFunc(subs, func(s port.PushSubscription) bool { return s.ID == id }) {
			return fmt.Errorf("push subscription %s: %w", id, port.ErrNotFound)
		}

		return tx.DeletePushSubscription(ctx, id)
	})
	if err != nil {
		return fmt.Errorf("unsubscribe push: %w", err)
	}

	return nil
}
