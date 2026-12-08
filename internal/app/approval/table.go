package approval

import "gosuda.org/dalbang/internal/port"

// Outcome is what the decision table rules for one call.
type Outcome uint8

const (
	// Run: the call runs now, with the grant its ruling holds.
	Run Outcome = iota + 1
	// Ask: the call waits on a card for its owner's decision.
	Ask
	// Deny: the call does not run, and no card is raised.
	Deny
)

// Call is what the decision table knows of one frozen call.
type Call struct {
	Digest port.CallDigest
	Effect port.EffectClass
	// Match is the kind of the rule that decides the call, as
	// port.MatchRules gives it over Builtin and the account's own rules, and
	// empty when no rule covers it.
	Match port.RuleKind
	// Tainted reports whether the turn that planned the call read outside
	// content (Invariant 5).
	Tainted bool
}

// Reviewed reports whether Auto Review's verdict can change the ruling on
// c. It cannot for a call that an Ask-first rule or its gated effect sends
// to a card whatever Auto Review says, so such a call is not reviewed.
func (c Call) Reviewed() bool {
	return c.Match != port.RuleAskFirst && c.Effect != port.EffectGated
}

// Ruling is the decision table's answer for one call.
type Ruling struct {
	Outcome Outcome
	// Offer marks an Ask whose card offers always_allow: an Allow rule
	// covering the call would have let it run.
	Offer bool
	// Grant lets the call run. Only a Run holds one.
	Grant Grant
}

// Rule is the decision table: what c's owner has decided ahead of time,
// through rules, and what Auto Review said of it, as review, nil when Auto
// Review did not run or gave no valid verdict.
//
//   - An Ask-first rule or a gated effect asks, whatever Auto Review says;
//     a gated call therefore runs only on a person's allow (Invariant 3).
//   - A call without a valid verdict asks, so a review that fails never
//     lets a call run.
//   - Auto Review's deny denies, even a call an Allow rule covers.
//   - A tainted turn never runs an external call without a card.
//   - Otherwise an Allow rule runs the call, and so does Auto Review's
//     allow; with neither, it asks.
func Rule(c Call, review *port.AutoReview) Ruling {
	switch outcome := rule(c, review); {
	case outcome == Run:
		return Ruling{Outcome: Run, Grant: Grant{digest: c.Digest, valid: true}}
	case outcome == Ask && c.Match == "":
		allowed := c
		allowed.Match = port.RuleAllow

		return Ruling{Outcome: Ask, Offer: rule(allowed, review) == Run}
	default:
		return Ruling{Outcome: outcome}
	}
}

func rule(c Call, review *port.AutoReview) Outcome {
	switch {
	case !c.Reviewed() || review == nil || review.Validate() != nil:
		return Ask
	case review.Verdict == port.ReviewDeny:
		return Deny
	case c.Tainted && c.Effect == port.EffectExternal:
		return Ask
	case c.Match == port.RuleAllow || review.Verdict == port.ReviewAllow:
		return Run
	default:
		return Ask
	}
}
