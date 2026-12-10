package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// errNoEntry refuses a memory tool call on an entry the bot's turns do not
// read: one of another bot, one that does not exist, or one that is not
// active.
var errNoEntry = errors.New("your memory has no active entry with that id")

// memoryTools are the tools a bot changes its own memory with. Each call
// writes what every later turn of the bot reads, so a tainted turn's call
// asks first (approval.Call.WritesMemory), and its tool.called and
// tool.finished events show the change in the chat.
var memoryTools = []tool{rememberTool, updateMemoryTool, forgetTool}

var rememberTool = typedTool[rememberArgs]{
	Name: "remember",
	Description: "Save an entry to your memory, which every later turn of yours reads: a preference of the person, " +
		"a rule you must follow, a fact that stays true, or a work_log of what you did for the tasks after. " +
		"Name in from_call the tool call whose result the text comes from; leave it out for the person's own words.",
	Effect: port.EffectWrite,
	run:    remember,
	describe: func(a rememberArgs) (string, string) {
		return "Save to the bot's memory", string(a.Kind) + ": " + a.Text
	},
	writesMemory: true,
}

// proposeTool is remember in a member's chat with a Team Bot. Every turn of
// a chat is tainted, and its entry waits pending until the Team Bot's owner
// approves it: that approval is the person's allow a tainted memory write
// needs, so the call itself does not ask first.
var proposeTool = func() typedTool[rememberArgs] {
	t := rememberTool
	t.writesMemory = false

	return t
}()

var updateMemoryTool = typedTool[updateMemoryArgs]{
	Name:        "update_memory",
	Description: "Replace the kind and text of an active entry of your memory, by the id your memory shows.",
	Effect:      port.EffectWrite,
	run:         updateMemory,
	describe:    func(updateMemoryArgs) (string, string) { return "Change an entry of the bot's memory", "" },
	targetNow: func(ctx context.Context, env *taskEnv, a updateMemoryArgs) (string, error) {
		now, err := env.entryNow(ctx, a.ID)

		return fmt.Sprintf("%s, from %s, to %s: %s", a.ID, now, a.Kind, a.Text), err
	},
	writesMemory: true,
}

var forgetTool = typedTool[forgetArgs]{
	Name:        "forget",
	Description: "Delete an active entry of your memory, by the id your memory shows.",
	Effect:      port.EffectWrite,
	run:         forget,
	describe:    func(forgetArgs) (string, string) { return "Delete an entry of the bot's memory", "" },
	targetNow: func(ctx context.Context, env *taskEnv, a forgetArgs) (string, error) {
		now, err := env.entryNow(ctx, a.ID)

		return fmt.Sprintf("%s, %s", a.ID, now), err
	},
	writesMemory: true,
}

const memoryKindsSchema = `{"type":"string","enum":["preference","rule","fact","work_log"]}`

type rememberArgs struct {
	Kind     port.MemoryKind `json:"kind"`
	Text     string          `json:"text"`
	FromCall port.ToolCallID `json:"from_call,omitempty"`
}

func (rememberArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"kind":` + memoryKindsSchema +
		`,"text":{"type":"string","maxLength":1000},"from_call":{"type":"string"}},"required":["kind","text"],"additionalProperties":false}`)
}

func (a rememberArgs) Validate() error {
	return port.MemoryInput{Kind: a.Kind, Text: a.Text}.Validate()
}

type updateMemoryArgs struct {
	ID   port.MemoryEntryID `json:"id"`
	Kind port.MemoryKind    `json:"kind"`
	Text string             `json:"text"`
}

func (updateMemoryArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"kind":` + memoryKindsSchema +
		`,"text":{"type":"string","maxLength":1000}},"required":["id","kind","text"],"additionalProperties":false}`)
}

func (a updateMemoryArgs) Validate() error {
	return port.MemoryInput{Kind: a.Kind, Text: a.Text}.Validate()
}

type forgetArgs struct {
	ID port.MemoryEntryID `json:"id"`
}

func (forgetArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`)
}

func (forgetArgs) Validate() error { return nil }

// remember stores a new entry of the task's memory, its vault values
// masked. A tainted turn's entry is marked Untrusted, so every turn that
// reads it is tainted too (Invariant 5). A task serves its bot's owner
// alone, who proposes the entry; it starts as port.InitialMemoryState gives,
// so a member's chat with a Team Bot proposes it pending to the Team Bot's
// owner, and logs memory.proposed on the Team Bot's stream (state-table row
// 25).
func remember(ctx context.Context, env *taskEnv, args rememberArgs) (toolResult, error) {
	text, err := env.masked(ctx, args.Text)
	if err != nil {
		return toolResult{}, err
	}

	r, mem, now := env.r, env.memory, time.Now()
	e := port.MemoryEntry{
		ID: port.MemoryEntryID(rand.Text()), Bot: mem.bot, Kind: args.Kind, Text: text,
		Source:     port.MemorySource{Kind: port.SourceChat, Task: r.task},
		ProposedBy: env.owner, State: port.InitialMemoryState(mem.owner, env.owner), Untrusted: r.tainted,
		CreatedAt: now, UpdatedAt: now,
	}

	if args.FromCall != "" {
		e.Source = port.MemorySource{Kind: port.SourceToolCall, Task: r.task, Call: args.FromCall}
	}

	err = r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := roomInMemory(ctx, tx, mem.bot); err != nil {
			return err
		}

		if err := checkSourceCall(ctx, tx, e.Source); err != nil {
			return err
		}

		if err := tx.CreateMemoryEntry(ctx, e); err != nil || e.State != port.MemoryPending {
			return err
		}

		proposed := fact{botStream(mem.bot), port.MemoryProposed{Entry: e.ID, Kind: e.Kind, ProposedBy: e.ProposedBy}}

		// The Team Bot's owner decides, so the attention is the Team Bot's.
		asks, err := r.a.raise(ctx, tx, mem.bot, notice{
			kind: port.AttentionMemoryEntry, subject: string(e.ID), title: func(name string) string { return name + " has a memory entry to approve" },
			body: string(e.Kind) + ": " + e.Text,
		})
		if err != nil {
			return err
		}

		return appendEvents(ctx, tx, botStream(r.bot), proposed, asks)
	})
	if err != nil {
		return toolResult{}, err
	}

	if e.State == port.MemoryPending {
		return textResult(fmt.Sprintf("Proposed to your team's memory as entry %s; it waits for the owner to approve it.", e.ID)), nil
	}

	return textResult(fmt.Sprintf("Saved to your memory as entry %s.", e.ID)), nil
}

// roomInMemory fails when bot keeps port.MaxMemoryEntries pending and
// active entries, the most its turns may carry.
func roomInMemory(ctx context.Context, tx port.RepoTx, bot port.BotID) error {
	entries, err := tx.MemoryEntries(ctx, bot)
	if err != nil {
		return err
	}

	kept := len(entries) - countRejected(entries)
	if kept >= port.MaxMemoryEntries {
		return fmt.Errorf("your memory is full with %d entries: update or forget one first", kept)
	}

	return nil
}

func countRejected(entries []port.MemoryEntry) int {
	n := 0

	for _, e := range entries {
		if e.State == port.MemoryRejected {
			n++
		}
	}

	return n
}

// checkSourceCall refuses a tool call source that names no call of its
// task: neither one of its records nor the routine_input call of the
// routine run that started it, which carries a webhook's body or mail.
func checkSourceCall(ctx context.Context, tx port.RepoTx, s port.MemorySource) error {
	if s.Kind != port.SourceToolCall {
		return nil
	}

	run, err := tx.RoutineRunByTask(ctx, s.Task)

	switch {
	case err == nil && s.Call == routineInputCall(run.ID):
		return nil
	case err != nil && !errors.Is(err, port.ErrNotFound):
		return err
	}

	calls, err := tx.ToolCalls(ctx, s.Task)
	if err != nil {
		return err
	}

	if !slices.ContainsFunc(calls, func(c port.ToolCallRecord) bool { return c.ID == s.Call }) {
		return &port.InvalidError{Field: "from_call", Reason: "must name a tool call of this task"}
	}

	return nil
}

// updateMemory replaces the kind and text of an active entry of the task's
// bot. The Untrusted mark stays once set, and a tainted turn sets it: only
// the owner's edit clears it.
func updateMemory(ctx context.Context, env *taskEnv, args updateMemoryArgs) (toolResult, error) {
	text, err := env.masked(ctx, args.Text)
	if err != nil {
		return toolResult{}, err
	}

	r := env.r

	err = r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		e, err := botEntry(ctx, tx, r.bot, args.ID)
		if err != nil {
			return err
		}

		e.Kind, e.Text, e.Untrusted, e.UpdatedAt = args.Kind, text, e.Untrusted || r.tainted, time.Now()

		return tx.UpdateMemoryEntry(ctx, e)
	})
	if err != nil {
		return toolResult{}, err
	}

	return textResult(fmt.Sprintf("Entry %s of your memory now reads as given.", args.ID)), nil
}

func forget(ctx context.Context, env *taskEnv, args forgetArgs) (toolResult, error) {
	r := env.r

	err := r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := botEntry(ctx, tx, r.bot, args.ID); err != nil {
			return err
		}

		return tx.DeleteMemoryEntry(ctx, args.ID)
	})
	if err != nil {
		return toolResult{}, err
	}

	return textResult(fmt.Sprintf("Entry %s is gone from your memory.", args.ID)), nil
}

// botEntry returns bot's active entry id, the only kind its turns read.
func botEntry(ctx context.Context, tx port.RepoTx, bot port.BotID, id port.MemoryEntryID) (port.MemoryEntry, error) {
	e, err := tx.MemoryEntry(ctx, id)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return port.MemoryEntry{}, errNoEntry
	case err != nil:
		return port.MemoryEntry{}, err
	case e.Bot != bot || e.State != port.MemoryActive:
		return port.MemoryEntry{}, errNoEntry
	default:
		return e, nil
	}
}

// entryNow says what the task bot's active entry id holds now, its kind and
// its text, for the card and the Auto Review of a call that replaces or
// deletes it: a person allowing the call sees which rule or preference goes.
func (env *taskEnv) entryNow(ctx context.Context, id port.MemoryEntryID) (string, error) {
	var e port.MemoryEntry

	err := env.r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		e, err = botEntry(ctx, tx, env.r.bot, id)

		return err
	})

	return fmt.Sprintf("%s: %s", e.Kind, e.Text), err
}

// masked returns text with every vault value of the task's owner masked,
// so memory, which goes to the model and to clients, never holds one.
func (env *taskEnv) masked(ctx context.Context, text string) (string, error) {
	s, err := env.scrubber(ctx)
	if err != nil {
		return "", err
	}

	return s.text(text), nil
}
