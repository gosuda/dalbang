package port

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"time"
)

// EventID identifies one event; like every ID here it is opaque.
type EventID string

// EventKind names what happened. A reader decodes Payload by Kind and
// KindVersion together.
type EventKind string

// The event kinds, each at version 1 but approval.requested,
// approval.decided and usage.recorded, at version 2: cards gained their
// review, taint, vault item and rule scope, and chat cards lost their
// expiry, decisions gained always_allow, and usage gained the realtime
// conversation, in place of a task, as what spent it.
const (
	KindSetupClaimed            EventKind = "setup.claimed"
	KindAccountCreated          EventKind = "account.created"
	KindAccountEmailChanged     EventKind = "account.email_changed"
	KindAccountEmailConfirmed   EventKind = "account.email_confirmed"
	KindSessionStarted          EventKind = "session.started"
	KindSessionRevoked          EventKind = "session.revoked"
	KindInviteCreated           EventKind = "invite.created"
	KindInviteAccepted          EventKind = "invite.accepted"
	KindComputerStateChanged    EventKind = "computer.state_changed"
	KindScreenLeaseAcquired     EventKind = "screen.lease_acquired"
	KindScreenLeaseReleased     EventKind = "screen.lease_released"
	KindScreenHumanChanged      EventKind = "screen.human_changed"
	KindMessagePosted           EventKind = "message.posted"
	KindTaskStateChanged        EventKind = "task.state_changed"
	KindToolCalled              EventKind = "tool.called"
	KindToolFinished            EventKind = "tool.finished"
	KindApprovalRequested       EventKind = "approval.requested"
	KindApprovalDecided         EventKind = "approval.decided"
	KindReviewDenied            EventKind = "review.denied"
	KindUsageRecorded           EventKind = "usage.recorded"
	KindSecureFormRequested     EventKind = "secure_form.requested"
	KindSecureFormClosed        EventKind = "secure_form.closed"
	KindRoutineRunStarted       EventKind = "routine.run_started"
	KindRoutineRunFinished      EventKind = "routine.run_finished"
	KindRoutinePauseChanged     EventKind = "routine.pause_changed"
	KindMemoryProposed          EventKind = "memory.proposed"
	KindMemoryDecided           EventKind = "memory.decided"
	KindMCPElicitationRequested EventKind = "mcp.elicitation_requested"
	KindMCPElicitationClosed    EventKind = "mcp.elicitation_closed"
	KindVoiceTranscript         EventKind = "voice.transcript"
	KindChannelStateChanged     EventKind = "channel.state_changed"
	KindChannelTaskStarted      EventKind = "channel.task_started"
)

// Event is one entry of the append-only event log. Storage assigns Seq on
// append, increasing in commit order, so a reader that resumes after the
// largest Seq it has seen misses no event that commits later. Payload never
// holds a secret or token material, raw or hashed, except as a CallDigest,
// whose key keeps guesses from being tested against it.
type Event struct {
	Seq         int64
	ID          EventID
	Stream      string // what it is about, such as account/<id>
	Kind        EventKind
	KindVersion int
	Time        time.Time
	Actor       string // who caused it, in the form of Stream
	Payload     json.RawMessage
	// Team is the team an event of AuditKinds or ActionKinds concerned when
	// it was appended, empty for none, and Recorded whether that team's
	// Action Recording was on then. The telemetry export reads them rather
	// than the team as it stands, which can change before the export
	// catches up.
	Team     TeamID
	Recorded bool
}

// EventPayload is the body of one event kind at its current version. Only
// the payload types of this package implement it.
type EventPayload interface {
	kindVersion() (EventKind, int)
}

// SetPayload stores p as e's JSON payload and sets e.Kind and e.KindVersion
// from p, so the three always agree.
func (e *Event) SetPayload(p EventPayload) error {
	var body bytes.Buffer
	if err := WriteJSON(&body, p); err != nil {
		return fmt.Errorf("encode %T: %w", p, err)
	}

	e.Kind, e.KindVersion = p.kindVersion()
	e.Payload = body.Bytes()

	return nil
}

// utcTimes writes each time as RFC 3339 in UTC.
var utcTimes = jsonv2.WithMarshalers(jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, t time.Time) error {
	return enc.WriteToken(jsontext.String(t.UTC().Format(time.RFC3339Nano)))
}))

// WriteJSON writes v to w as json.Marshal encodes it, but with every time
// in UTC, as the API's times are: a time made on a host in another zone
// keeps its instant and drops the zone's offset. Event payloads and every
// answer and frame of the API are encoded with it.
func WriteJSON(w io.Writer, v any) error {
	return jsonv2.MarshalWrite(w, v, json.DefaultOptionsV1(), utcTimes)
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

// AccountEmailChanged is the payload of account.email_changed: the address
// an account has from now on, which nobody has confirmed yet.
type AccountEmailChanged struct {
	AccountID AccountID `json:"account_id"`
	Email     string    `json:"email"`
}

// AccountEmailConfirmed is the payload of account.email_confirmed: the
// address of an account whose holder opened the link the server mailed to it.
// The setup claim and an invite that names an address confirm it too, and
// log setup.claimed and invite.accepted instead.
type AccountEmailConfirmed struct {
	AccountID AccountID `json:"account_id"`
	Email     string    `json:"email"`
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
	// ReleasedOnSessionEnd: the holder's session was revoked or its refresh
	// expiry passed.
	ReleasedOnSessionEnd LeaseReleaseReason = "session_ended"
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

// MessagePosted is the payload of message.posted: a message of a bot's chat,
// from its owner (MessageUser) or from the bot (MessageAssistant). Task is
// the task the message started or joined, or the task whose answer it is.
type MessagePosted struct {
	Task TaskID      `json:"task_id"`
	From MessageRole `json:"from"`
	Text string      `json:"text"`
}

// TaskStateChanged is the payload of task.state_changed. Problem and Stopped
// are those of the new TaskStatus.
type TaskStateChanged struct {
	Task    TaskID      `json:"task_id"`
	From    TaskState   `json:"from"`
	To      TaskState   `json:"to"`
	Problem TaskProblem `json:"problem,omitempty"`
	Stopped bool        `json:"stopped,omitempty"`
}

// ToolCalled is the payload of tool.called. It names the call by its digest
// and never carries the arguments, which can hold secrets.
type ToolCalled struct {
	Task   TaskID      `json:"task_id"`
	Call   ToolCallID  `json:"call_id"`
	Tool   ToolName    `json:"tool"`
	Effect EffectClass `json:"effect"`
	Digest CallDigest  `json:"digest"`
}

// ToolFinished is the payload of tool.finished, logged once for each
// tool.called: how the call ended and the size of its result, never the
// result.
type ToolFinished struct {
	Task        TaskID         `json:"task_id"`
	Call        ToolCallID     `json:"call_id"`
	Status      ToolCallStatus `json:"status"`
	ResultBytes int64          `json:"result_bytes"`
}

// ApprovalDecided is the payload of approval.decided. Only the first one for
// a card counts. Rule is the Allow rule an always_allow saved.
type ApprovalDecided struct {
	Approval ApprovalID     `json:"approval_id"`
	Digest   CallDigest     `json:"digest"`
	Verdict  Verdict        `json:"verdict"`
	Source   DecisionSource `json:"source"`
	Rule     RuleID         `json:"rule_id,omitempty"`
}

// ReviewDenied is the payload of review.denied: Auto Review denied a call,
// which did not run and raised no card. Action and Target are what a card
// would have said of the call, and Reason is the review model's words, for
// the person only: the model that planned the call learns only that Auto
// Review stopped it, since a tainted turn may have written the reason.
type ReviewDenied struct {
	Task   TaskID     `json:"task_id"`
	Call   ToolCallID `json:"call_id"`
	Tool   ToolName   `json:"tool"`
	Digest CallDigest `json:"digest"`
	Action string     `json:"action"`
	Target string     `json:"target"`
	Reason string     `json:"reason"`
}

func (SetupClaimed) kindVersion() (EventKind, int)          { return KindSetupClaimed, 1 }
func (AccountCreated) kindVersion() (EventKind, int)        { return KindAccountCreated, 1 }
func (AccountEmailChanged) kindVersion() (EventKind, int)   { return KindAccountEmailChanged, 1 }
func (AccountEmailConfirmed) kindVersion() (EventKind, int) { return KindAccountEmailConfirmed, 1 }
func (SessionStarted) kindVersion() (EventKind, int)        { return KindSessionStarted, 1 }
func (SessionRevoked) kindVersion() (EventKind, int)        { return KindSessionRevoked, 1 }
func (InviteCreated) kindVersion() (EventKind, int)         { return KindInviteCreated, 1 }
func (InviteAccepted) kindVersion() (EventKind, int)        { return KindInviteAccepted, 1 }
func (ComputerStateChanged) kindVersion() (EventKind, int)  { return KindComputerStateChanged, 1 }
func (ScreenLeaseAcquired) kindVersion() (EventKind, int)   { return KindScreenLeaseAcquired, 1 }
func (ScreenLeaseReleased) kindVersion() (EventKind, int)   { return KindScreenLeaseReleased, 1 }
func (ScreenHumanChanged) kindVersion() (EventKind, int)    { return KindScreenHumanChanged, 1 }
func (MessagePosted) kindVersion() (EventKind, int)         { return KindMessagePosted, 1 }
func (TaskStateChanged) kindVersion() (EventKind, int)      { return KindTaskStateChanged, 1 }
func (ToolCalled) kindVersion() (EventKind, int)            { return KindToolCalled, 1 }
func (ToolFinished) kindVersion() (EventKind, int)          { return KindToolFinished, 1 }

// RoutineRunStarted is the payload of routine.run_started, logged on the
// stream of the routine's bot when a run starts its task. Trigger is empty
// for a Test.
type RoutineRunStarted struct {
	Routine RoutineID    `json:"routine_id"`
	Run     RoutineRunID `json:"run_id"`
	Trigger TriggerID    `json:"trigger_id,omitempty"`
	Test    bool         `json:"test,omitempty"`
	Task    TaskID       `json:"task_id"`
}

// RoutineRunFinished is the payload of routine.run_finished: how a run
// ended, logged once for each run, a skipped one or one that failed before
// its task included.
type RoutineRunFinished struct {
	Routine RoutineID    `json:"routine_id"`
	Run     RoutineRunID `json:"run_id"`
	Outcome RunOutcome   `json:"outcome"`
	Failure *RunFailure  `json:"failure,omitempty"`
	Skip    RunSkip      `json:"skip,omitempty"`
}

// RoutinePauseChanged is the payload of routine.pause_changed: the routine
// is paused for Paused, or runs again when Paused is empty.
type RoutinePauseChanged struct {
	Routine RoutineID  `json:"routine_id"`
	Paused  PauseCause `json:"paused_by,omitempty"`
}

// MemoryProposed is the payload of memory.proposed: an entry waits for the
// bot's owner to approve or reject it. It never carries the entry's text.
type MemoryProposed struct {
	Entry      MemoryEntryID `json:"entry_id"`
	Kind       MemoryKind    `json:"kind"`
	ProposedBy AccountID     `json:"proposed_by"`
}

// MemoryDecided is the payload of memory.decided: the owner approved
// (active) or rejected a Pending entry.
type MemoryDecided struct {
	Entry MemoryEntryID `json:"entry_id"`
	State MemoryState   `json:"state"`
}

// VoiceTranscript is the payload of voice.transcript: one line of a
// realtime conversation, said by the person (MessageUser) or spoken by the
// realtime model (MessageAssistant), with every vault value masked. Cut
// marks a line of the model's that the person interrupted: Text then holds
// only what they heard.
type VoiceTranscript struct {
	Session VoiceSessionID `json:"session_id"`
	From    MessageRole    `json:"from"`
	Text    string         `json:"text"`
	Cut     bool           `json:"cut,omitempty"`
}

// ChannelStateChanged is the payload of channel.state_changed, logged on
// the stream of the channel's bot when a check or a connection moves the
// channel to another state. Problem is that of the new state.
type ChannelStateChanged struct {
	Channel ChannelID      `json:"channel_id"`
	Kind    ChannelKind    `json:"kind"`
	State   ChannelState   `json:"state"`
	Problem ChannelProblem `json:"problem,omitempty"`
}

// ChannelTaskStarted is the payload of channel.task_started, logged on the
// stream of the channel's bot when a received message starts its task.
// From is the sender as the service names them: outside content, shown as
// such and never read as the person's words.
type ChannelTaskStarted struct {
	Channel ChannelID        `json:"channel_id"`
	Kind    ChannelKind      `json:"kind"`
	Message ChannelMessageID `json:"message_id"`
	Task    TaskID           `json:"task_id"`
	From    UntrustedText    `json:"from"`
}

func (ApprovalCard) kindVersion() (EventKind, int)            { return KindApprovalRequested, 2 }
func (ApprovalDecided) kindVersion() (EventKind, int)         { return KindApprovalDecided, 2 }
func (ReviewDenied) kindVersion() (EventKind, int)            { return KindReviewDenied, 1 }
func (UsageRecord) kindVersion() (EventKind, int)             { return KindUsageRecorded, 2 }
func (SecureFormRequest) kindVersion() (EventKind, int)       { return KindSecureFormRequested, 1 }
func (SecureFormClosure) kindVersion() (EventKind, int)       { return KindSecureFormClosed, 1 }
func (RoutineRunStarted) kindVersion() (EventKind, int)       { return KindRoutineRunStarted, 1 }
func (RoutineRunFinished) kindVersion() (EventKind, int)      { return KindRoutineRunFinished, 1 }
func (RoutinePauseChanged) kindVersion() (EventKind, int)     { return KindRoutinePauseChanged, 1 }
func (MemoryProposed) kindVersion() (EventKind, int)          { return KindMemoryProposed, 1 }
func (MemoryDecided) kindVersion() (EventKind, int)           { return KindMemoryDecided, 1 }
func (MCPElicitationRequested) kindVersion() (EventKind, int) { return KindMCPElicitationRequested, 1 }
func (MCPElicitationClosed) kindVersion() (EventKind, int)    { return KindMCPElicitationClosed, 1 }
func (VoiceTranscript) kindVersion() (EventKind, int)         { return KindVoiceTranscript, 1 }
func (ChannelStateChanged) kindVersion() (EventKind, int)     { return KindChannelStateChanged, 1 }
func (ChannelTaskStarted) kindVersion() (EventKind, int)      { return KindChannelTaskStarted, 1 }
