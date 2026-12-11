package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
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

		decision, rule, err := personsDecision(p.Account.ID, rec.Card, d)
		if err != nil {
			return err
		}

		if rule != nil {
			if err := saveAllowRule(ctx, tx, *rule); err != nil {
				return err
			}
		}

		lapsed = decision.Source == port.DecidedOnExpiry

		if err := tx.DecideApproval(ctx, id, decision); err != nil {
			return err
		}

		return cardDecided{bot, rec.Card, decision}.log(ctx, tx, sessionStream(p.SessionID))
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

// personsDecision returns the decision that owner's d on card records now,
// a deny by expiry on a card that has lapsed or else d, and the Allow rule
// an always_allow saves with it, nil for any other decision.
func personsDecision(owner port.AccountID, card port.ApprovalCard, d port.ApprovalDecision) (port.CardDecision, *port.RuleRecord, error) {
	decision := port.CardDecision{Verdict: d.Verdict, Source: port.DecidedByPerson, At: time.Now()}

	switch {
	case card.LapsedAt(decision.At):
		return port.CardDecision{Verdict: port.VerdictDeny, Source: port.DecidedOnExpiry, At: decision.At}, nil, nil
	case d.Verdict != port.VerdictAlwaysAllow:
		return decision, nil, nil
	case card.Scope == nil:
		return port.CardDecision{}, nil, &port.InvalidError{Field: "verdict", Reason: "this card offers allow_once and deny only"}
	}

	rule := port.RuleRecord{ID: port.RuleID(rand.Text()), Owner: owner, Kind: port.RuleAllow, Scope: *d.Scope, CreatedAt: decision.At}
	decision.Rule = rule.ID

	return decision, &rule, nil
}

// saveAllowRule stores the Allow rule rule. An owner who keeps
// MaxRulesPerKind Allow rules loses the oldest, as Grok Bot replaces it.
func saveAllowRule(ctx context.Context, tx port.RepoTx, rule port.RuleRecord) error {
	rules, err := tx.Rules(ctx, rule.Owner)
	if err != nil {
		return err
	}

	allows := slices.DeleteFunc(rules, func(r port.RuleRecord) bool { return r.Kind != port.RuleAllow })
	if len(allows) >= port.MaxRulesPerKind {
		if err := tx.DeleteRule(ctx, allows[0].ID); err != nil {
			return err
		}
	}

	return tx.CreateRule(ctx, rule)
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
		return cardDecided{r.bot, rec.Card, d}.facts(ctx, tx)
	}
}

// cardDecided is the decision d on card, of bot's.
type cardDecided struct {
	bot  port.BotID
	card port.ApprovalCard
	d    port.CardDecision
}

// facts resolves the card's attention and returns approval.decided and
// attention.ended to log.
func (c cardDecided) facts(ctx context.Context, tx port.RepoTx) ([]fact, error) {
	decided := fact{botStream(c.bot), port.ApprovalDecided{Approval: c.card.ID, Digest: c.card.Digest, Verdict: c.d.Verdict, Source: c.d.Source, Rule: c.d.Rule}}
	ended, err := resolve(ctx, tx, about{bot: c.bot, kind: port.AttentionApproval, subject: string(c.card.ID)})

	return append([]fact{decided}, ended...), err
}

// log logs the decision as actor's doing, as facts returns it.
func (c cardDecided) log(ctx context.Context, tx port.RepoTx, actor string) error {
	facts, err := c.facts(ctx, tx)
	if err != nil {
		return err
	}

	return appendEvents(ctx, tx, actor, facts...)
}
