package port

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// MemoryEntryID identifies an entry of a bot's memory; like every ID here it
// is opaque.
type MemoryEntryID string

// MemoryKind is what an entry of a bot's memory holds.
type MemoryKind string

const (
	// MemoryPreference: how the bot's owner likes things done.
	MemoryPreference MemoryKind = "preference"
	// MemoryRule: what the bot must or must not do.
	MemoryRule MemoryKind = "rule"
	// MemoryFact: something the bot learned that stays true.
	MemoryFact MemoryKind = "fact"
	// MemoryWorkLog: what the bot did, for the tasks that come after.
	MemoryWorkLog MemoryKind = "work_log"
)

// Validate accepts the four kinds.
func (k MemoryKind) Validate() error {
	if !slices.Contains([]MemoryKind{MemoryPreference, MemoryRule, MemoryFact, MemoryWorkLog}, k) {
		return &InvalidError{Field: "kind", Reason: "must be preference, rule, fact or work_log"}
	}

	return nil
}

// MemorySourceKind says where an entry's text came from.
type MemorySourceKind string

const (
	// SourceChat: a person's message in the task.
	SourceChat MemorySourceKind = "chat"
	// SourceToolCall: the result of a tool call of the task.
	SourceToolCall MemorySourceKind = "tool_call"
)

// MemorySource is the turn an entry came from: the task, and the tool call
// whose result it came from, empty for a person's message.
type MemorySource struct {
	Kind MemorySourceKind `json:"kind"`
	Task TaskID           `json:"task_id"`
	Call ToolCallID       `json:"call_id,omitempty"`
}

// Validate accepts a chat source with no call and a tool call source with
// one, each naming its task.
func (s MemorySource) Validate() error {
	switch {
	case s.Task == "":
		return errors.New("a memory source names its task")
	case s.Kind == SourceChat && s.Call == "":
		return nil
	case s.Kind == SourceToolCall && s.Call != "":
		return nil
	default:
		return fmt.Errorf("a memory source of kind %q cannot name call %q", s.Kind, s.Call)
	}
}

// MemoryState is where an entry is in its life. An entry the bot's owner
// proposed is Active from the start. One that someone else proposed, as a
// member of a team that shares the bot, waits Pending until the owner
// approves it, making it Active, or rejects it, making it Rejected. Only an
// Active entry goes into a turn's context. CheckMemoryDecision gives the
// moves.
type MemoryState string

const (
	MemoryPending  MemoryState = "pending"
	MemoryActive   MemoryState = "active"
	MemoryRejected MemoryState = "rejected"
)

// InitialMemoryState returns the state of an entry that proposer proposed for
// a bot that owner owns: Active for the owner's own, Pending for anyone
// else's.
func InitialMemoryState(owner, proposer AccountID) MemoryState {
	if owner == proposer {
		return MemoryActive
	}

	return MemoryPending
}

// CheckMemoryDecision reports whether an entry in state from may take the
// owner's decision to. Only a Pending entry is decided, once, to Active or
// Rejected; a decision on any other fails with ErrConflict.
func CheckMemoryDecision(from, to MemoryState) error {
	switch {
	case to != MemoryActive && to != MemoryRejected:
		return &InvalidError{Field: "decision", Reason: "must be approve or reject"}
	case from != MemoryPending:
		return fmt.Errorf("the memory entry is %s, not pending: %w", from, ErrConflict)
	default:
		return nil
	}
}

// MemoryEntry is one entry of a bot's memory, read into the context of each
// of the bot's turns while it is Active.
type MemoryEntry struct {
	ID     MemoryEntryID
	Bot    BotID
	Kind   MemoryKind
	Text   string
	Source MemorySource
	// ProposedBy is the account whose message the proposing turn served.
	ProposedBy AccountID
	State      MemoryState
	// Untrusted marks an entry a tainted turn wrote, whose text may come
	// from outside content (Invariant 5). Reading it into a turn's context
	// taints that turn. The owner's edit clears it: the text is then the
	// owner's.
	Untrusted bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// MemoryInput is what a memory tool or the owner's edit sets of an entry.
type MemoryInput struct {
	Kind MemoryKind
	Text string
}

// The entries of a bot go into every turn's context, so the caps bound what
// memory costs each turn: MaxMemoryEntries Pending and Active entries of
// maxMemoryRunes each.
const (
	MaxMemoryEntries = 200
	maxMemoryRunes   = 1000
)

// Validate reports every invalid field; Classify shows the first.
func (in MemoryInput) Validate() error {
	return errors.Join(in.Kind.Validate(), required("text", in.Text), checkText("text", in.Text, maxMemoryRunes))
}

// MemoryDecision is the owner's decision on a Pending entry.
type MemoryDecision struct {
	// State is MemoryActive to approve and MemoryRejected to reject.
	State MemoryState
	At    time.Time
}

// MemoryStore keeps the entries of bots' memories. Each names a stored bot,
// and CreateMemoryEntry refuses an entry of a missing bot, one whose fields
// fail MemoryInput.Validate or MemorySource.Validate, or one whose state is
// not InitialMemoryState of its bot's owner and proposer, with a storage
// failure.
type MemoryStore interface {
	// CreateMemoryEntry stores e. It fails with ErrConflict when e.ID is
	// taken.
	CreateMemoryEntry(ctx context.Context, e MemoryEntry) error

	MemoryEntry(ctx context.Context, id MemoryEntryID) (MemoryEntry, error)

	// MemoryEntries returns bot's entries in every state, oldest first: by
	// CreatedAt, then by ID's byte order. A bot with none, stored or not,
	// has an empty list.
	MemoryEntries(ctx context.Context, bot BotID) ([]MemoryEntry, error)

	// UpdateMemoryEntry replaces the kind, text, Untrusted mark and
	// UpdatedAt of the stored entry e.ID with e's, and refuses fields that
	// fail MemoryInput.Validate with a storage failure. Its bot, source,
	// proposer, state and CreatedAt stay as created, whatever e holds.
	UpdateMemoryEntry(ctx context.Context, e MemoryEntry) error

	// DeleteMemoryEntry deletes entry id.
	DeleteMemoryEntry(ctx context.Context, id MemoryEntryID) error
}

// MemoryDecisionStore keeps the owner's first decision on each Pending
// entry.
type MemoryDecisionStore interface {
	// DecideMemoryEntry records d on entry id, making d.State its state and
	// d.At its UpdatedAt. It fails as CheckMemoryDecision does: with
	// ErrConflict when the entry is not Pending, which keeps the first
	// decision, and with a storage failure for a state that is no decision.
	DecideMemoryEntry(ctx context.Context, id MemoryEntryID, d MemoryDecision) error
}

// Memory is how a bot's owner manages its memory. A bot or entry that is not
// p's fails as an unknown one does, with ErrNotFound. A bot's own memory
// tools write entries; these use cases only read, edit, decide and delete
// them.
type Memory interface {
	// ListMemory returns the entries of p's bot in every state, oldest
	// first.
	ListMemory(ctx context.Context, p Principal, bot BotID) ([]MemoryEntry, error)

	// EditMemoryEntry replaces the kind and text of p's entry with in's and
	// clears its Untrusted mark. An entry of an archived bot fails with
	// ErrConflict.
	EditMemoryEntry(ctx context.Context, p Principal, id MemoryEntryID, in MemoryInput) (MemoryEntry, error)

	// DecideMemoryEntry approves or rejects p's Pending entry and logs
	// memory.decided. A decided entry fails with ErrConflict.
	DecideMemoryEntry(ctx context.Context, p Principal, id MemoryEntryID, approve bool) (MemoryEntry, error)

	// DeleteMemoryEntry deletes p's entry.
	DeleteMemoryEntry(ctx context.Context, p Principal, id MemoryEntryID) error
}
