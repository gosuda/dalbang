package porttest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// retentionChecks are the contracts the retention sweep relies on besides
// RetentionStore's: what keeps a blob and a kept image, and that the event
// log never hands out a Seq twice once events are dropped.
var retentionChecks = []check{
	{"SweepKeepsBlobOfUserMessage", sweepKeeps(nameByUserMessage)},
	{"SweepKeepsBlobOfToolResult", sweepKeeps(nameByToolResult)},
	{"SweepKeepsBlobOfHeldMessage", sweepKeeps(nameByHeldMessage)},
	{"SweepKeepsBlobOfAvatar", sweepKeeps(nameByAvatar)},
	{"SweepKeepsBlobOfSkillFile", sweepKeeps(nameBySkillFile)},
	{"SweepKeepsBlobOfKeptImage", sweepKeeps(nameByKeptImage)},
	{"SweepSparesAFreshPut", checkSweepSparesAFreshPut},
	{"SweepSparesBlobsOfOpenTasks", checkSweepSparesBlobsOfOpenTasks},
	{"HoldBlobsNeedsAStoredTask", checkHoldBlobsNeedsAStoredTask},
	{"DropOldImagesKeepsNamedAndRecent", checkDropOldImagesKeepsNamedAndRecent},
	{"EventSeqsOutliveDroppedEvents", checkEventSeqsOutliveDroppedEvents},
	{"TeamsOldestFirst", checkTeamsOldestFirst},
	{"SweepTakesBlobOfDroppedMessage", checkSweepTakesBlobOfDroppedMessage},
	{"DropStreamEventsStopsAtANewerEvent", checkDropStreamEventsStopsAtANewerEvent},
	{"KeepTaintOutlivesUpdates", checkKeepTaintOutlivesUpdates},
	{"EventsKeepTheirTeamStamp", checkEventsKeepTheirTeamStamp},
	{"DropChannelMessagesKeepsWhatWaitsAndWhatIsNew", checkDropChannelMessages},
	{"DropAttentionsTakesTheEndedAndOld", checkDropAttentionsTakesTheEndedAndOld},
}

// namer makes the stored records of acc-ada's bot-1 name ref.
type namer func(t *testing.T, repo port.Repo, ref port.BlobRef)

func imageMessage(ref port.BlobRef) port.Message {
	return port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "look"}, port.ImagePart{PNG: ref}}}
}

func nameByUserMessage(t *testing.T, repo port.Repo, ref port.BlobRef) {
	commit(t, repo, appendMessages("bot-1", imageMessage(ref)))
}

func nameByToolResult(t *testing.T, repo port.Repo, ref port.BlobRef) {
	call := port.ToolCall{ID: "call-1", Name: "computer", Args: json.RawMessage(`{}`)}
	commit(t, repo, appendMessages("bot-1",
		port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "take a screenshot"}}},
		port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.ToolCallPart{Call: call}}},
		port.Message{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{
			CallID: call.ID, Parts: []port.Part{port.TextPart{Text: "the screen"}, port.ImagePart{PNG: ref}},
		}}}))
}

func nameByHeldMessage(t *testing.T, repo port.Repo, ref port.BlobRef) {
	commit(t, repo, holdMessage("bot-1", imageMessage(ref)))
}

func nameByAvatar(t *testing.T, repo port.Repo, ref port.BlobRef) {
	b := newBot("bot-2", "acc-ada", created)
	b.Avatar = ref
	commit(t, repo, createBot(b))
}

func nameBySkillFile(t *testing.T, repo port.Repo, ref port.BlobRef) {
	s := newSkill("skill-1", "acc-ada", "weekly-report")
	s.Files[0].Blob = ref
	commit(t, repo, createSkill(s))
}

func nameByKeptImage(t *testing.T, repo port.Repo, ref port.BlobRef) {
	commit(t, repo, keepImage("acc-ada", ref))
}

func keepImage(account port.AccountID, ref port.BlobRef) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.KeepImage(ctx, account, ref) }
}

func putBlob(t *testing.T, repo port.Repo) port.BlobRef {
	t.Helper()

	ref, err := repo.PutBlob(t.Context(), []byte(rand.Text()))
	if err != nil {
		t.Fatalf("PutBlob: %v", err)
	}

	return ref
}

func sweep(t *testing.T, repo port.Repo, before time.Time) int {
	t.Helper()

	n, err := repo.SweepBlobs(t.Context(), before)
	if err != nil {
		t.Fatalf("SweepBlobs: %v", err)
	}

	return n
}

func blobStored(t *testing.T, repo port.Repo, ref port.BlobRef) bool {
	t.Helper()

	_, err := repo.BlobSize(t.Context(), ref)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("BlobSize %s: %v", ref, err)
	}

	return err == nil
}

// sweepKeeps: a sweep past every put deletes the blob nothing names and
// keeps the one that name names, and a sweep before the puts deletes
// neither.
func sweepKeeps(name namer) func(t *testing.T, repo port.Repo) {
	return func(t *testing.T, repo port.Repo) {
		addBot(t, repo)
		named, orphan := putBlob(t, repo), putBlob(t, repo)
		name(t, repo, named)

		equal(t, "blobs swept before the puts", sweep(t, repo, created), 0)
		equal(t, "blobs swept after the puts", sweep(t, repo, time.Now().Add(time.Hour)), 1)
		equal(t, "named blob stored", blobStored(t, repo, named), true)
		equal(t, "orphan blob stored", blobStored(t, repo, orphan), false)
	}
}

// pause lets the clock pass, so a time taken after it is later than every
// time a store took before it.
func pause() { time.Sleep(2 * time.Millisecond) }

// checkSweepSparesAFreshPut: putting stored bytes again moves their put
// time, so a sweep whose cutoff falls between the two puts keeps them while
// a use case is about to name them; a blob put once before the cutoff goes.
func checkSweepSparesAFreshPut(t *testing.T, repo port.Repo) {
	data := []byte(rand.Text())
	if _, err := repo.PutBlob(t.Context(), data); err != nil {
		t.Fatalf("PutBlob: %v", err)
	}
	old := putBlob(t, repo)
	pause()
	cut := time.Now()

	again, err := repo.PutBlob(t.Context(), data)
	if err != nil {
		t.Fatalf("PutBlob again: %v", err)
	}

	equal(t, "blobs swept", sweep(t, repo, cut), 1)
	equal(t, "blob put again stored", blobStored(t, repo, again), true)
	equal(t, "blob put once before the cutoff stored", blobStored(t, repo, old), false)
}

func holdBlobs(task port.TaskID, refs ...port.BlobRef) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.HoldBlobs(ctx, task, refs...) }
}

// checkSweepSparesBlobsOfOpenTasks: a sweep past every put keeps a blob a
// task that has not ended holds and deletes the blobs no such task holds;
// a blob two tasks hold stays until both have ended.
func checkSweepSparesBlobsOfOpenTasks(t *testing.T, repo port.Repo) {
	addBot(t, repo)
	commit(t, repo, createBot(newBot("bot-2", "acc-ada", created)))
	commit(t, repo, createTask(newTask("task-a", "bot-1", port.TaskWaiting)))
	commit(t, repo, createTask(newTask("task-b", "bot-2", port.TaskWorking)))

	heldByA, heldByBoth, heldByNone := putBlob(t, repo), putBlob(t, repo), putBlob(t, repo)
	commit(t, repo, holdBlobs("task-a", heldByA, heldByBoth))
	commit(t, repo, holdBlobs("task-b", heldByBoth, heldByBoth))
	commit(t, repo, holdBlobs("task-b", heldByBoth))

	future := time.Now().Add(time.Hour)

	equal(t, "blobs swept with both tasks open", sweep(t, repo, future), 1)
	equal(t, "blob nobody holds stored", blobStored(t, repo, heldByNone), false)
	equal(t, "blob task-a holds stored", blobStored(t, repo, heldByA), true)
	equal(t, "blob both tasks hold stored", blobStored(t, repo, heldByBoth), true)

	commit(t, repo, setTaskStatus("task-a", port.TaskStatus{State: port.TaskDone}))
	equal(t, "blobs swept once task-a ended", sweep(t, repo, future), 1)
	equal(t, "blob task-a held stored", blobStored(t, repo, heldByA), false)
	equal(t, "blob task-b still holds stored", blobStored(t, repo, heldByBoth), true)

	commit(t, repo, setTaskStatus("task-b", port.TaskStatus{State: port.TaskFailed, Problem: port.ProblemBudget}))
	equal(t, "blobs swept once both ended", sweep(t, repo, future), 1)
	equal(t, "blob both tasks held stored", blobStored(t, repo, heldByBoth), false)
}

// checkHoldBlobsNeedsAStoredTask: a task that is not stored holds nothing,
// with a storage failure, and holding no refs does nothing for any task.
func checkHoldBlobsNeedsAStoredTask(t *testing.T, repo port.Repo) {
	ref := putBlob(t, repo)

	refused(t, repo, "HoldBlobs for a task that is not stored", holdBlobs("task-missing", ref))
	commit(t, repo, holdBlobs("task-missing"))
}

func dropOldImages(account port.AccountID, before time.Time) func(ctx context.Context, tx port.RepoTx) (int, error) {
	return func(ctx context.Context, tx port.RepoTx) (int, error) { return tx.DropOldImages(ctx, account, before) }
}

func hasImage(account port.AccountID, ref port.BlobRef) func(ctx context.Context, tx port.RepoTx) (bool, error) {
	return func(ctx context.Context, tx port.RepoTx) (bool, error) { return tx.HasImage(ctx, account, ref) }
}

// checkDropOldImagesKeepsNamedAndRecent: an account forgets an image kept
// before the cutoff unless its own bots still name it in a message, a held
// message or an avatar; one kept or kept again after the cutoff stays, and
// another account's images are not touched.
func checkDropOldImagesKeepsNamedAndRecent(t *testing.T, repo port.Repo) {
	addBot(t, repo)
	addAccount(t, repo, "acc-grace", "grace@example.com")

	refs := map[string]port.BlobRef{}
	for _, name := range []string{"orphan", "message", "result", "held", "avatar", "others-avatar", "graces", "again", "recent"} {
		refs[name] = port.BlobRefOf([]byte(rand.Text()))
	}

	for _, name := range []string{"orphan", "message", "result", "held", "avatar", "others-avatar", "again"} {
		commit(t, repo, keepImage("acc-ada", refs[name]))
	}
	commit(t, repo, keepImage("acc-grace", refs["graces"]))

	nameByUserMessage(t, repo, refs["message"])
	nameByToolResult(t, repo, refs["result"])
	nameByHeldMessage(t, repo, refs["held"])
	nameByAvatar(t, repo, refs["avatar"])

	graces := newBot("bot-3", "acc-grace", created)
	graces.Avatar = refs["others-avatar"]
	commit(t, repo, createBot(graces))

	pause()
	cut := time.Now()
	commit(t, repo, keepImage("acc-ada", refs["again"]))
	commit(t, repo, keepImage("acc-ada", refs["recent"]))

	equal(t, "images dropped", read(t, repo, dropOldImages("acc-ada", cut)), 2)

	for name, want := range map[string]bool{
		"orphan": false, "message": true, "result": true, "held": true, "avatar": true,
		"others-avatar": false, "again": true, "recent": true,
	} {
		equal(t, "acc-ada keeps the "+name+" image", read(t, repo, hasImage("acc-ada", refs[name])), want)
	}
	equal(t, "acc-grace keeps her image", read(t, repo, hasImage("acc-grace", refs["graces"])), true)
}

// checkEventSeqsOutliveDroppedEvents: an event appended after a drop gets a
// Seq above every earlier one, and a page after a Seq starts past it,
// whatever was dropped before it.
func checkEventSeqsOutliveDroppedEvents(t *testing.T, repo port.Repo) {
	appended := newEvents(3)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.AppendEvents(ctx, appended...) })
	all := read(t, repo, events(0, 10))
	last := all[2].Seq

	dropped := read(t, repo, func(ctx context.Context, tx port.RepoTx) (int, error) {
		return tx.DropStreamEvents(ctx, "account/acc-ada", created.Add(time.Hour), all[1].Seq)
	})
	equal(t, "events dropped", dropped, 2)

	later := newEvent("evt-later", `{}`)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.AppendEvents(ctx, later) })

	after := read(t, repo, events(last, math.MaxInt))
	if len(after) != 1 || after[0].ID != later.ID || after[0].Seq <= last {
		t.Fatalf("events after Seq %d = %s, want only %s with a higher Seq", last, describe(after), later.ID)
	}

	stream := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Event, error) {
		return tx.StreamEvents(ctx, later.Stream, last, 10)
	})
	equal(t, "stream events after the last before the drop", describe(stream), describe(after))
}

// checkTeamsOldestFirst: every team, by CreatedAt and then by ID.
func checkTeamsOldestFirst(t *testing.T, repo port.Repo) {
	for i, id := range []port.TeamID{"team-c", "team-b", "team-a"} {
		team := newTeam(id)
		team.CreatedAt = created.Add([]time.Duration{0, time.Hour, 0}[i])
		owner := addAccount(t, repo, port.AccountID("acc-"+string(id)), string(id)+"@example.com")
		commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateTeam(ctx, team, owner.ID) })
	}

	teams := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Team, error) { return tx.Teams(ctx) })
	ids := make([]port.TeamID, len(teams))
	for i, team := range teams {
		ids[i] = team.ID
	}
	deepEqual(t, "teams", ids, []port.TeamID{"team-a", "team-c", "team-b"})
	deepEqual(t, "a listed team's policy", teams[0].Policy, policy)
}

// checkSweepTakesBlobOfDroppedMessage: once the message that named a blob
// is dropped, nothing names it, and a sweep takes it.
func checkSweepTakesBlobOfDroppedMessage(t *testing.T, repo port.Repo) {
	addBot(t, repo)
	ref := putBlob(t, repo)
	nameByUserMessage(t, repo, ref)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DropTranscriptPrefix(ctx, "bot-1", 1) })

	if sweep(t, repo, time.Now().Add(time.Hour)); blobStored(t, repo, ref) {
		t.Fatal("the sweep kept a blob only a dropped message named")
	}
}

// checkDropStreamEventsStopsAtANewerEvent: the drop takes the leading run
// of old events and keeps an old event that follows a newer one, and every
// event of another stream.
func checkDropStreamEventsStopsAtANewerEvent(t *testing.T, repo port.Repo) {
	evs := newEvents(4)
	evs[1].Time = created.Add(2 * time.Hour)
	evs[3].Stream = "account/acc-bo"
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.AppendEvents(ctx, evs...) })

	dropped := read(t, repo, func(ctx context.Context, tx port.RepoTx) (int, error) {
		return tx.DropStreamEvents(ctx, "account/acc-ada", created.Add(time.Hour), math.MaxInt64)
	})
	equal(t, "events dropped", dropped, 1)

	left := read(t, repo, events(0, 10))
	if len(left) != 3 || left[0].ID != evs[1].ID || left[1].ID != evs[2].ID || left[2].ID != evs[3].ID {
		t.Fatalf("events after the drop = %s, want %s, %s and %s", describe(left), evs[1].ID, evs[2].ID, evs[3].ID)
	}
}

// checkDropAttentionsTakesTheEndedAndOld: the drop takes the bot's ended
// attentions raised before the cutoff, however they ended, and keeps one
// raised at or after it, one still open however old, and every other bot's.
// The raise times differ in their written width, so a store that compares
// them as text keeps the one a half second before the cutoff and takes the
// one a nanosecond after it.
func checkDropAttentionsTakesTheEndedAndOld(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	other := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(other))

	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	cut := at.Add(500 * time.Millisecond)
	kept := map[port.AttentionID]bool{}

	for _, tc := range []struct {
		id     port.AttentionID
		bot    port.BotID
		raised time.Time
		end    *port.AttentionEnd
		keep   bool
	}{
		{"att-resolved", bot.ID, at.Add(-time.Hour), &port.AttentionEnd{Outcome: port.AttentionResolved, At: at}, false},
		{"att-acknowledged", bot.ID, at.Add(-time.Hour), &port.AttentionEnd{Outcome: port.AttentionAcknowledged, At: at, By: "ses-ada"}, false},
		{"att-half-second-before", bot.ID, at, &port.AttentionEnd{Outcome: port.AttentionResolved, At: at}, false},
		{"att-at-the-cutoff", bot.ID, cut, &port.AttentionEnd{Outcome: port.AttentionResolved, At: at}, true},
		{"att-a-nanosecond-after", bot.ID, cut.Add(time.Nanosecond), &port.AttentionEnd{Outcome: port.AttentionResolved, At: at}, true},
		{"att-open", bot.ID, at.Add(-time.Hour), nil, true},
		{"att-elsewhere", other.ID, at.Add(-time.Hour), &port.AttentionEnd{Outcome: port.AttentionResolved, At: at}, true},
	} {
		commit(t, repo, createAttention(newAttention(tc.id, tc.bot, port.AttentionApproval, tc.raised)))

		if tc.end != nil {
			commit(t, repo, endAttention(tc.id, *tc.end))
		}

		kept[tc.id] = tc.keep
	}

	drop := func(bot port.BotID) func(ctx context.Context, tx port.RepoTx) (int, error) {
		return func(ctx context.Context, tx port.RepoTx) (int, error) { return tx.DropAttentions(ctx, bot, cut) }
	}

	equal(t, "attentions dropped", read(t, repo, drop(bot.ID)), 3)
	equal(t, "attentions dropped again", read(t, repo, drop(bot.ID)), 0)
	equal(t, "attentions of a bot with none", read(t, repo, drop("bot-none")), 0)

	for id, keep := range kept {
		err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			_, err := tx.Attention(ctx, id)

			return err
		})

		switch {
		case keep && err != nil:
			t.Errorf("attention %s after the drop: %v, want it kept", id, err)
		case !keep && !errors.Is(err, port.ErrNotFound):
			t.Errorf("attention %s after the drop: %v, want ErrNotFound", id, err)
		}
	}
}

// checkKeepTaintOutlivesUpdates: KeepTaint marks the bot, an update of its
// settings and status keeps the mark, and a missing bot is ErrNotFound.
func checkKeepTaintOutlivesUpdates(t *testing.T, repo port.Repo) {
	b := addBot(t, repo)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.KeepTaint(ctx, b.ID) })

	b.Name, b.Status = "Renamed", port.BotArchived
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateBot(ctx, b) })

	if got := read(t, repo, botOf(b.ID)); !got.ReadOutside || got.Name != "Renamed" {
		t.Fatalf("bot after KeepTaint and an update = %+v, want it read outside and renamed", got)
	}

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error { return tx.KeepTaint(ctx, "bot-missing") })
	if !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("KeepTaint of a missing bot = %v, want ErrNotFound", err)
	}
}

// checkEventsKeepTheirTeamStamp: an event reads back with the team and the
// Action Recording it was appended with, from the log and from its stream.
func checkEventsKeepTheirTeamStamp(t *testing.T, repo port.Repo) {
	stamped, plain := newEvent("evt-stamped", `{}`), newEvent("evt-plain", `{}`)
	stamped.Team, stamped.Recorded = "team-x", true
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.AppendEvents(ctx, stamped, plain) })

	all := read(t, repo, events(0, 10))
	stream := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Event, error) {
		return tx.StreamEvents(ctx, stamped.Stream, 0, 10)
	})

	for _, got := range [][]port.Event{all, stream} {
		if len(got) != 2 || got[0].Team != "team-x" || !got[0].Recorded || got[1].Team != "" || got[1].Recorded {
			t.Fatalf("events read back as %+v, want the first stamped with team-x and recording, the second with neither", got)
		}
	}
}
