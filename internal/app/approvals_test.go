package app_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/app/approval"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// TestBuiltinRules: the built-in rules are 20 of each kind, each valid, each
// marked built-in under its own ID, and each that names a tool names one the
// app offers, so no default silently covers nothing.
func TestBuiltinRules(t *testing.T) {
	kinds := map[port.RuleKind]int{}
	ids := map[port.RuleID]bool{}

	for _, r := range approval.Builtin {
		kinds[r.Kind]++
		wantBuiltin(t, r, ids[r.ID])
		ids[r.ID] = true
	}

	if kinds[port.RuleAllow] != port.MaxRulesPerKind || kinds[port.RuleAskFirst] != port.MaxRulesPerKind || len(kinds) != 2 {
		t.Errorf("built-in rules by kind = %v, want %d of each", kinds, port.MaxRulesPerKind)
	}
}

func wantBuiltin(t *testing.T, r port.Rule, seen bool) {
	t.Helper()

	if err := (port.RuleInput{Kind: r.Kind, Scope: r.Scope}).Validate(); err != nil || !r.Builtin || seen {
		t.Errorf("rule %+v: valid %v, built-in %v, ID seen before %v", r, err, r.Builtin, seen)
	}

	if r.Scope.Tool != "" && !slices.Contains(app.ToolNames(), r.Scope.Tool) {
		t.Errorf("rule %s names tool %s, which the app does not offer", r.ID, r.Scope.Tool)
	}
}

var emailScope = port.RuleScope{Tool: "send", Target: port.TargetPattern{Kind: port.TargetRecipient, Value: "@example.com"}}

// TestApproval_alwaysAllowNeedsOffer: a card without a scope offers no
// always_allow, and stays undecided after one.
func TestApproval_alwaysAllowNeedsOffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.model.Script(model.Calls(sendToBob))
		b.post("Tell Bob")
		synctest.Wait()

		raised := b.cards()[0]

		var invalid *port.InvalidError

		err := b.app.DecideApproval(t.Context(), b.p, raised.ID, port.ApprovalDecision{Verdict: port.VerdictAlwaysAllow, Scope: &emailScope})
		if !errors.As(err, &invalid) || invalid.Field != "verdict" || b.card(raised.ID).Decision != nil {
			t.Errorf("always_allow on a card without a scope: %v, want an invalid verdict and no decision", err)
		}
	})
}

// TestApproval_alwaysAllowSavesRule: an always_allow on a card that offers
// one saves the person's scope as an Allow rule in the same decision,
// replacing the oldest Allow rule of an account at the cap and no Ask-first
// rule, and the logged decision names the rule.
func TestApproval_alwaysAllowSavesRule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.model.Script(model.Calls(sendToBob))
		task := b.post("Tell Bob")
		synctest.Wait()

		offered := offerAlwaysAllow(b, task)
		fillRules(b)

		if err := b.app.DecideApproval(t.Context(), b.p, offered, port.ApprovalDecision{Verdict: port.VerdictAlwaysAllow, Scope: &emailScope}); err != nil {
			t.Fatalf("always_allow: %v", err)
		}

		rec := b.card(offered)
		if rec.Decision == nil || rec.Decision.Verdict != port.VerdictAlwaysAllow || rec.Decision.Rule == "" {
			t.Fatalf("the card holds %+v, want an always_allow that names its rule", rec.Decision)
		}

		wantRulesAfterSave(t, b, rec.Decision.Rule)

		decided := payloads[port.ApprovalDecided](b.rig, port.KindApprovalDecided)
		if len(decided) != 1 || decided[0].Rule != rec.Decision.Rule {
			t.Errorf("approval.decided = %+v, want one naming the rule", decided)
		}
	})
}

// offerAlwaysAllow stores a card of task that offers always_allow, beside
// the card the task raised, as the decision table raises one, and returns
// its ID.
func offerAlwaysAllow(b *bots, task port.TaskID) port.ApprovalID {
	b.t.Helper()

	card := b.cards()[0]
	card.ID, card.Call, card.Scope = "card-offered", "call-offered", &port.RuleScope{Tool: "send"}
	call := port.ToolCallRecord{
		Task: task, ID: card.Call, Tool: "send", Effect: port.EffectGated, Digest: card.Digest,
		Status: port.CallAwaitingApproval, Approval: card.ID,
	}

	b.read(func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.CreateToolCall(ctx, call), tx.CreateApproval(ctx, card))
	})

	return card.ID
}

// fillRules gives the account the most Allow rules it may keep, rule-00
// the oldest, and one Ask-first rule older than all of them.
func fillRules(b *bots) {
	b.t.Helper()

	start := time.Now()
	rules := []port.RuleRecord{{
		ID: "rule-ask", Owner: b.p.Account.ID, Kind: port.RuleAskFirst, Scope: port.RuleScope{Effect: port.EffectGated}, CreatedAt: start.Add(-time.Hour),
	}}

	for i := range port.MaxRulesPerKind {
		rules = append(rules, port.RuleRecord{
			ID: port.RuleID(fmt.Sprintf("rule-%02d", i)), Owner: b.p.Account.ID, Kind: port.RuleAllow,
			Scope: port.RuleScope{Tool: "fetch"}, CreatedAt: start.Add(time.Duration(i) * time.Second),
		})
	}

	b.read(func(ctx context.Context, tx port.RepoTx) error {
		var errs []error
		for _, r := range rules {
			errs = append(errs, tx.CreateRule(ctx, r))
		}

		return errors.Join(errs...)
	})
}

// wantRulesAfterSave checks that saved holds the person's scope and that
// the save cost the account its oldest Allow rule only.
func wantRulesAfterSave(t *testing.T, b *bots, saved port.RuleID) {
	t.Helper()

	var rules []port.RuleRecord

	b.read(func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rules, err = tx.Rules(ctx, b.p.Account.ID)

		return err
	})

	byID := map[port.RuleID]port.RuleRecord{}
	for _, r := range rules {
		byID[r.ID] = r
	}

	rule, ok := byID[saved]

	switch {
	case !ok || rule.Kind != port.RuleAllow || rule.Scope != emailScope:
		t.Errorf("the saved rule is %+v (found %v), want an Allow rule of the person's scope", rule, ok)
	case len(rules) != port.MaxRulesPerKind+1:
		t.Errorf("the account keeps %d rules, want %d Allow rules and one Ask-first rule", len(rules), port.MaxRulesPerKind)
	case hasRule(byID, "rule-00") || !hasRule(byID, "rule-01") || !hasRule(byID, "rule-ask"):
		t.Errorf("rules after the save: %v, want only the oldest Allow rule gone", rules)
	}
}

func hasRule(byID map[port.RuleID]port.RuleRecord, id port.RuleID) bool {
	_, ok := byID[id]

	return ok
}
