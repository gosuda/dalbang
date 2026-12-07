package port

import (
	"encoding/json"
	"fmt"
	"time"
)

// EventID identifies one event; like every ID here it is opaque.
type EventID string

// EventKind names what happened. A reader decodes Payload by Kind and
// KindVersion together.
type EventKind string

// The kinds of Wave 1, each at version 1.
const (
	KindSetupClaimed   EventKind = "setup.claimed"
	KindAccountCreated EventKind = "account.created"
	KindSessionStarted EventKind = "session.started"
	KindSessionRevoked EventKind = "session.revoked"
	KindInviteCreated  EventKind = "invite.created"
	KindInviteAccepted EventKind = "invite.accepted"
)

// Event is one entry of the append-only event log. Storage assigns Seq on
// append, increasing in commit order, so a reader that resumes after the
// largest Seq it has seen misses no event that commits later. Payload never
// holds a secret or token material, raw or hashed.
type Event struct {
	Seq         int64
	ID          EventID
	Stream      string // what it is about, such as account/<id>
	Kind        EventKind
	KindVersion int
	Time        time.Time
	Actor       string // who caused it, in the form of Stream
	Payload     json.RawMessage
}

// EventPayload is the body of one event kind at its current version. Only
// the payload types of this package implement it.
type EventPayload interface {
	kindVersion() (EventKind, int)
}

// SetPayload stores p as e's JSON payload and sets e.Kind and e.KindVersion
// from p, so the three always agree.
func (e *Event) SetPayload(p EventPayload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode %T: %w", p, err)
	}

	e.Kind, e.KindVersion = p.kindVersion()
	e.Payload = body

	return nil
}

// SetupClaimed is the payload of setup.claimed: the admin who claimed the
// instance.
type SetupClaimed struct {
	AccountID AccountID `json:"account_id"`
}

// AccountCreated is the payload of account.created, for the admin of the
// setup claim and for each accepted invite alike.
type AccountCreated struct {
	AccountID AccountID `json:"account_id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Role      Role      `json:"role"`
}

// SessionStarted is the payload of session.started, whether a sign-in, the
// setup claim or an accepted invite started the session.
type SessionStarted struct {
	SessionID SessionID `json:"session_id"`
	AccountID AccountID `json:"account_id"`
}

// RevokeReason says why a session ended before its tokens expired.
type RevokeReason string

const (
	RevokedBySignOut      RevokeReason = "sign_out"
	RevokedByRefreshReuse RevokeReason = "refresh_reuse"
)

// SessionRevoked is the payload of session.revoked. A session whose tokens
// simply expire gets no event.
type SessionRevoked struct {
	SessionID SessionID    `json:"session_id"`
	Reason    RevokeReason `json:"reason"`
}

// InviteCreated is the payload of invite.created; the actor is the admin
// who invited.
type InviteCreated struct {
	InviteID  InviteID  `json:"invite_id"`
	Email     string    `json:"email,omitempty"`
	Role      Role      `json:"role"`
	ExpiresAt time.Time `json:"expires_at"`
}

// InviteAccepted is the payload of invite.accepted; AccountID is the account
// the invite created.
type InviteAccepted struct {
	InviteID  InviteID  `json:"invite_id"`
	AccountID AccountID `json:"account_id"`
}

func (SetupClaimed) kindVersion() (EventKind, int)   { return KindSetupClaimed, 1 }
func (AccountCreated) kindVersion() (EventKind, int) { return KindAccountCreated, 1 }
func (SessionStarted) kindVersion() (EventKind, int) { return KindSessionStarted, 1 }
func (SessionRevoked) kindVersion() (EventKind, int) { return KindSessionRevoked, 1 }
func (InviteCreated) kindVersion() (EventKind, int)  { return KindInviteCreated, 1 }
func (InviteAccepted) kindVersion() (EventKind, int) { return KindInviteAccepted, 1 }
