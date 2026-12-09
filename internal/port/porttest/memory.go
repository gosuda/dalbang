package porttest

import (
	"context"
	"reflect"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// memoryChecks are the contracts of the store bots' memories live in.
var memoryChecks = []check{
	{"MemoryEntryRoundTrip", checkMemoryEntryRoundTrip},
	{"MemoryEntryStartsAsProposerGives", checkMemoryEntryStartsAsProposerGives},
	{"MemoryEntriesOldestFirstPerBot", checkMemoryEntriesOldestFirstPerBot},
	{"MemoryUpdateKeepsOrigin", checkMemoryUpdateKeepsOrigin},
	{"MemoryFirstDecisionWins", checkMemoryFirstDecisionWins},
	{"RaceToDecideMemory", checkRaceToDecideMemory},
}

// memoryFixture is a bot of acc-ada with a task, and a second account that
// does not own the bot.
type memoryFixture struct {
	bot   port.Bot
	task  port.TaskID
	other port.AccountID
}

func addMemoryFixture(t *testing.T, repo port.Repo) memoryFixture {
	t.Helper()

	task := addTask(t, repo)
	other := addAccount(t, repo, "acc-grace", "grace@example.com").ID

	return memoryFixture{bot: read(t, repo, botOf(task.Bot)), task: task.ID, other: other}
}

func (f memoryFixture) entry(id port.MemoryEntryID, proposer port.AccountID, at time.Time) port.MemoryEntry {
	return port.MemoryEntry{
		ID:         id,
		Bot:        f.bot.ID,
		Kind:       port.MemoryPreference,
		Text:       "Write reports in Korean.",
		Source:     port.MemorySource{Kind: port.SourceToolCall, Task: f.task, Call: "call-7"},
		ProposedBy: proposer,
		State:      port.InitialMemoryState(f.bot.Owner, proposer),
		Untrusted:  true,
		CreatedAt:  at,
		UpdatedAt:  at.Add(time.Second),
	}
}

func createMemory(e port.MemoryEntry) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateMemoryEntry(ctx, e) }
}

func memoryOf(id port.MemoryEntryID) func(ctx context.Context, tx port.RepoTx) (port.MemoryEntry, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.MemoryEntry, error) { return tx.MemoryEntry(ctx, id) }
}

func memoriesOf(bot port.BotID) func(ctx context.Context, tx port.RepoTx) ([]port.MemoryEntry, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.MemoryEntry, error) {
		return tx.MemoryEntries(ctx, bot)
	}
}

func decideMemory(id port.MemoryEntryID, s port.MemoryState) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error {
		return tx.DecideMemoryEntry(ctx, id, port.MemoryDecision{State: s, At: created.Add(time.Hour)})
	}
}

// inUTC returns v with every time.Time in it, however deep, moved to UTC,
// and every empty slice made nil, so values compare by instant whatever zone
// a store returns them in, and an empty list equals none.
func inUTC[T any](v T) T {
	val := reflect.ValueOf(&v).Elem()
	toUTC(val)

	return v
}

func toUTC(v reflect.Value) {
	if t, ok := reflect.TypeAssert[time.Time](v); ok {
		v.Set(reflect.ValueOf(t.UTC()))

		return
	}

	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				toUTC(v.Field(i))
			}
		}
	case reflect.Slice:
		normalizeSlice(v)
	case reflect.Pointer, reflect.Interface:
		normalizeHeld(v)
	default:
	}
}

// normalizeSlice makes an empty slice nil and normalizes each element of
// any other.
func normalizeSlice(v reflect.Value) {
	if v.Len() == 0 {
		v.Set(reflect.Zero(v.Type()))
	}

	for i := range v.Len() {
		toUTC(v.Index(i))
	}
}

// normalizeHeld normalizes what a pointer or an interface holds; the value
// an interface holds is copied, since it cannot be set in place.
func normalizeHeld(v reflect.Value) {
	switch {
	case v.IsNil():
	case v.Kind() == reflect.Pointer:
		toUTC(v.Elem())
	default:
		inner := reflect.New(v.Elem().Type()).Elem()
		inner.Set(v.Elem())
		toUTC(inner)
		v.Set(inner)
	}
}

// deepEqual reports an error unless got and want are equal once their
// times are in UTC.
func deepEqual[T any](t *testing.T, what string, got, want T) {
	t.Helper()

	if !reflect.DeepEqual(inUTC(got), inUTC(want)) {
		t.Errorf("%s = %+v, want %+v", what, got, want)
	}
}

// checkMemoryEntryRoundTrip: an entry comes back whole; a taken ID
// conflicts, a missing one is not found, and one of a missing bot or task,
// an invalid kind or a chat source naming a call is refused; a deleted
// entry is gone.
func checkMemoryEntryRoundTrip(t *testing.T, repo port.Repo) {
	f := addMemoryFixture(t, repo)
	e := f.entry("mem-1", f.bot.Owner, created)
	commit(t, repo, createMemory(e))

	deepEqual(t, "entry", read(t, repo, memoryOf(e.ID)), e)
	failsWith(t, repo, port.ErrConflict, createMemory(e))
	failsWith(t, repo, port.ErrNotFound, onlyErr(memoryOf("mem-missing")))

	missingBot := f.entry("mem-2", f.bot.Owner, created)
	missingBot.Bot = "bot-missing"
	refused(t, repo, "CreateMemoryEntry for a missing bot", createMemory(missingBot))

	missingTask := f.entry("mem-3", f.bot.Owner, created)
	missingTask.Source.Task = "task-missing"
	refused(t, repo, "CreateMemoryEntry from a missing task", createMemory(missingTask))

	badKind := f.entry("mem-4", f.bot.Owner, created)
	badKind.Kind = "secret"
	refused(t, repo, "CreateMemoryEntry of an unknown kind", createMemory(badKind))

	chatWithCall := f.entry("mem-5", f.bot.Owner, created)
	chatWithCall.Source.Kind = port.SourceChat
	refused(t, repo, "CreateMemoryEntry of a chat source naming a call", createMemory(chatWithCall))

	deleteEntry := func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteMemoryEntry(ctx, e.ID) }
	commit(t, repo, deleteEntry)
	failsWith(t, repo, port.ErrNotFound, onlyErr(memoryOf(e.ID)))
	failsWith(t, repo, port.ErrNotFound, deleteEntry)
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateMemoryEntry(ctx, e) })
}

// checkMemoryEntryStartsAsProposerGives: storage refuses an entry whose
// state is not the one its bot's owner and proposer give: the owner's own
// entry pending, or another account's active.
func checkMemoryEntryStartsAsProposerGives(t *testing.T, repo port.Repo) {
	f := addMemoryFixture(t, repo)

	ownPending := f.entry("mem-1", f.bot.Owner, created)
	ownPending.State = port.MemoryPending
	refused(t, repo, "the owner's entry created pending", createMemory(ownPending))

	otherActive := f.entry("mem-2", f.other, created)
	otherActive.State = port.MemoryActive
	refused(t, repo, "another account's entry created active", createMemory(otherActive))

	rejected := f.entry("mem-3", f.other, created)
	rejected.State = port.MemoryRejected
	refused(t, repo, "an entry created rejected", createMemory(rejected))

	proposed := f.entry("mem-4", f.other, created)
	commit(t, repo, createMemory(proposed))
	equal(t, "state of another account's entry", read(t, repo, memoryOf(proposed.ID)).State, port.MemoryPending)
}

// checkMemoryEntriesOldestFirstPerBot: a bot's entries in every state come
// oldest first, ties by ID's byte order; another bot's do not.
func checkMemoryEntriesOldestFirstPerBot(t *testing.T, repo port.Repo) {
	f := addMemoryFixture(t, repo)
	otherBot := newBot("bot-2", f.bot.Owner, created)
	commit(t, repo, createBot(otherBot))

	late := f.entry("mem-a", f.bot.Owner, created.Add(time.Nanosecond).In(time.FixedZone("KST", 9*60*60)))
	tieB := f.entry("mem-c", f.other, created)
	tieA := f.entry("mem-b", f.bot.Owner, created)
	elsewhere := f.entry("mem-d", f.bot.Owner, created.Add(-time.Hour))
	elsewhere.Bot = otherBot.ID

	for _, e := range []port.MemoryEntry{late, tieB, elsewhere, tieA} {
		commit(t, repo, createMemory(e))
	}

	deepEqual(t, "entries of bot-1", read(t, repo, memoriesOf(f.bot.ID)), []port.MemoryEntry{tieA, tieB, late})
	deepEqual(t, "entries of a bot with none", len(read(t, repo, memoriesOf("bot-none"))), 0)
}

// checkMemoryUpdateKeepsOrigin: an update replaces kind, text, mark and
// UpdatedAt only, and refuses a text that breaks MemoryInput.Validate.
func checkMemoryUpdateKeepsOrigin(t *testing.T, repo port.Repo) {
	f := addMemoryFixture(t, repo)
	e := f.entry("mem-1", f.other, created)
	commit(t, repo, createMemory(e))

	changed := e
	changed.Kind, changed.Text, changed.Untrusted, changed.UpdatedAt = port.MemoryRule, "Never pay without asking.", false, created.Add(time.Hour)
	changed.Bot, changed.Source, changed.ProposedBy, changed.State, changed.CreatedAt = "bot-x", port.MemorySource{}, "acc-x", port.MemoryActive, created.Add(time.Minute)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateMemoryEntry(ctx, changed) })

	want := e
	want.Kind, want.Text, want.Untrusted, want.UpdatedAt = changed.Kind, changed.Text, changed.Untrusted, changed.UpdatedAt
	deepEqual(t, "updated entry", read(t, repo, memoryOf(e.ID)), want)

	blank := want
	blank.Text = ""
	refused(t, repo, "UpdateMemoryEntry with a blank text", func(ctx context.Context, tx port.RepoTx) error {
		return tx.UpdateMemoryEntry(ctx, blank)
	})
}

// checkMemoryFirstDecisionWins: a pending entry takes one decision; a
// second, or one on an entry that was never pending, conflicts and changes
// nothing; a state that is no decision is refused.
func checkMemoryFirstDecisionWins(t *testing.T, repo port.Repo) {
	f := addMemoryFixture(t, repo)
	proposed := f.entry("mem-1", f.other, created)
	own := f.entry("mem-2", f.bot.Owner, created)
	commit(t, repo, createMemory(proposed))
	commit(t, repo, createMemory(own))

	refused(t, repo, "a decision to pending", decideMemory(proposed.ID, port.MemoryPending))
	commit(t, repo, decideMemory(proposed.ID, port.MemoryRejected))

	want := proposed
	want.State, want.UpdatedAt = port.MemoryRejected, created.Add(time.Hour)
	deepEqual(t, "rejected entry", read(t, repo, memoryOf(proposed.ID)), want)

	failsWith(t, repo, port.ErrConflict, decideMemory(proposed.ID, port.MemoryActive))
	equal(t, "state after a second decision", read(t, repo, memoryOf(proposed.ID)).State, port.MemoryRejected)
	failsWith(t, repo, port.ErrConflict, decideMemory(own.ID, port.MemoryRejected))
	equal(t, "state of the owner's entry after a decision", read(t, repo, memoryOf(own.ID)).State, port.MemoryActive)
	failsWith(t, repo, port.ErrNotFound, decideMemory("mem-missing", port.MemoryActive))
}

// checkRaceToDecideMemory: of decisions racing on one pending entry,
// exactly one lands, and the entry keeps it.
func checkRaceToDecideMemory(t *testing.T, repo port.Repo) {
	f := addMemoryFixture(t, repo)
	e := f.entry("mem-1", f.other, created)
	commit(t, repo, createMemory(e))

	state := func(i int) port.MemoryState {
		if i%2 == 0 {
			return port.MemoryActive
		}

		return port.MemoryRejected
	}

	errs := race(t, repo, func(i int) txFunc { return decideMemory(e.ID, state(i)) })
	winner := oneWins(t, errs, port.ErrConflict)
	equal(t, "state", read(t, repo, memoryOf(e.ID)).State, state(winner))
}
