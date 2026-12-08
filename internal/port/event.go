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

// The event kinds, each at version 1.
const (
	KindSetupClaimed         EventKind = "setup.claimed"
	KindAccountCreated       EventKind = "account.created"
	KindSessionStarted       EventKind = "session.started"
	KindSessionRevoked       EventKind = "session.revoked"
	KindInviteCreated        EventKind = "invite.created"
	KindInviteAccepted       EventKind = "invite.accepted"
	KindComputerStateChanged EventKind = "computer.state_changed"
	KindScreenLeaseAcquired  EventKind = "screen.lease_acquired"
	KindScreenLeaseReleased  EventKind = "screen.lease_released"
	KindScreenHumanChanged   EventKind = "screen.human_changed"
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

// ComputerStateChanged is the payload of computer.state_changed. Detail and
// Failure are those of the new ComputerStatus, so a reader of the log knows
// what a client of ComputerStatus knows.
type ComputerStateChanged struct {
	From    ComputerState    `json:"from"`
	To      ComputerState    `json:"to"`
	Cause   StateChangeCause `json:"cause"`
	Detail  StatusDetail     `json:"detail,omitempty"`
	Failure *ComputerFailure `json:"failure,omitempty"`
}

// ScreenLeaseAcquired is the payload of screen.lease_acquired. Holder names
// the new holder the way Event.Actor names who caused an event, such as
// session/<id> for a person's client; the agent's name takes the same form.
type ScreenLeaseAcquired struct {
	Holder string `json:"holder"`
}

// LeaseReleaseReason says why a screen lease ended.
type LeaseReleaseReason string

const (
	ReleasedByHolder   LeaseReleaseReason = "released"
	ReleasedOnExpiry   LeaseReleaseReason = "expired"
	ReleasedByTakeover LeaseReleaseReason = "taken_over"
)

// ScreenLeaseReleased is the payload of screen.lease_released; Holder is the
// one whose lease ended, named as in ScreenLeaseAcquired.
type ScreenLeaseReleased struct {
	Holder string             `json:"holder"`
	Reason LeaseReleaseReason `json:"reason"`
}

// ScreenHumanChanged is the payload of screen.human_changed: a person
// controlled the screen until now, so what the agent last saw may be stale.
// Holder is the person whose lease ended last.
type ScreenHumanChanged struct {
	Holder string `json:"holder"`
}

func (SetupClaimed) kindVersion() (EventKind, int)         { return KindSetupClaimed, 1 }
func (AccountCreated) kindVersion() (EventKind, int)       { return KindAccountCreated, 1 }
func (SessionStarted) kindVersion() (EventKind, int)       { return KindSessionStarted, 1 }
func (SessionRevoked) kindVersion() (EventKind, int)       { return KindSessionRevoked, 1 }
func (InviteCreated) kindVersion() (EventKind, int)        { return KindInviteCreated, 1 }
func (InviteAccepted) kindVersion() (EventKind, int)       { return KindInviteAccepted, 1 }
func (ComputerStateChanged) kindVersion() (EventKind, int) { return KindComputerStateChanged, 1 }
func (ScreenLeaseAcquired) kindVersion() (EventKind, int)  { return KindScreenLeaseAcquired, 1 }
func (ScreenLeaseReleased) kindVersion() (EventKind, int)  { return KindScreenLeaseReleased, 1 }
func (ScreenHumanChanged) kindVersion() (EventKind, int)   { return KindScreenHumanChanged, 1 }
