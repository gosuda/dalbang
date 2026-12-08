package app

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/app/approval"
	"gosuda.org/dalbang/internal/port"
)

var _ port.Rules = (*App)(nil)

func (a *agent) ListRules(ctx context.Context, p port.Principal) ([]port.Rule, error) {
	var rules []port.Rule

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rules, err = rulesOf(ctx, tx, p.Account.ID)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list rules: %w", err)
	}

	return rules, nil
}

func (a *agent) CreateRule(ctx context.Context, p port.Principal, in port.RuleInput) (port.Rule, error) {
	if err := in.Validate(); err != nil {
		return port.Rule{}, fmt.Errorf("create rule: %w", err)
	}

	rec := port.RuleRecord{ID: port.RuleID(rand.Text()), Owner: p.Account.ID, Kind: in.Kind, Scope: in.Scope, CreatedAt: time.Now()}

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := roomFor(ctx, tx, rec); err != nil {
			return err
		}

		return tx.CreateRule(ctx, rec)
	})
	if err != nil {
		return port.Rule{}, fmt.Errorf("create rule: %w", err)
	}

	return ruleOf(rec), nil
}

func (a *agent) UpdateRule(ctx context.Context, p port.Principal, id port.RuleID, in port.RuleInput) (port.Rule, error) {
	if err := in.Validate(); err != nil {
		return port.Rule{}, fmt.Errorf("update rule: %w", err)
	}

	var rec port.RuleRecord

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if rec, err = ownedRule(ctx, tx, p, id); err != nil {
			return err
		}

		rec.Kind, rec.Scope = in.Kind, in.Scope
		if err := roomFor(ctx, tx, rec); err != nil {
			return err
		}

		return tx.UpdateRule(ctx, rec)
	})
	if err != nil {
		return port.Rule{}, fmt.Errorf("update rule: %w", err)
	}

	return ruleOf(rec), nil
}

func (a *agent) DeleteRule(ctx context.Context, p port.Principal, id port.RuleID) error {
	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := ownedRule(ctx, tx, p, id); err != nil {
			return err
		}

		return tx.DeleteRule(ctx, id)
	})
	if err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}

	return nil
}

// rulesOf returns the rules that decide owner's calls: the built-in rules,
// then owner's own, oldest first.
func rulesOf(ctx context.Context, tx port.RepoTx, owner port.AccountID) ([]port.Rule, error) {
	own, err := tx.Rules(ctx, owner)
	if err != nil {
		return nil, err
	}

	rules := slices.Clone(approval.Builtin)
	for _, rec := range own {
		rules = append(rules, ruleOf(rec))
	}

	return rules, nil
}

func ruleOf(rec port.RuleRecord) port.Rule {
	return port.Rule{ID: rec.ID, Kind: rec.Kind, Scope: rec.Scope}
}

// ownedRule returns p's rule id. A built-in rule fails with ErrForbidden,
// and another account's as an unknown one does, with ErrNotFound.
func ownedRule(ctx context.Context, tx port.RepoTx, p port.Principal, id port.RuleID) (port.RuleRecord, error) {
	if slices.ContainsFunc(approval.Builtin, func(r port.Rule) bool { return r.ID == id }) {
		return port.RuleRecord{}, fmt.Errorf("rule %s is built in: %w", id, port.ErrForbidden)
	}

	rec, err := tx.Rule(ctx, id)
	if err != nil {
		return port.RuleRecord{}, err
	}

	if rec.Owner != p.Account.ID {
		return port.RuleRecord{}, fmt.Errorf("rule %s: %w", id, port.ErrNotFound)
	}

	return rec, nil
}

// roomFor fails with ErrConflict when rec's owner keeps MaxRulesPerKind
// rules of rec's kind besides rec, so rec cannot be stored as it is.
func roomFor(ctx context.Context, tx port.RepoTx, rec port.RuleRecord) error {
	own, err := tx.Rules(ctx, rec.Owner)
	if err != nil {
		return err
	}

	kept := 0

	for _, r := range own {
		if r.Kind == rec.Kind && r.ID != rec.ID {
			kept++
		}
	}

	if kept >= port.MaxRulesPerKind {
		return fmt.Errorf("the account keeps %d %s rules: %w", kept, rec.Kind, port.ErrConflict)
	}

	return nil
}

// offeredScope is the Allow rule a card's always_allow offers for a call of
// scope: its tool on exactly its target, which the person may widen before
// deciding.
func offeredScope(scope port.CallScope) *port.RuleScope {
	return &port.RuleScope{Tool: scope.Tool, Target: port.TargetPattern{Kind: scope.Target.Kind, Value: scope.Target.Value}}
}
