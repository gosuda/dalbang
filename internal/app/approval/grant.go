// Package approval decides which tool calls may run (Invariant 3 of the
// design plan): it holds dalbang's built-in rules, the decision table and
// the grant every call needs to run. Only this package makes a grant: from
// the table's Run, which it never rules for a gated call, or from a person's
// allow as a card's first decision. So no other code lets a call run, and a
// gated call runs only on a person's allow.
package approval

import (
	"crypto/subtle"
	"errors"

	"gosuda.org/dalbang/internal/port"
)

var (
	// ErrUndecided refuses a grant for a card nobody has decided.
	ErrUndecided = errors.New("the card is not decided")
	// ErrDenied refuses a grant for a card that was denied, lapsed or
	// stopped.
	ErrDenied = errors.New("the call was not allowed")
	// ErrDigestMismatch refuses a grant for a call other than the one the
	// card froze.
	ErrDigestMismatch = errors.New("the card was raised for another call")
)

// Grant lets one frozen call run. The zero Grant covers no call.
type Grant struct {
	digest port.CallDigest
	valid  bool
	person bool
}

// FromDecision returns the grant that rec, a card as storage keeps it with
// its first decision, gives the call frozen as digest: only a person's
// allow_once or always_allow on a card that holds that digest makes one.
func FromDecision(rec port.ApprovalRecord, digest port.CallDigest) (Grant, error) {
	d := rec.Decision

	switch {
	case d == nil:
		return Grant{}, ErrUndecided
	case !d.Verdict.Allows() || d.Source != port.DecidedByPerson:
		return Grant{}, ErrDenied
	case subtle.ConstantTimeCompare(rec.Card.Digest[:], digest[:]) != 1:
		return Grant{}, ErrDigestMismatch
	default:
		return Grant{digest: digest, valid: true, person: true}, nil
	}
}

// ByPerson reports whether g is a person's allow on a card, which came
// after the call waited, rather than the decision table's Run. A call that
// acts on the screen checks the screen is still the one it was planned on
// before it runs on such a grant (Invariant 3).
func (g Grant) ByPerson() bool { return g.person }

// Covers reports whether g lets the call frozen as digest run.
func (g Grant) Covers(digest port.CallDigest) bool {
	return g.valid && subtle.ConstantTimeCompare(g.digest[:], digest[:]) == 1
}
