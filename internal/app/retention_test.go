package app_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

// retentionWorld is a server with ada and grace in team-a, which deletes
// messages after 30 days, bob in team-b, which keeps them, and carl in no
// team. Each bot is ada's unless named otherwise; grace-chat is grace's
// chat with ada-bot, a Team Bot.
type retentionWorld struct {
	t    *testing.T
	repo *memrepo.Repo
}

func newRetentionWorld(t *testing.T) retentionWorld {
	t.Helper()

	w := retentionWorld{t: t, repo: memrepo.New()}
	now := time.Now()
	keep := port.DefaultTeamPolicy
	sweep := port.DefaultTeamPolicy
	sweep.Retention.MessagesDays = 30

	w.commit(func(ctx context.Context, tx port.RepoTx) error {
		for _, id := range []port.AccountID{"ada", "grace", "bob", "carl"} {
			a := port.Account{ID: id, Email: string(id) + "@example.com", Name: string(id), Role: port.RoleMember, CreatedAt: now}
			if err := tx.CreateAccount(ctx, a, "hash"); err != nil {
				return err
			}
		}

		bots := []port.Bot{bot("ada-bot", "ada"), bot("ada-busy", "ada"), bot("ada-straddle", "ada"), bot("bob-bot", "bob"), bot("carl-bot", "carl")}
		chat := bot("grace-chat", "grace")
		chat.TeamBot = "ada-bot"

		return errors.Join(
			tx.CreateTeam(ctx, port.Team{ID: "team-a", Name: "A", Policy: sweep, CreatedAt: now}, "ada"),
			tx.AddMember(ctx, port.Membership{Team: "team-a", Account: "grace", Role: port.TeamMember, Since: now}),
			tx.CreateTeam(ctx, port.Team{ID: "team-b", Name: "B", Policy: keep, CreatedAt: now}, "bob"),
			createBots(ctx, tx, bots...),
			tx.SetBotTeam(ctx, "ada-bot", "team-a"),
			tx.CreateBot(ctx, chat),
		)
	})

	return w
}

func bot(id port.BotID, owner port.AccountID) port.Bot {
	return port.Bot{
		ID: id, Owner: owner, Name: string(id), Model: port.ModelRef{Provider: port.ProviderXAI, ID: "grok-4.7"},
		Status: port.BotActive, CreatedAt: time.Now(),
	}
}

func createBots(ctx context.Context, tx port.RepoTx, bots ...port.Bot) error {
	for _, b := range bots {
		if err := tx.CreateBot(ctx, b); err != nil {
			return err
		}
	}

	return nil
}

func (w retentionWorld) commit(fn func(ctx context.Context, tx port.RepoTx) error) {
	w.t.Helper()

	if err := w.repo.Tx(w.t.Context(), fn); err != nil {
		w.t.Fatalf("Tx: %v", err)
	}
}

func userSays(text string, images ...port.BlobRef) port.Message {
	parts := []port.Part{port.TextPart{Text: text}}
	for _, ref := range images {
		parts = append(parts, port.ImagePart{PNG: ref})
	}

	return port.Message{Role: port.MessageUser, Parts: parts}
}

func botCalls(id port.ToolCallID) port.Message {
	call := port.ToolCall{ID: id, Name: "read_page", Args: json.RawMessage(`{}`)}

	return port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.ToolCallPart{Call: call}}}
}

func toolAnswers(id port.ToolCallID) port.Message {
	return port.Message{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: id, Parts: []port.Part{port.TextPart{Text: "page"}}}}}
}

func botSays(text string) port.Message {
	return port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.TextPart{Text: text}}}
}

// turn is one whole exchange: a question, a call, its answer and a reply.
func turn(name string) []port.Message {
	id := port.ToolCallID("call-" + name)

	return []port.Message{userSays(name), botCalls(id), toolAnswers(id), botSays("done with " + name)}
}

// say appends msgs to bot's transcript and one event to its stream, both
// stamped now.
func (w retentionWorld) say(bot port.BotID, msgs ...port.Message) {
	w.t.Helper()

	w.commit(func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.AppendMessages(ctx, bot, msgs...), tx.AppendEvents(ctx, botEvent(bot, time.Now())))
	})
}

func botEvent(bot port.BotID, at time.Time) port.Event {
	return port.Event{
		ID: port.EventID(rand.Text()), Stream: "bot/" + string(bot), Kind: "test.happened",
		KindVersion: 1, Time: at, Actor: "bot/" + string(bot), Payload: json.RawMessage(`{}`),
	}
}

func (w retentionWorld) transcript(bot port.BotID) []port.Message {
	w.t.Helper()

	var msgs []port.Message
	w.commit(func(ctx context.Context, tx port.RepoTx) error {
		var err error
		msgs, err = tx.Transcript(ctx, bot)

		return err
	})

	return msgs
}

func (w retentionWorld) stream(name string) []port.Event {
	w.t.Helper()

	var events []port.Event
	w.commit(func(ctx context.Context, tx port.RepoTx) error {
		var err error
		events, err = tx.StreamEvents(ctx, name, 0, 1000)

		return err
	})

	return events
}

// firstTexts names a transcript by the text of each message's first part,
// or its role when that is not text.
func firstTexts(msgs []port.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = string(m.Role)
		if text, ok := m.Parts[0].(port.TextPart); ok {
			out[i] = text.Text
		}
	}

	return out
}

// checkWhole fails unless msgs starts with a user message and each tool
// message answers a call of an assistant message before it: what a model
// request needs of a transcript, read from the messages alone.
func checkWhole(t *testing.T, bot port.BotID, msgs []port.Message) {
	t.Helper()

	if len(msgs) > 0 && msgs[0].Role != port.MessageUser {
		t.Errorf("%s's transcript starts with a %s message", bot, msgs[0].Role)
	}

	called := map[port.ToolCallID]bool{}
	for _, m := range msgs {
		for _, p := range m.Parts {
			checkAnswered(t, bot, p, called)
		}
	}
}

// checkAnswered records the call p makes, or fails when p answers a call
// not in called.
func checkAnswered(t *testing.T, bot port.BotID, p port.Part, called map[port.ToolCallID]bool) {
	t.Helper()

	switch p := p.(type) {
	case port.ToolCallPart:
		called[p.Call.ID] = true
	case port.ToolResultPart:
		if !called[p.CallID] {
			t.Errorf("%s keeps the answer to %s without the call", bot, p.CallID)
		}
	}
}

func sameStrings(t *testing.T, what string, got, want []string) {
	t.Helper()

	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

// sweptBots are the bots whose transcripts the daily test fills with an
// old turn and a new one.
var sweptBots = []port.BotID{"ada-bot", "ada-busy", "grace-chat", "bob-bot", "carl-bot"}

// sayOldThenNew gives each bot of sweptBots an old turn and, 20 days later,
// a new one; ada-busy has an open task, and ada-straddle's old call is
// answered only in the new days.
func (w retentionWorld) sayOldThenNew() {
	w.t.Helper()

	for _, b := range sweptBots {
		w.say(b, turn("old")...)
	}
	w.say("ada-straddle", userSays("old"), botCalls("call-slow"))
	w.commit(func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateTask(ctx, port.TaskRecord{ID: "task-busy", Bot: "ada-busy", Status: port.TaskStatus{State: port.TaskWorking}, Origin: port.OriginChat, CreatedAt: time.Now()})
	})

	time.Sleep(20 * day)
	for _, b := range sweptBots {
		w.say(b, turn("new")...)
	}
	w.say("ada-straddle", toolAnswers("call-slow"), botSays("late"), userSays("new"))
}

// checkSweptOnce checks what sayOldThenNew left after the old turns turned
// 30 days old: team-a's idle bots keep the new turn alone, every other bot
// keeps all, and team-a's stream logs the one sweep that dropped anything.
func (w retentionWorld) checkSweptOnce() {
	t := w.t
	t.Helper()

	newTurn := firstTexts(turn("new"))
	oldAndNew := append(firstTexts(turn("old")), newTurn...)
	for b, want := range map[port.BotID][]string{
		"ada-bot": newTurn, "grace-chat": newTurn, "ada-busy": oldAndNew, "bob-bot": oldAndNew, "carl-bot": oldAndNew,
		"ada-straddle": {"old", "assistant", "tool", "late", "new"},
	} {
		msgs := w.transcript(b)
		sameStrings(t, string(b)+"'s transcript", firstTexts(msgs), want)
		checkWhole(t, b, msgs)
	}

	for b, want := range map[port.BotID]int{"ada-bot": 1, "grace-chat": 1, "ada-busy": 2, "bob-bot": 2, "carl-bot": 2, "ada-straddle": 1} {
		if got := len(w.stream("bot/" + string(b))); got != want {
			t.Errorf("%s keeps %d events, want %d", b, got, want)
		}
	}

	w.checkLoggedOneSweep()
}

// checkLoggedOneSweep checks that team-a's stream logs the one sweep that
// dropped anything, with its counts, and team-b's logs none.
func (w retentionWorld) checkLoggedOneSweep() {
	t := w.t
	t.Helper()

	logged := w.stream(port.TeamStream("team-a"))
	if len(logged) != 1 || logged[0].Kind != port.KindRetentionSwept {
		t.Fatalf("team-a's stream holds %d events, want one %s", len(logged), port.KindRetentionSwept)
	}

	var swept port.RetentionSwept
	if err := json.Unmarshal(logged[0].Payload, &swept); err != nil {
		t.Fatal(err)
	}
	if swept.Messages != 8 || swept.Events != 3 {
		t.Errorf("the sweep logged %+v, want 8 messages and 3 events", swept)
	}

	if n := len(w.stream(port.TeamStream("team-b"))); n != 0 {
		t.Errorf("team-b's stream holds %d events, want none", n)
	}
}

// TestRetention_sweepsDaily: once a day the sweep drops, from every bot of
// team-a's members, the chat with a Team Bot included, the messages and
// bot events older than 30 days, cutting only before a user message; it
// skips a bot with an open task, keeps team-b's and carl's data, and logs
// one retention.swept on team-a's stream for each sweep that dropped
// anything.
func TestRetention_sweepsDaily(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRetentionWorld(t)
		w.sayOldThenNew()

		r := app.NewRetention(w.repo, false)
		r.Start(t.Context())
		defer r.Stop()

		synctest.Wait()
		if events := w.stream(port.TeamStream("team-a")); len(events) != 0 {
			t.Fatalf("a sweep before any message was 30 days old logged %d events", len(events))
		}

		time.Sleep(11 * day)
		synctest.Wait()
		w.checkSweptOnce()
	})
}

// receives gives bot, of owner, a Slack channel and, for "first", two
// messages received now, one that a task took up and one that waits; for
// "later" it adds one more that waits.
func (w retentionWorld) receives(bot port.BotID, owner port.AccountID, when string) {
	w.t.Helper()

	chn := port.ChannelID("chn-" + string(bot))
	received := func(id string) port.ChannelMessage {
		return port.ChannelMessage{
			ID: port.ChannelMessageID(id + "-" + string(bot)), Channel: chn, ExternalID: id, From: "Mallory",
			Text: port.UntrustedText("Book the room, " + id), ReplyTo: port.ChannelAddress{Conversation: "D0ADA"}, ReceivedAt: time.Now(),
		}
	}

	w.commit(func(ctx context.Context, tx port.RepoTx) error {
		if when == "later" {
			return tx.ReceiveChannelMessage(ctx, received("later"))
		}

		task := port.TaskRecord{ID: port.TaskID("task-" + string(bot)), Bot: bot, Status: port.TaskStatus{State: port.TaskDone}, Origin: port.OriginBackground, CreatedAt: time.Now()}
		rec := port.ChannelRecord{Owner: owner, Channel: port.Channel{
			ID: chn, Bot: bot, Spec: port.SlackChannel{AppToken: "app", BotToken: "bot"}, Enabled: true, State: port.ChannelReady,
			CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}}

		return errors.Join(
			tx.CreateChannel(ctx, rec), tx.CreateTask(ctx, task),
			tx.ReceiveChannelMessage(ctx, received("taken")), tx.ReceiveChannelMessage(ctx, received("waiting")),
			tx.TakeUpChannelMessage(ctx, received("taken").ID, task.ID),
		)
	})
}

// channelMessagesOf returns the IDs of the messages waiting on bot's
// channels, and whether the message its task took up is stored.
func (w retentionWorld) channelMessagesOf(bot port.BotID) (waiting []port.ChannelMessageID, takenUp bool) {
	w.t.Helper()

	w.commit(func(ctx context.Context, tx port.RepoTx) error {
		msgs, err := tx.WaitingChannelMessages(ctx, bot)
		for _, m := range msgs {
			waiting = append(waiting, m.ID)
		}

		_, taken := tx.ChannelMessageOfTask(ctx, port.TaskID("task-"+string(bot)))
		takenUp = taken == nil

		return err
	})

	return waiting, takenUp
}

// checkChannelMessagesSwept checks what the channel messages of
// TestRetention_dropsChannelMessagesWithTheTranscript left: the idle bot of
// team-a keeps the message of the period alone, the busy bot and team-b's
// keep all, and team-a's stream logs one sweep of the two messages dropped.
func (w retentionWorld) checkChannelMessagesSwept() {
	t := w.t
	t.Helper()

	for bot, want := range map[port.BotID]struct {
		waiting []port.ChannelMessageID
		takenUp bool
	}{
		"ada-bot":  {[]port.ChannelMessageID{"later-ada-bot"}, false},
		"ada-busy": {[]port.ChannelMessageID{"waiting-ada-busy", "later-ada-busy"}, true},
		"bob-bot":  {[]port.ChannelMessageID{"waiting-bob-bot", "later-bob-bot"}, true},
	} {
		waiting, takenUp := w.channelMessagesOf(bot)
		if !slices.Equal(waiting, want.waiting) || takenUp != want.takenUp {
			t.Errorf("%s keeps waiting %v and a taken-up message %v, want %v and %v", bot, waiting, takenUp, want.waiting, want.takenUp)
		}
	}

	logged := w.stream(port.TeamStream("team-a"))

	var swept port.RetentionSwept
	if len(logged) != 1 || json.Unmarshal(logged[0].Payload, &swept) != nil || swept.Messages != 2 {
		t.Errorf("team-a's stream logs %d events, the sweep %+v, want one sweep of 2 messages", len(logged), swept)
	}
}

// TestRetention_dropsChannelMessagesWithTheTranscript: a sweep deletes the
// messages a bot's channels received before the period, taken up or still
// waiting, since they keep the senders and texts the transcript's copies
// hold, and counts them among the messages it logs. A message of the
// period, a bot of a team that keeps its messages and a bot with a task
// under way keep theirs.
func TestRetention_dropsChannelMessagesWithTheTranscript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRetentionWorld(t)
		owners := map[port.BotID]port.AccountID{"ada-bot": "ada", "ada-busy": "ada", "bob-bot": "bob"}

		for bot, owner := range owners {
			w.receives(bot, owner, "first")
		}

		w.commit(func(ctx context.Context, tx port.RepoTx) error {
			return tx.CreateTask(ctx, port.TaskRecord{ID: "task-busy", Bot: "ada-busy", Status: port.TaskStatus{State: port.TaskWorking}, Origin: port.OriginChat, CreatedAt: time.Now()})
		})

		time.Sleep(20 * day)

		for bot, owner := range owners {
			w.receives(bot, owner, "later")
		}

		time.Sleep(11 * day)

		if err := app.NewRetention(w.repo, false).Sweep(t.Context(), time.Now()); err != nil {
			t.Fatalf("Sweep: %v", err)
		}

		w.checkChannelMessagesSwept()
	})
}

// attend stores an attention of bot's raised at raised, ended as resolved at
// that time when ended is set, and open otherwise.
func (w retentionWorld) attend(bot port.BotID, id port.AttentionID, raised time.Time, ended bool) {
	w.t.Helper()

	a := port.Attention{
		ID: id, Bot: bot, Kind: port.AttentionApproval, Subject: "apr-" + string(id), Title: string(bot) + " needs your approval: Send an email",
		Body: "To ada@example.com", Stage: port.StageNotified, RaisedAt: raised, NextAt: raised.Add(time.Minute),
	}

	w.commit(func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.CreateAttention(ctx, a); err != nil || !ended {
			return err
		}

		return tx.EndAttention(ctx, id, port.AttentionEnd{Outcome: port.AttentionResolved, At: raised})
	})
}

// attention reports whether storage still holds attention id.
func (w retentionWorld) attention(id port.AttentionID) bool {
	w.t.Helper()

	err := w.repo.Tx(w.t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		_, err := tx.Attention(ctx, id)

		return err
	})
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		w.t.Fatalf("Attention %s: %v", id, err)
	}

	return err == nil
}

// TestRetention_dropsTheAttentionsThatEndedBeforeTheCutoff: the words of an
// attention are the words of a bot's answer or card, so the sweep drops, from
// the bots of team-a's members, those that ended and were raised more than
// 30 days ago, and keeps a newer one, an open one however old, and the
// attentions of team-b's bot, whose team keeps its data.
func TestRetention_dropsTheAttentionsThatEndedBeforeTheCutoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRetentionWorld(t)
		w.attend("ada-bot", "old-ended", time.Now(), true)
		w.attend("grace-chat", "old-chat-ended", time.Now(), true)
		w.attend("ada-bot", "old-open", time.Now(), false)
		w.attend("bob-bot", "old-kept-by-its-team", time.Now(), true)

		time.Sleep(25 * day)
		w.attend("ada-bot", "new-ended", time.Now(), true)

		time.Sleep(10 * day)
		if err := app.NewRetention(w.repo, false).Sweep(t.Context(), time.Now()); err != nil {
			t.Fatalf("Sweep: %v", err)
		}

		for id, want := range map[port.AttentionID]bool{
			"old-ended": false, "old-chat-ended": false, "old-open": true, "old-kept-by-its-team": true, "new-ended": true,
		} {
			if got := w.attention(id); got != want {
				t.Errorf("attention %s stored after the sweep: %v, want %v", id, got, want)
			}
		}
	})
}

// TestRetention_keepsWhatTheExportHasNotRead: with the telemetry export on,
// an old event after the export cursor stays; with it off, every old event
// goes.
func TestRetention_keepsWhatTheExportHasNotRead(t *testing.T) {
	for _, exported := range []bool{true, false} {
		t.Run(fmt.Sprintf("exported=%v", exported), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRetentionWorld(t)
				w.say("ada-bot", turn("first")...)
				w.say("ada-bot", turn("second")...)

				events := w.stream("bot/ada-bot")
				w.commit(func(ctx context.Context, tx port.RepoTx) error { return tx.SetExportCursor(ctx, events[0].Seq) })

				time.Sleep(31 * day)
				if err := app.NewRetention(w.repo, exported).Sweep(t.Context(), time.Now()); err != nil {
					t.Fatalf("Sweep: %v", err)
				}

				want := 0
				if exported {
					want = 1
				}
				if got := w.stream("bot/ada-bot"); len(got) != want || want == 1 && got[0].ID != events[1].ID {
					t.Errorf("the bot keeps %d events, want %d: the one after the cursor when exported", len(got), want)
				}
			})
		})
	}
}

func (w retentionWorld) put(data string) port.BlobRef {
	w.t.Helper()

	ref, err := w.repo.PutBlob(w.t.Context(), []byte(data))
	if err != nil {
		w.t.Fatalf("PutBlob: %v", err)
	}

	return ref
}

func (w retentionWorld) stored(ref port.BlobRef) bool {
	w.t.Helper()

	_, err := w.repo.BlobSize(w.t.Context(), ref)
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		w.t.Fatalf("BlobSize: %v", err)
	}

	return err == nil
}

// TestRetention_deletesImagesOnlyDroppedMessagesNamed: the sweep forgets an
// image only dropped messages showed and deletes its bytes, keeps a kept
// image a recent message shows, and keeps a blob nothing names while a
// task that has not ended holds it, or for a day after its put.
func TestRetention_deletesImagesOnlyDroppedMessagesNamed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRetentionWorld(t)
		gone, shown := w.put("old screenshot"), w.put("screenshot shown again")
		w.say("ada-bot", userSays("look", gone, shown), botSays("seen"))
		w.commit(func(ctx context.Context, tx port.RepoTx) error {
			return errors.Join(tx.KeepImage(ctx, "ada", gone), tx.KeepImage(ctx, "ada", shown))
		})

		time.Sleep(20 * day)
		w.say("ada-bot", userSays("look again", shown))
		w.commit(func(ctx context.Context, tx port.RepoTx) error {
			return tx.CreateTask(ctx, port.TaskRecord{ID: "task-carl", Bot: "carl-bot", Status: port.TaskStatus{State: port.TaskWorking}, Origin: port.OriginBackground, CreatedAt: time.Now()})
		})
		time.Sleep(time.Hour)
		duringTask, stray := w.put("made by a call of carl's task"), w.put("put while carl's task was open, by none of its calls")
		w.commit(func(ctx context.Context, tx port.RepoTx) error { return tx.HoldBlobs(ctx, "task-carl", duringTask) })

		time.Sleep(11*day - 12*time.Hour)
		fresh := w.put("put half a day before the sweep")
		time.Sleep(11 * time.Hour)

		r := app.NewRetention(w.repo, false)
		if err := r.Sweep(t.Context(), time.Now()); err != nil {
			t.Fatalf("Sweep: %v", err)
		}

		has := func(ref port.BlobRef) bool {
			var kept bool
			w.commit(func(ctx context.Context, tx port.RepoTx) error {
				var err error
				kept, err = tx.HasImage(ctx, "ada", ref)

				return err
			})

			return kept
		}

		for name, c := range map[string]struct {
			ref        port.BlobRef
			stored, as bool
		}{
			"the image only dropped messages showed": {gone, false, false},
			"the image a recent message shows":       {shown, true, true},
			"the blob of an open task":               {duringTask, true, false},
			"a blob put while a task was open":       {stray, false, false},
			"the blob put half a day ago":            {fresh, true, false},
		} {
			if got := w.stored(c.ref); got != c.stored {
				t.Errorf("%s stored = %v, want %v", name, got, c.stored)
			}
			if got := has(c.ref); got != c.as {
				t.Errorf("%s kept as ada's image = %v, want %v", name, got, c.as)
			}
		}

		w.commit(func(ctx context.Context, tx port.RepoTx) error {
			return tx.SetTaskStatus(ctx, "task-carl", port.TaskStatus{State: port.TaskDone})
		})
		time.Sleep(12 * time.Hour)
		fresher := w.put("put half a day before the next sweep")
		time.Sleep(12 * time.Hour)
		if err := r.Sweep(t.Context(), time.Now()); err != nil {
			t.Fatalf("Sweep: %v", err)
		}

		if w.stored(duringTask) || w.stored(fresh) {
			t.Errorf("once carl's task ended, its blob stored = %v and the day-old one %v, want both gone", w.stored(duringTask), w.stored(fresh))
		}
		if !w.stored(fresher) {
			t.Error("a blob put half a day before the sweep, with no task open, was deleted")
		}
	})
}

// TestRetention_aTaskUnderWayShieldsNoOtherBlob: a blob that nothing names
// goes once it is a day old, however long a task of another bot has been
// open: the task holds back its own blobs only, not every blob put since it
// started.
func TestRetention_aTaskUnderWayShieldsNoOtherBlob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRetentionWorld(t)
		w.commit(func(ctx context.Context, tx port.RepoTx) error {
			return tx.CreateTask(ctx, port.TaskRecord{ID: "task-carl", Bot: "carl-bot", Status: port.TaskStatus{State: port.TaskWaiting}, Origin: port.OriginChat, CreatedAt: time.Now()})
		})

		time.Sleep(20 * day)
		stray := w.put("put by no call of carl's task")
		time.Sleep(2 * day)

		if err := app.NewRetention(w.repo, false).Sweep(t.Context(), time.Now()); err != nil {
			t.Fatalf("Sweep: %v", err)
		}

		if w.stored(stray) {
			t.Error("a blob nothing names, two days old, was kept because carl's task has been open for 22 days")
		}
	})
}

// TestRetention_noTeamSweepsNothing: on a server whose teams keep their
// messages, no sweep drops a message, an event or a blob, however old.
func TestRetention_noTeamSweepsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRetentionWorld(t)
		policy := port.DefaultTeamPolicy
		w.commit(func(ctx context.Context, tx port.RepoTx) error {
			return tx.UpdateTeam(ctx, port.Team{ID: "team-a", Name: "A", Policy: policy})
		})
		orphan := w.put("nothing names this")
		w.say("ada-bot", turn("old")...)

		time.Sleep(400 * day)
		if err := app.NewRetention(w.repo, false).Sweep(t.Context(), time.Now()); err != nil {
			t.Fatalf("Sweep: %v", err)
		}

		if n := len(w.transcript("ada-bot")); n != 4 {
			t.Errorf("ada-bot keeps %d messages, want 4", n)
		}
		if n := len(w.stream("bot/ada-bot")); n != 1 {
			t.Errorf("ada-bot keeps %d events, want 1", n)
		}
		if !w.stored(orphan) {
			t.Error("a blob was deleted on a server where no team deletes messages")
		}
	})
}

// boundRepo counts, in each transaction the sweep opens, the bots whose
// open task it checks, and the transcripts it decodes, by bot.
type boundRepo struct {
	*memrepo.Repo

	// failOn is the bot whose transcript read fails, if any.
	failOn port.BotID

	mu sync.Mutex
	// +checklocks:mu
	botsPerTx []int
	// +checklocks:mu
	decoded []port.BotID
}

type boundTx struct {
	port.RepoTx

	repo *boundRepo
	bots *int
}

func (r *boundRepo) Tx(ctx context.Context, fn func(ctx context.Context, tx port.RepoTx) error) error {
	var bots int

	err := r.Repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return fn(ctx, boundTx{RepoTx: tx, repo: r, bots: &bots})
	})

	r.mu.Lock()
	r.botsPerTx = append(r.botsPerTx, bots)
	r.mu.Unlock()

	return err
}

func (tx boundTx) OpenTask(ctx context.Context, bot port.BotID) (port.TaskRecord, error) {
	*tx.bots++

	return tx.RepoTx.OpenTask(ctx, bot)
}

func (tx boundTx) Transcript(ctx context.Context, bot port.BotID) ([]port.Message, error) {
	tx.repo.mu.Lock()
	tx.repo.decoded = append(tx.repo.decoded, bot)
	tx.repo.mu.Unlock()

	if bot == tx.repo.failOn {
		return nil, port.ErrUnavailable
	}

	return tx.RepoTx.Transcript(ctx, bot)
}

// TestRetention_holdsStorageOneBotAtATime: storage serves one transaction
// at a time, so the sweep takes each bot in a transaction of its own, and
// decodes the transcript only of a bot whose first message is old enough
// to go; it still sweeps as TestRetention_sweepsDaily says.
func TestRetention_holdsStorageOneBotAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRetentionWorld(t)
		w.sayOldThenNew()
		time.Sleep(11 * day)

		repo := &boundRepo{Repo: w.repo}
		mustDo(t, "Sweep", app.NewRetention(repo, false).Sweep(t.Context(), time.Now()))
		w.checkSweptOnce()

		mustDo(t, "Sweep", app.NewRetention(repo, false).Sweep(t.Context(), time.Now()))

		repo.mu.Lock()
		defer repo.mu.Unlock()

		if most := slices.Max(repo.botsPerTx); most != 1 {
			t.Errorf("a transaction of the sweep took %d bots, want one", most)
		}

		// ada-straddle keeps its old call, answered only in the new days,
		// so each sweep reads it again; ada-busy's open task skips it.
		want := []port.BotID{"ada-bot", "ada-straddle", "ada-straddle", "grace-chat"}
		if got := slices.Sorted(slices.Values(repo.decoded)); !slices.Equal(got, want) {
			t.Errorf("the sweeps decoded the transcripts of %v, want only those whose first message is old: %v", got, want)
		}
	})
}

// TestRetention_logsWhatItDroppedBeforeAFailure: each bot's drop commits on
// its own, so when a later bot's sweep fails, the team's audit log still
// records what the bots before it dropped, and the sweep reports the
// failure.
func TestRetention_logsWhatItDroppedBeforeAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRetentionWorld(t)
		w.sayOldThenNew()
		time.Sleep(11 * day)

		repo := &boundRepo{Repo: w.repo, failOn: "grace-chat"}
		if err := app.NewRetention(repo, false).Sweep(t.Context(), time.Now()); err == nil {
			t.Fatal("the sweep with a failing bot reported no failure")
		}

		if got := firstTexts(w.transcript("ada-bot")); !slices.Equal(got, firstTexts(turn("new"))) {
			t.Fatalf("ada-bot keeps %v, want the new turn alone", got)
		}

		logged := w.stream(port.TeamStream("team-a"))
		if len(logged) != 1 || logged[0].Kind != port.KindRetentionSwept {
			t.Fatalf("team-a's stream holds %d events, want one %s for the drops that committed", len(logged), port.KindRetentionSwept)
		}

		var swept port.RetentionSwept
		if err := json.Unmarshal(logged[0].Payload, &swept); err != nil || swept.Messages == 0 {
			t.Errorf("the sweep logged %+v, %v; want ada's dropped messages", swept, err)
		}
	})
}
