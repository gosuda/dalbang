package app_test

import (
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app/approval"
	"gosuda.org/dalbang/internal/port"
)

var fetchRule = port.RuleInput{Kind: port.RuleAllow, Scope: port.RuleScope{Tool: "fetch"}}

// TestRules_listBuiltinFirst: a person sees the built-in rules first, in
// their order, then their own, oldest first, and never another account's.
func TestRules_listBuiltinFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		bo := b.person("bo")

		first := createRule(t, b, b.p, fetchRule)

		time.Sleep(time.Second)

		second := createRule(t, b, b.p, port.RuleInput{Kind: port.RuleAskFirst, Scope: port.RuleScope{Effect: port.EffectExternal}})
		createRule(t, b, bo, fetchRule)

		rules, err := b.app.ListRules(t.Context(), b.p)
		if err != nil {
			t.Fatalf("ListRules: %v", err)
		}

		n := len(approval.Builtin)
		if len(rules) != n+2 || rules[0] != approval.Builtin[0] || rules[n-1] != approval.Builtin[n-1] || rules[n] != first || rules[n+1] != second {
			t.Errorf("rules %+v, want the %d built-in rules, then %+v and %+v", rules, n, first, second)
		}
	})
}

// TestRules_capPerKind: an account keeps at most 20 rules of each kind: a
// 21st fails with a conflict, and so does a move into a full kind, while a
// rule of the other kind and an update within a kind still go.
func TestRules_capPerKind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)

		var last port.Rule
		for range port.MaxRulesPerKind {
			last = createRule(t, b, b.p, fetchRule)
		}

		_, err := b.app.CreateRule(t.Context(), b.p, fetchRule)
		wantCode(t, "a 21st Allow rule", err, port.CodeConflict)

		ask := createRule(t, b, b.p, port.RuleInput{Kind: port.RuleAskFirst, Scope: port.RuleScope{Tool: "fetch"}})

		_, err = b.app.UpdateRule(t.Context(), b.p, ask.ID, fetchRule)
		wantCode(t, "a move into the full Allow kind", err, port.CodeConflict)

		narrowed := port.RuleInput{Kind: port.RuleAllow, Scope: port.RuleScope{Tool: "fetch", Effect: port.EffectExternal}}
		if got, err := b.app.UpdateRule(t.Context(), b.p, last.ID, narrowed); err != nil || got.Scope != narrowed.Scope {
			t.Errorf("an update within the full kind: %+v, %v", got, err)
		}
	})
}

// TestRules_onlyTheOwnersOwn: a built-in rule cannot be changed or deleted,
// another account's rule is as unknown as a missing one, and a deleted rule
// is gone.
func TestRules_onlyTheOwnersOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		bos := createRule(t, b, b.person("bo"), fetchRule)
		mine := createRule(t, b, b.p, fetchRule)
		builtin := approval.Builtin[0].ID

		_, err := b.app.UpdateRule(t.Context(), b.p, builtin, fetchRule)
		wantCode(t, "update a built-in rule", err, port.CodeForbidden)
		wantCode(t, "delete a built-in rule", b.app.DeleteRule(t.Context(), b.p, builtin), port.CodeForbidden)

		_, err = b.app.UpdateRule(t.Context(), b.p, bos.ID, fetchRule)
		wantCode(t, "update another account's rule", err, port.CodeNotFound)
		wantCode(t, "delete another account's rule", b.app.DeleteRule(t.Context(), b.p, bos.ID), port.CodeNotFound)

		_, err = b.app.CreateRule(t.Context(), b.p, port.RuleInput{Kind: port.RuleAllow})
		wantCode(t, "a rule of an empty scope", err, port.CodeInvalid)

		if err := b.app.DeleteRule(t.Context(), b.p, mine.ID); err != nil {
			t.Fatalf("DeleteRule: %v", err)
		}

		wantCode(t, "delete it again", b.app.DeleteRule(t.Context(), b.p, mine.ID), port.CodeNotFound)
	})
}

func createRule(t *testing.T, b *bots, p port.Principal, in port.RuleInput) port.Rule {
	t.Helper()

	r, err := b.app.CreateRule(t.Context(), p, in)
	if err != nil || r.ID == "" || r.Kind != in.Kind || r.Scope != in.Scope || r.Builtin {
		t.Fatalf("CreateRule(%+v) = %+v, %v", in, r, err)
	}

	return r
}
