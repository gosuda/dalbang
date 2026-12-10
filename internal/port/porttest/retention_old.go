package porttest

import (
	"context"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// checkDropChannelMessages: the drop takes the messages of the bot's
// channels that a task took up before the cutoff, and keeps a newer one, one
// that still waits, and every message of another bot's channel.
func checkDropChannelMessages(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	other := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(other))
	commit(t, repo, createChannel(newSlackChannel("chn-1", bot)))
	commit(t, repo, createChannel(newSlackChannel("chn-2", other)))

	messages := []port.ChannelMessage{
		newChannelMessage("cmsg-old", "chn-1", "Ev1", created),
		newChannelMessage("cmsg-waiting", "chn-1", "Ev2", created),
		newChannelMessage("cmsg-new", "chn-1", "Ev3", created.Add(2*time.Hour)),
		newChannelMessage("cmsg-other", "chn-2", "Ev1", created),
	}

	for _, m := range messages {
		commit(t, repo, receive(m))
	}

	for _, taken := range []struct {
		task    port.TaskID
		bot     port.BotID
		message port.ChannelMessageID
	}{{"task-old", bot.ID, "cmsg-old"}, {"task-new", bot.ID, "cmsg-new"}, {"task-other", other.ID, "cmsg-other"}} {
		commit(t, repo, createTask(newTask(taken.task, taken.bot, port.TaskDone)))
		commit(t, repo, takeUp(taken.message, taken.task))
	}

	dropped := read(t, repo, func(ctx context.Context, tx port.RepoTx) (int, error) {
		return tx.DropChannelMessages(ctx, bot.ID, created.Add(time.Hour))
	})
	equal(t, "channel messages dropped", dropped, 1)

	messageOf := func(task port.TaskID) func(ctx context.Context, tx port.RepoTx) (port.ChannelMessage, error) {
		return func(ctx context.Context, tx port.RepoTx) (port.ChannelMessage, error) {
			return tx.ChannelMessageOfTask(ctx, task)
		}
	}

	failsWith(t, repo, port.ErrNotFound, onlyErr(messageOf("task-old")))
	equal(t, "the newer message", read(t, repo, messageOf("task-new")).ID, "cmsg-new")
	equal(t, "the other bot's message", read(t, repo, messageOf("task-other")).ID, "cmsg-other")
	deepEqual(t, "waiting after the drop", read(t, repo, waitingOf(bot.ID)), []port.ChannelMessage{messages[1]})
}

// checkDropEndedAttentions: the drop takes the bot's attentions that ended
// before the cutoff, and keeps one that ended later, an open one, and every
// attention of another bot.
func checkDropEndedAttentions(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	other := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(other))

	for _, a := range []struct {
		id    port.AttentionID
		bot   port.BotID
		ended time.Time
	}{
		{"att-old", bot.ID, created.Add(time.Minute)},
		{"att-late", bot.ID, created.Add(2 * time.Hour)},
		{"att-open", bot.ID, time.Time{}},
		{"att-other", other.ID, created.Add(time.Minute)},
	} {
		commit(t, repo, createAttention(newAttention(a.id, a.bot, port.AttentionApproval, created)))

		if !a.ended.IsZero() {
			commit(t, repo, endAttention(a.id, port.AttentionEnd{Outcome: port.AttentionResolved, At: a.ended}))
		}
	}

	dropped := read(t, repo, func(ctx context.Context, tx port.RepoTx) (int, error) {
		return tx.DropEndedAttentions(ctx, bot.ID, created.Add(time.Hour))
	})
	equal(t, "attentions dropped", dropped, 1)

	failsWith(t, repo, port.ErrNotFound, onlyErr(attentionOf("att-old")))

	for _, id := range []port.AttentionID{"att-late", "att-open", "att-other"} {
		equal(t, "a kept attention", read(t, repo, attentionOf(id)).ID, id)
	}
}
