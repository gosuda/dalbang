package port

import "time"

// ApprovalID identifies an approval card; like every ID here it is opaque.
type ApprovalID string

// ApprovalCard asks a bot's owner to allow one call of a gated tool, and is
// the payload of approval.requested.
//
// No gated call runs without a matching grant (Invariant 3 of the plan).
// Before a call of a gated tool runs, the agent loop freezes it, raises a
// card for it and waits. The call runs only after a VerdictAllowOnce for
// that card, and only with the arguments whose CallDigest the card holds: a
// call whose digest differs, such as one the model planned again, needs a
// card of its own. The first decision in the event log wins, so a later
// one, from another device or after the card lapsed, changes nothing. What
// lets the call run is a grant made from that first decision, and it carries
// the card's Digest.
type ApprovalCard struct {
	ID     ApprovalID `json:"approval_id"`
	Task   TaskID     `json:"task_id"`
	Call   ToolCallID `json:"call_id"`
	Tool   ToolName   `json:"tool"`
	Digest CallDigest `json:"digest"`
	// Action says what the call does, in words for a person.
	Action string `json:"action"`
	// Target says where it acts: a domain, a recipient or a file.
	Target string `json:"target"`
	// ExpiresAt ends the time left to decide. A card that lapses undecided
	// denies its call.
	ExpiresAt time.Time `json:"expires_at"`
}

// Verdict is a decision on an approval card.
type Verdict string

const (
	// VerdictAllowOnce lets the card's one call run.
	VerdictAllowOnce Verdict = "allow_once"
	VerdictDeny      Verdict = "deny"
)

// ApprovalDecision is a person's answer to a card. It is a struct rather
// than a bare Verdict so that what a broader allow covers can join it
// without changing DecideApproval.
type ApprovalDecision struct {
	Verdict Verdict
}

// Validate rejects every verdict but allow_once and deny.
func (d ApprovalDecision) Validate() error {
	switch d.Verdict {
	case VerdictAllowOnce, VerdictDeny:
		return nil
	default:
		return &InvalidError{Field: "verdict", Reason: "must be allow_once or deny"}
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
