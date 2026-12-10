package port

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// AttentionID identifies one attention: one thing a person is asked to
// notice, escalated until someone acknowledges it or it resolves.
type AttentionID string

// AttentionKind is what an attention is about. Each kind is a row of the
// client state table whose Notification column notifies, and a bot's.
// A failed computer is the account's, not a bot's, so it notifies the
// clients that are connected and is not escalated.
type AttentionKind string

const (
	// Rows 5, 8, 27 and 25: a person must act before the bot goes on.
	AttentionApproval    AttentionKind = "approval"
	AttentionSecureForm  AttentionKind = "secure_form"
	AttentionMCPQuestion AttentionKind = "mcp_question"
	AttentionMemoryEntry AttentionKind = "memory_entry"
	// Rows 11 and 13 to 16, 22, 23 and 20: something to know.
	AttentionTaskFailed    AttentionKind = "task_failed"
	AttentionRoutinePaused AttentionKind = "routine_paused"
	AttentionRoutineFailed AttentionKind = "routine_failed"
	AttentionMessage       AttentionKind = "message"
)

// AttentionStage is the rung of the escalation ladder an attention has
// reached.
type AttentionStage string

const (
	// StageNotified: raised; every connected client of the account
	// notifies on the device, from the event that raised it.
	StageNotified AttentionStage = "notified"
	// StagePushed: sent by Web Push to every live subscription of the
	// account.
	StagePushed AttentionStage = "pushed"
	// StageEmailed: emailed to the account's own address. A server without a
	// relay takes the rung and sends nothing, as it does for any rung; an
	// account whose address is unconfirmed (Account.EmailConfirmed) never
	// reaches it, since its ladder stops at the push.
	StageEmailed AttentionStage = "emailed"
)

// Ladder returns k's rungs in order, nil for an unknown kind. A kind that
// waits on a person climbs to email, since the bot stands still until the
// person acts; the others stop at Web Push, since email for every finished
// or failed task would train people to ignore it.
func (k AttentionKind) Ladder() []AttentionStage {
	switch k {
	case AttentionApproval, AttentionSecureForm, AttentionMCPQuestion, AttentionMemoryEntry:
		return []AttentionStage{StageNotified, StagePushed, StageEmailed}
	case AttentionTaskFailed, AttentionRoutinePaused, AttentionRoutineFailed, AttentionMessage:
		return []AttentionStage{StageNotified, StagePushed}
	default:
		return nil
	}
}

// NextStage returns the rung after s on k's ladder, and false when s is the
// last rung or not on the ladder.
func NextStage(k AttentionKind, s AttentionStage) (AttentionStage, bool) {
	ladder := k.Ladder()
	i := slices.Index(ladder, s)
	if i < 0 || i == len(ladder)-1 {
		return "", false
	}

	return ladder[i+1], true
}

// AttentionOutcome is how an attention ended. The first end wins, so an
// acknowledgement and a resolution racing each other end it once.
type AttentionOutcome string

const (
	// AttentionAcknowledged: a person saw it on some device. An
	// acknowledgement decides nothing: a card stays waiting for its Allow
	// or Deny (Invariant 3), and only its escalation stops.
	AttentionAcknowledged AttentionOutcome = "acknowledged"
	// AttentionResolved: what it was about ended, as a card that was
	// decided or lapsed, a form that closed, or a newer message.
	AttentionResolved AttentionOutcome = "resolved"
)

// AttentionEnd is how and when an attention ended. By is the session that
// acknowledged it, and empty for a resolution.
type AttentionEnd struct {
	Outcome AttentionOutcome
	At      time.Time
	By      SessionID
}

// Check reports an unknown outcome, and a session named for a resolution or
// missing for an acknowledgement.
func (e AttentionEnd) Check() error {
	switch {
	case e.Outcome != AttentionAcknowledged && e.Outcome != AttentionResolved:
		return fmt.Errorf("unknown attention outcome %q", e.Outcome)
	case (e.Outcome == AttentionAcknowledged) != (e.By != ""):
		return errors.New("an acknowledgement names its session, and a resolution none")
	default:
		return nil
	}
}

// Attention is one thing a person is asked to notice, and how far its
// escalation went.
type Attention struct {
	ID   AttentionID
	Bot  BotID
	Kind AttentionKind
	// Subject is the ID of what it is about: the approval card, Secure Form,
	// MCP question or memory entry; the task that failed or answered; the
	// routine paused; the routine run that failed.
	Subject string
	// Title is the state table's Notification words for the row, cut to
	// fit. Body is what the person needs to judge it without opening the
	// app, cut to fit, and may be empty: a card's target, a failure's fix,
	// the rest of a message's first paragraph. Both are scrubbed of the
	// owner's vault values before they are stored, and a push and an email
	// carry them as they are.
	Title string
	Body  string
	Stage AttentionStage
	// RaisedAt is when it was raised, which every rung's delay counts from.
	RaisedAt time.Time
	// LapsesAt is when what it is about lapses by itself, as an MCP server's
	// question does with its call, and zero when nothing makes it lapse.
	// Every rung comes due before it (EscalationOptions.NextAt).
	LapsesAt time.Time
	// NextAt is when the next rung is due, and zero on the last rung. It is
	// zero on the push too when the email rung would follow and the account's
	// address is unconfirmed (Account.EmailConfirmed): that ladder stops at
	// the push.
	NextAt time.Time
	// End is nil while it is open.
	End *AttentionEnd
}

// The bounds keep every attention that passes Check inside one push:
// JSON escapes a rune to at most 6 bytes, so the words take at most 3120
// of MaxPushPayload's 3993, and the IDs and the rest of AttentionPush 330.
const (
	MaxAttentionTitleRunes = 120
	MaxAttentionBodyRunes  = 400
	maxAttentionIDBytes    = 64
)

// Check reports whether a's fields agree: a known kind, a stage on its
// ladder, a NextAt exactly when a rung follows, though the email rung may
// follow without one, a one-line title and a bounded body, and a valid end.
func (a Attention) Check() error {
	next, more := NextStage(a.Kind, a.Stage)
	skipsEmail := more && next == StageEmailed && a.NextAt.IsZero()

	switch {
	case slices.ContainsFunc([]string{string(a.ID), string(a.Bot), a.Subject}, outOfIDBounds):
		return fmt.Errorf("an attention names its ID, bot and subject, each in 1 to %d bytes", maxAttentionIDBytes)
	case !slices.Contains(a.Kind.Ladder(), a.Stage):
		return fmt.Errorf("stage %q is not on the ladder of attention kind %q", a.Stage, a.Kind)
	case more == a.NextAt.IsZero() && !skipsEmail:
		return errors.New("an attention has a next rung's time exactly when a rung follows, unless the email rung is the one that follows")
	case a.End != nil:
		return errors.Join(a.checkWords(), a.End.Check())
	default:
		return a.checkWords()
	}
}

func outOfIDBounds(id string) bool {
	return id == "" || len(id) > maxAttentionIDBytes
}

// checkWords reports a title that is not one line of bounded text, or a
// body that is not bounded text.
func (a Attention) checkWords() error {
	if strings.TrimSpace(a.Title) == "" || strings.ContainsAny(a.Title, "\n\t") || checkText("title", a.Title, MaxAttentionTitleRunes) != nil {
		return fmt.Errorf("an attention's title is one line of at most %d characters", MaxAttentionTitleRunes)
	}

	if checkText("body", a.Body, MaxAttentionBodyRunes) != nil {
		return fmt.Errorf("an attention's body is text of at most %d characters", MaxAttentionBodyRunes)
	}

	return nil
}

// EscalationOptions are the delays of the ladder's rungs, counted from the
// raise, that the composition root gives the app. A zero field takes its
// default.
type EscalationOptions struct {
	PushAfter  time.Duration
	EmailAfter time.Duration
}

const (
	// A person at a connected device answers its notification within a
	// minute or is away from it; a phone in a pocket is the next place.
	defaultPushAfter = time.Minute
	// A card a background task raised lapses after 30 minutes, so the email
	// leaves 20 of them to act.
	defaultEmailAfter = 10 * time.Minute
)

// Resolve fills in the defaults and refuses a delay that is not positive or
// an email that would not come after the push.
func (o EscalationOptions) Resolve() (EscalationOptions, error) {
	if o.PushAfter == 0 {
		o.PushAfter = defaultPushAfter
	}

	if o.EmailAfter == 0 {
		o.EmailAfter = defaultEmailAfter
	}

	if err := errors.Join(positive("push_after", o.PushAfter), positive("email_after", o.EmailAfter)); err != nil {
		return EscalationOptions{}, err
	}

	if o.EmailAfter <= o.PushAfter {
		return EscalationOptions{}, &InvalidError{Field: "email_after", Reason: "must be later than push_after"}
	}

	return o, nil
}

// NextAt returns when the rung after s on k's ladder is due for an
// attention raised at raised that lapses at lapses, or never when lapses is
// zero, and the zero time when no rung follows. A rung is due after its
// delay, or after its share of the time the attention has when that comes
// sooner: a third of it for the push and two thirds for the email, so the
// last third is left to act on the email. An attention whose time is gone
// takes each rung at once.
func (o EscalationOptions) NextAt(k AttentionKind, s AttentionStage, raised, lapses time.Time) time.Time {
	next, ok := NextStage(k, s)
	if !ok {
		return time.Time{}
	}

	delay, thirds := o.EmailAfter, 2
	if next == StagePushed {
		delay, thirds = o.PushAfter, 1
	}

	if !lapses.IsZero() {
		delay = min(delay, max(lapses.Sub(raised), 0)/3*time.Duration(thirds))
	}

	return raised.Add(delay)
}

// AttentionStore keeps attentions. Each names a stored bot, and
// CreateAttention refuses one of a missing bot, one that fails Check, or one
// that has ended, with a storage failure.
type AttentionStore interface {
	// CreateAttention stores a, open. It fails with ErrConflict when a.ID is
	// taken.
	CreateAttention(ctx context.Context, a Attention) error

	Attention(ctx context.Context, id AttentionID) (Attention, error)

	// DueAttentions returns up to limit open attentions whose next rung is
	// due at or before at, by NextAt, then by ID's byte order, so a
	// starting server resumes every escalation a stop interrupted.
	DueAttentions(ctx context.Context, at time.Time, limit int) ([]Attention, error)

	// OpenAttentions returns bot's open attentions by RaisedAt, then by
	// ID's byte order. A bot with none, stored or not, has an empty list.
	OpenAttentions(ctx context.Context, bot BotID) ([]Attention, error)

	// DropAttentions removes bot's attentions that have ended and were
	// raised before before, and returns how many it removed. Only a
	// retention sweep calls it: the title and body of an attention repeat
	// words of the bot's answers and cards, so the sweep that drops those
	// messages drops them too. An attention still open stays however old,
	// since its escalation reads it, and so does every other bot's.
	DropAttentions(ctx context.Context, bot BotID, before time.Time) (int, error)
}

// EscalationStore moves stored attentions along their ladder. Storage holds
// the ladder: each rung is taken once and the first end wins, so two
// schedulers, or a scheduler and a person, cannot both act on one rung.
type EscalationStore interface {
	// EscalateAttention moves open attention id to the rung to, due next at
	// next. It fails with ErrConflict when the attention has ended or to is
	// not the rung after its stage, so a rung is taken at most once; and
	// with a storage failure when the result would fail Check.
	EscalateAttention(ctx context.Context, id AttentionID, to AttentionStage, next time.Time) error

	// EndAttention records end as how attention id ended. It fails with
	// ErrConflict when it ended before, keeping that end, and with a
	// storage failure when end fails Check.
	EndAttention(ctx context.Context, id AttentionID, end AttentionEnd) error
}

// Attentions is how a device acknowledges what it showed.
type Attentions interface {
	// AcknowledgeAttention ends attention id of a bot of p's as
	// acknowledged by p's session, which stops its escalation and logs
	// attention.ended, so the other devices dismiss its notification. An
	// attention that ended already succeeds and changes nothing, since two
	// devices may acknowledge at once. One that is not of p's bots fails
	// with ErrNotFound.
	AcknowledgeAttention(ctx context.Context, p Principal, id AttentionID) error
}

// The event kinds of attentions, each at version 1, in the stream of the
// attention's bot.
const (
	KindAttentionRaised    EventKind = "attention.raised"
	KindAttentionEscalated EventKind = "attention.escalated"
	KindAttentionEnded     EventKind = "attention.ended"
)

// AttentionRaised is the payload of attention.raised.
type AttentionRaised struct {
	Attention AttentionID   `json:"attention_id"`
	Kind      AttentionKind `json:"kind"`
	Subject   string        `json:"subject_id"`
	Title     string        `json:"title"`
	Body      string        `json:"body"`
}

func (AttentionRaised) kindVersion() (EventKind, int) { return KindAttentionRaised, 1 }

// AttentionEscalated is the payload of attention.escalated: the rung that
// was taken. It is logged before the push or email goes out, so a crash
// between the two loses that one send rather than repeating it.
type AttentionEscalated struct {
	Attention AttentionID    `json:"attention_id"`
	Stage     AttentionStage `json:"stage"`
}

func (AttentionEscalated) kindVersion() (EventKind, int) { return KindAttentionEscalated, 1 }

// AttentionEnded is the payload of attention.ended, on which every device
// dismisses the notification it showed. Which session acknowledged stays in
// storage: a device knows its own acknowledgements.
type AttentionEnded struct {
	Attention AttentionID      `json:"attention_id"`
	Subject   string           `json:"subject_id"`
	Outcome   AttentionOutcome `json:"outcome"`
}

func (AttentionEnded) kindVersion() (EventKind, int) { return KindAttentionEnded, 1 }

// Push returns the plaintext of a's pushes.
func (a Attention) Push() AttentionPush {
	return AttentionPush{Attention: a.ID, Bot: a.Bot, Kind: a.Kind, Subject: a.Subject, Title: a.Title, Body: a.Body}
}

// AttentionPush is the JSON plaintext of every Web Push, which the web
// app's service worker shows as a notification and which opens the bot's
// chat when tapped. It carries no action that decides anything: Allow
// takes a tap on the card in the app (Invariant 3).
type AttentionPush struct {
	Attention AttentionID   `json:"attention_id"`
	Bot       BotID         `json:"bot_id"`
	Kind      AttentionKind `json:"kind"`
	Subject   string        `json:"subject_id"`
	Title     string        `json:"title"`
	Body      string        `json:"body"`
}
