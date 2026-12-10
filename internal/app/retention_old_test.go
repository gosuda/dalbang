package app_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/port"
)

// oldInbox gives bot a Slack channel, the message "cmsg-<bot>" that a
// finished task took up, a waiting message, an attention that ended and one
// still open, all stamped now.
func (w retentionWorld) oldInbox(bot port.BotID, owner port.AccountID) {
	w.t.Helper()

	now := time.Now()
	channel := port.ChannelID("chn-" + string(bot))
	slack := port.ChannelRecord{Owner: owner, Channel: port.Channel{
		ID: channel, Bot: bot, Spec: port.SlackChannel{AppToken: "item-app", BotToken: "item-bot"}, Enabled: true,
		State: port.ChannelReady, CreatedAt: now, UpdatedAt: now,
	}}
	received := func(id port.ChannelMessageID, external string) port.ChannelMessage {
		return port.ChannelMessage{
			ID: id, Channel: channel, ExternalID: external, From: "Grace", Text: "Are you there?",
			ReplyTo: port.ChannelAddress{Conversation: "D0ADA"}, ReceivedAt: now,
		}
	}
	attention := func(id port.AttentionID) port.Attention {
		return port.Attention{
			ID: id, Bot: bot, Kind: port.AttentionApproval, Subject: "apr-" + string(id), Title: "Dal needs your approval",
			Stage: port.StageNotified, RaisedAt: now, NextAt: now.Add(time.Minute),
		}
	}

	w.commit(func(ctx context.Context, tx port.RepoTx) error {
		task := port.TaskID("task-" + string(bot))

		return errors.Join(
			tx.CreateChannel(ctx, slack),
			tx.ReceiveChannelMessage(ctx, received("cmsg-"+port.ChannelMessageID(bot), "Ev1")),
			tx.ReceiveChannelMessage(ctx, received("cmsg-waiting-"+port.ChannelMessageID(bot), "Ev2")),
			tx.CreateTask(ctx, port.TaskRecord{ID: task, Bot: bot, Status: port.TaskStatus{State: port.TaskDone}, Origin: port.OriginBackground, CreatedAt: now}),
			tx.TakeUpChannelMessage(ctx, "cmsg-"+port.ChannelMessageID(bot), task),
			tx.CreateAttention(ctx, attention("att-ended-"+port.AttentionID(bot))),
			tx.EndAttention(ctx, "att-ended-"+port.AttentionID(bot), port.AttentionEnd{Outcome: port.AttentionResolved, At: now}),
			tx.CreateAttention(ctx, attention("att-open-"+port.AttentionID(bot))),
		)
	})
}

// inbox is what a bot still holds of oldInbox: the message a task took up,
// the waiting one, the attention that ended and the open one.
type inbox struct{ taken, waiting, ended, open bool }

// kept reads what bot still holds of oldInbox.
func (w retentionWorld) kept(bot port.BotID) inbox {
	w.t.Helper()

	var held inbox

	w.commit(func(ctx context.Context, tx port.RepoTx) error {
		present := func(err error) bool {
			if err != nil && !errors.Is(err, port.ErrNotFound) {
				w.t.Errorf("read what bot %s holds: %v", bot, err)
			}

			return err == nil
		}

		_, err := tx.ChannelMessageOfTask(ctx, "task-"+port.TaskID(bot))
		held.taken = present(err)

		queued, err := tx.WaitingChannelMessages(ctx, bot)
		held.waiting = len(queued) == 1 && present(err)

		_, err = tx.Attention(ctx, "att-ended-"+port.AttentionID(bot))
		held.ended = present(err)

		_, err = tx.Attention(ctx, "att-open-"+port.AttentionID(bot))
		held.open = present(err)

		return nil
	})

	return held
}

// TestRetention_dropsWhatChannelsReceivedAndAttentionsEnded: a sweep of a
// team that deletes after 30 days drops, from its members' bots, the
// messages their channels received that a task took up, and the attentions
// that ended, which hold the words of messages. It keeps a message that
// waits, an attention that is open, and everything of a bot outside the
// team.
func TestRetention_dropsWhatChannelsReceivedAndAttentionsEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRetentionWorld(t)
		w.oldInbox("ada-bot", "ada")
		w.oldInbox("bob-bot", "bob")

		time.Sleep(31 * day)

		if err := app.NewRetention(w.repo, false).Sweep(t.Context(), time.Now()); err != nil {
			t.Fatalf("Sweep: %v", err)
		}

		if got, want := w.kept("ada-bot"), (inbox{waiting: true, open: true}); got != want {
			t.Errorf("ada-bot of the team that deletes keeps %+v, want %+v", got, want)
		}

		if got, want := w.kept("bob-bot"), (inbox{true, true, true, true}); got != want {
			t.Errorf("bob-bot of the team that keeps keeps %+v, want %+v", got, want)
		}
	})
}
