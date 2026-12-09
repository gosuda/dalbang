// Package approval holds the grant that lets a gated tool call run
// (Invariant 3 of the design plan). Only this package makes one, and only
// from a card's first decision, so no other code can let a gated call run.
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
}

// FromDecision returns the grant that rec, a card as storage keeps it with
// its first decision, gives the call frozen as digest: only a person's
// allow_once on a card that holds that digest makes one.
func FromDecision(rec port.ApprovalRecord, digest port.CallDigest) (Grant, error) {
	d := rec.Decision

	switch {
	case d == nil:
		return Grant{}, ErrUndecided
	case d.Verdict != port.VerdictAllowOnce || d.Source != port.DecidedByPerson:
		return Grant{}, ErrDenied
	case subtle.ConstantTimeCompare(rec.Card.Digest[:], digest[:]) != 1:
		return Grant{}, ErrDigestMismatch
	default:
		return Grant{digest: digest, valid: true}, nil
	}
}

// Needed reports whether a call of effect runs only with a grant: a gated
// call always does (Invariant 3), and so does an external one from a turn
// that read outside content, which may have planned it to carry data out
// (Invariant 5).
func Needed(effect port.EffectClass, tainted bool) bool {
	return effect == port.EffectGated || tainted && effect == port.EffectExternal
}

// Covers reports whether g lets the call frozen as digest run.
func (g Grant) Covers(digest port.CallDigest) bool {
	return g.valid && subtle.ConstantTimeCompare(g.digest[:], digest[:]) == 1
}
