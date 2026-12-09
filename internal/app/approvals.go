package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// DecideApproval records d as the card's first decision, unless the card has
// lapsed: then the lapse is recorded, as the runner's timer would, and the
// call fails with ErrExpired. Storage keeps only the first decision, so of
// two devices deciding at once one wins and the other gets ErrConflict.
func (a *agent) DecideApproval(ctx context.Context, p port.Principal, id port.ApprovalID, d port.ApprovalDecision) error {
	if err := d.Validate(); err != nil {
		return fmt.Errorf("decide approval: %w", err)
	}

	var (
		bot    port.BotID
		lapsed bool
	)

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.Approval(ctx, id)
		if err != nil {
			return err
		}

		_, b, err := ownedTask(ctx, tx, p, rec.Card.Task)
		if err != nil {
			return fmt.Errorf("approval %s: %w", id, port.ErrNotFound)
		}

		bot = b.ID

		if err := decidedBefore(rec); err != nil {
			return err
		}

		decision := port.CardDecision{Verdict: d.Verdict, Source: port.DecidedByPerson, At: time.Now()}
		if !decision.At.Before(rec.Card.ExpiresAt) {
			lapsed = true
			decision = port.CardDecision{Verdict: port.VerdictDeny, Source: port.DecidedOnExpiry, At: decision.At}
		}

		if err := tx.DecideApproval(ctx, id, decision); err != nil {
			return err
		}

		return appendEvents(ctx, tx, sessionStream(p.SessionID), decidedFact(bot, rec.Card, decision))
	})
	if err != nil {
		return fmt.Errorf("decide approval: %w", err)
	}

	a.wake(bot)

	if lapsed {
		return fmt.Errorf("decide approval: the card lapsed, which denied the call: %w", port.ErrExpired)
	}

	return nil
}

// decidedBefore fails for a card that has a decision: with ErrExpired for
// one its lapse decided, with ErrConflict otherwise.
func decidedBefore(rec port.ApprovalRecord) error {
	switch {
	case rec.Decision == nil:
		return nil
	case rec.Decision.Source == port.DecidedOnExpiry:
		return fmt.Errorf("the card lapsed, which denied the call: %w", port.ErrExpired)
	default:
		return fmt.Errorf("the card was decided already: %w", port.ErrConflict)
	}
}

// wake tells bot's runner that a card of its task was decided.
func (a *agent) wake(bot port.BotID) {
	a.mu.Lock()
	r := a.runners[bot]
	a.mu.Unlock()

	if r == nil {
		return
	}

	select {
	case r.decided <- struct{}{}:
	default:
	}
}

// denyCard denies card id of the task for source, a lapse, a stop or an
// abandoned call, unless it was decided first, and returns the fact to log.
func (r *runner) denyCard(ctx context.Context, tx port.RepoTx, id port.ApprovalID, source port.DecisionSource) ([]fact, error) {
	rec, err := tx.Approval(ctx, id)
	if err != nil {
		return nil, err
	}

	d := port.CardDecision{Verdict: port.VerdictDeny, Source: source, At: time.Now()}

	err = tx.DecideApproval(ctx, id, d)

	switch {
	case errors.Is(err, port.ErrConflict):
		return nil, nil
	case err != nil:
		return nil, err
	default:
		return []fact{decidedFact(r.bot, rec.Card, d)}, nil
	}
}

func decidedFact(bot port.BotID, card port.ApprovalCard, d port.CardDecision) fact {
	return fact{botStream(bot), port.ApprovalDecided{Approval: card.ID, Digest: card.Digest, Verdict: d.Verdict, Source: d.Source}}
}
