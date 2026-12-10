package port

import (
	"context"
	"time"
)

// ApprovalID identifies an approval card; like every ID here it is opaque.
type ApprovalID string

// ApprovalCard asks a bot's owner to allow one call of a tool, and is the
// payload of approval.requested.
//
// No gated call runs without a matching grant (Invariant 3 of the plan).
// Before a call that needs a decision runs, the agent loop freezes it,
// raises a card for it and waits. The call runs only after an allow on that
// card, and only with the arguments whose CallDigest the card holds: a call
// whose digest differs, such as one the model planned again, needs a card of
// its own. The first decision in the event log wins, so a later one, from
// another device or after the card lapsed, changes nothing. What lets the
// call run is a grant made from that first decision, and it carries the
// card's Digest.
type ApprovalCard struct {
	ID     ApprovalID `json:"approval_id"`
	Task   TaskID     `json:"task_id"`
	Call   ToolCallID `json:"call_id"`
	Tool   ToolName   `json:"tool"`
	Digest CallDigest `json:"digest"`
	// Action says what the call does, in words for a person.
	Action string `json:"action"`
	// Target says where it acts, in words for a person: a domain, a
	// recipient, or a file with its diff.
	Target string `json:"target"`
	// VaultItem names the vault item the call would use, by name, and is
	// empty for a call that uses none. The item's values never appear.
	VaultItem VaultItemName `json:"vault_item,omitempty"`
	// Review is Auto Review's verdict on the call, nil when it did not run.
	Review *AutoReview `json:"review,omitempty"`
	// Taint says why the turn that planned the call is tainted, naming the
	// outside content it read (Invariant 5); empty for a turn that read none.
	Taint string `json:"taint,omitempty"`
	// Scope is the Allow rule an always_allow would save, for the person to
	// edit before deciding. It is nil when the card offers no always_allow,
	// as when an Ask-first rule raised it, since an Allow rule could not
	// change what that rule decides.
	Scope *RuleScope `json:"scope,omitempty"`
	// ExpiresAt ends the time left to decide a card: BackgroundCardLifetime
	// after it was raised by background work, MaxChatCardAge after it was
	// raised by a chat request (TaskOrigin.CardExpiry). A card that lapses
	// undecided denies its call. A card stored before chat cards lapsed has
	// the zero ExpiresAt, which never lapses.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// LapsedAt reports whether c, undecided, has lapsed at t.
func (c ApprovalCard) LapsedAt(t time.Time) bool {
	return !c.ExpiresAt.IsZero() && !t.Before(c.ExpiresAt)
}

// Verdict is a decision on an approval card.
type Verdict string

const (
	// VerdictAllowOnce lets the card's one call run.
	VerdictAllowOnce Verdict = "allow_once"
	// VerdictAlwaysAllow lets the card's one call run and saves an Allow
	// rule of the scope the decision carries, for the calls like it.
	VerdictAlwaysAllow Verdict = "always_allow"
	VerdictDeny        Verdict = "deny"
)

// Allows reports whether v lets the card's call run.
func (v Verdict) Allows() bool {
	return v == VerdictAllowOnce || v == VerdictAlwaysAllow
}

// ApprovalDecision is a person's answer to a card. Scope is the rule an
// always_allow saves, as the person edited the card's Scope, and nil for
// every other verdict.
type ApprovalDecision struct {
	Verdict Verdict
	Scope   *RuleScope
}

// Validate rejects an unknown verdict, an always_allow without a valid
// scope and a scope on any other verdict.
func (d ApprovalDecision) Validate() error {
	switch {
	case d.Verdict != VerdictAllowOnce && d.Verdict != VerdictAlwaysAllow && d.Verdict != VerdictDeny:
		return &InvalidError{Field: "verdict", Reason: "must be allow_once, always_allow or deny"}
	case d.Verdict == VerdictAlwaysAllow && d.Scope == nil:
		return &InvalidError{Field: "scope", Reason: "must be given with always_allow"}
	case d.Verdict == VerdictAlwaysAllow:
		return d.Scope.Validate()
	case d.Scope != nil:
		return &InvalidError{Field: "scope", Reason: "only always_allow carries a scope"}
	default:
		return nil
	}
}

// DecisionSource says what decided a card.
type DecisionSource string

const (
	// DecidedByPerson: the bot's owner decided on a client.
	DecidedByPerson DecisionSource = "person"
	// DecidedOnExpiry: the card lapsed, which denies the call.
	DecidedOnExpiry DecisionSource = "expiry"
	// DecidedByStop: the task was stopped while it waited, which denies the
	// call.
	DecidedByStop DecisionSource = "stop"
	// DecidedOnAbandon: the call can no longer run, since the server stopped
	// or the task failed while the card waited, which denies the call.
	DecidedOnAbandon DecisionSource = "abandoned"
)

// Rules is how a person reads and edits the rules that decide which of
// their bots' calls ask first. Every account has dalbang's built-in rules,
// which no one changes, and up to MaxRulesPerKind rules of its own of each
// kind. A rule that is not p's fails as an unknown one does, with
// ErrNotFound.
type Rules interface {
	// ListRules returns the rules that decide p's calls: the built-in rules
	// first, in their fixed order, then p's own, oldest first.
	ListRules(ctx context.Context, p Principal) ([]Rule, error)

	// CreateRule adds a rule of p's. An account that keeps MaxRulesPerKind
	// rules of in.Kind fails with ErrConflict.
	CreateRule(ctx context.Context, p Principal, in RuleInput) (Rule, error)

	// UpdateRule replaces the kind and scope of p's rule id. A built-in rule
	// fails with ErrForbidden, and a move into a kind that is full with
	// ErrConflict.
	UpdateRule(ctx context.Context, p Principal, id RuleID, in RuleInput) (Rule, error)

	// DeleteRule deletes p's rule id. A built-in rule fails with
	// ErrForbidden.
	DeleteRule(ctx context.Context, p Principal, id RuleID) error
}
