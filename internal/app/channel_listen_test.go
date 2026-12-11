package app_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// slackMessage is a direct message to the app's bot user.
func slackMessage() port.ChannelInbound {
	return port.ChannelInbound{
		ExternalID: "1733822400." + rand.Text()[:6], From: "Grace", Text: "Are you there?",
		ReplyTo: port.ChannelAddress{Conversation: "D024BE91L"}, ReceivedAt: time.Now(),
	}
}

// listening reports whether a listener on the Slack channel takes a
// message within a minute.
func (c *chans) listening() bool {
	c.t.Helper()

	ctx, cancel := context.WithTimeout(c.t.Context(), time.Minute)
	defer cancel()

	return c.slack.Deliver(ctx, slackMessage()) == nil
}

// stateOf returns channel id as stored.
func (c *chans) stateOf(id port.ChannelID) port.Channel {
	c.t.Helper()

	all, err := c.app.ListChannels(c.t.Context(), c.p)
	if err != nil {
		c.t.Fatalf("ListChannels: %v", err)
	}

	for _, ch := range all {
		if ch.ID == id {
			return ch
		}
	}

	c.t.Fatalf("channel %s is not stored", id)

	return port.Channel{}
}

// TestDispatch_startsATaskWhoseStartWasCut: a message whose task was
// stored while the bot's last runner exited, and whose start ended with
// its caller, is answered once that runner has exited.
func TestDispatch_startsATaskWhoseStartWasCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChans(t)
		c.model.Script(model.Text("Seen."))
		teams := c.create(c.teamsInput())

		release := app.HoldExitingRunner(c.app, c.bot.ID)
		ctx, cancel := context.WithCancel(t.Context())

		var posting sync.WaitGroup

		posting.Go(func() {
			_ = c.app.ReceiveTeamsActivity(ctx, teams.ID, "Bearer "+c.teams.Token, activity("act-1", "Mallory", "Hello"))
		})
		synctest.Wait()
		cancel()
		posting.Wait()
		release(t.Context())
		synctest.Wait()

		started := c.tasksStarted()
		if len(started) != 1 {
			t.Fatalf("%d tasks started, want 1", len(started))
		}

		if got := c.status(started[0].Task); got.State != port.TaskDone {
			t.Errorf("the message's task is %s, want done", got.State)
		}
	})
}

// TestChannelUpdate_restartsTheListenerThoughTheCallerLeaves: an update is
// stored before its check, so the listener follows it even when the caller
// goes away while Slack is slow to answer the check: a disabled channel's
// listener stops, and a new channel's starts.
func TestChannelUpdate_restartsTheListenerThoughTheCallerLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChans(t)
		in := c.slackInput()
		ch := c.create(in)
		c.startChannels()
		synctest.Wait()

		off := in
		off.Enabled = false

		c.slack.Hold()

		ctx, cancel := context.WithCancel(t.Context())

		var updating sync.WaitGroup

		updating.Go(func() { _, _ = c.app.UpdateChannel(ctx, c.p, ch.ID, off) })
		synctest.Wait()
		cancel()
		synctest.Wait()
		c.slack.Release()
		updating.Wait()

		if c.stateOf(ch.ID).Enabled {
			t.Fatal("the update was not stored")
		}

		if c.listening() {
			t.Error("the disabled channel's listener still takes messages")
		}
	})
}

// TestChannelCreate_listensThoughTheCallerLeaves: a channel made while the
// caller goes away during its check still gets its listener and a state.
func TestChannelCreate_listensThoughTheCallerLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChans(t)
		in := c.slackInput()
		c.startChannels()
		c.slack.Hold()

		ctx, cancel := context.WithCancel(t.Context())

		var (
			creating sync.WaitGroup
			err      error
		)

		creating.Go(func() { _, err = c.app.CreateChannel(ctx, c.p, c.bot.ID, in) })
		synctest.Wait()
		cancel()
		synctest.Wait()
		c.slack.Release()
		creating.Wait()

		if err != nil {
			t.Fatalf("CreateChannel whose caller left during the check: %v, want the channel stored and checked", err)
		}

		synctest.Wait()

		if !c.listening() {
			t.Error("the new channel has no listener")
		}
	})
}

// TestSlackChannel_failsWhileNoConnectionOpens: a Slack channel whose
// connection cannot open again is failed, unreachable, with a
// channel.state_changed, and ready again once one opens.
func TestSlackChannel_failsWhileNoConnectionOpens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChans(t)
		ch := c.create(c.slackInput())
		c.startChannels()
		synctest.Wait()

		c.slack.Fail(port.ErrUnavailable)
		synctest.Wait()

		if got := c.stateOf(ch.ID); got.State != port.ChannelFailed || got.Problem != port.ProblemChannelUnreachable {
			t.Fatalf("a channel whose connection cannot open is %s %q, want failed unreachable", got.State, got.Problem)
		}

		c.slack.Fail(nil)
		time.Sleep(time.Second)
		synctest.Wait()

		if got := c.stateOf(ch.ID); got.State != port.ChannelReady {
			t.Fatalf("a channel whose connection opened again is %s, want ready", got.State)
		}

		want := []port.ChannelStateChanged{
			{Channel: ch.ID, Kind: port.ChannelSlack, State: port.ChannelFailed, Problem: port.ProblemChannelUnreachable},
			{Channel: ch.ID, Kind: port.ChannelSlack, State: port.ChannelReady},
		}
		if got := c.stateChanges(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Errorf("state changes %+v, want %+v", got, want)
		}
	})
}

// TestChannelTest_keepsAHealthyConnection: a Test of a ready channel whose
// listener runs leaves its connection open.
func TestChannelTest_keepsAHealthyConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChans(t)
		ch := c.create(c.slackInput())
		c.startChannels()
		synctest.Wait()

		opened := c.slack.Connections()

		for range 3 {
			if _, err := c.app.TestChannel(t.Context(), c.p, ch.ID); err != nil {
				t.Fatalf("TestChannel: %v", err)
			}
		}

		synctest.Wait()

		if got := c.slack.Connections(); got != opened {
			t.Errorf("%d connections after three Tests of a healthy channel, want %d", got, opened)
		}
	})
}

// TestChannelTest_restartsNoListenerItWouldFail: Tests of a failed channel
// whose service still fails each check it once and restart no listener,
// which would only sign in and fail again.
func TestChannelTest_restartsNoListenerItWouldFail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChans(t)
		ch := c.create(c.slackInput())
		c.startChannels()
		synctest.Wait()

		c.slack.Fail(port.ErrUnavailable)
		synctest.Wait()

		checks := c.slack.Checks()

		for range 3 {
			if _, err := c.app.TestChannel(t.Context(), c.p, ch.ID); err != nil {
				t.Fatalf("TestChannel: %v", err)
			}
		}

		synctest.Wait()

		if got := c.slack.Checks() - checks; got != 3 {
			t.Errorf("three Tests of a channel Slack fails made %d checks, want 3: one each, and no listener restarted", got)
		}
	})
}

// TestChannel_disabledTakesNoMessage: a message that reaches a channel
// stored as disabled is dropped, not stored, and starts no task.
func TestChannel_disabledTakesNoMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChans(t)
		ch := c.create(c.slackInput())
		c.startChannels()
		synctest.Wait()

		if err := c.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			rec, err := tx.Channel(ctx, ch.ID)
			if err != nil {
				return err
			}

			rec.Channel.Enabled = false

			return tx.UpdateChannel(ctx, rec)
		}); err != nil {
			t.Fatalf("disable the channel in storage: %v", err)
		}

		if err := c.slack.Deliver(t.Context(), slackMessage()); err != nil {
			t.Fatalf("Deliver: %v, want the message acknowledged and dropped", err)
		}

		synctest.Wait()

		if n, started := len(c.waiting()), len(c.tasksStarted()); n != 0 || started != 0 {
			t.Errorf("%d messages wait and %d tasks started on a disabled channel, want none", n, started)
		}
	})
}

// TestVaultItem_changeStopsTheListenerUsingIt: deleting or changing a vault
// item a channel signs in with restarts its listener on what the vault now
// holds, so no listener keeps the old token.
func TestVaultItem_changeStopsTheListenerUsingIt(t *testing.T) {
	for _, change := range []string{"delete", "update"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newChans(t)
				in := c.slackInput()
				ch := c.create(in)
				c.startChannels()
				synctest.Wait()

				item := in.Spec.(port.SlackChannel).AppToken

				var err error
				if change == "delete" {
					err = c.app.DeleteVaultItem(t.Context(), c.p, item)
				} else {
					_, err = c.app.UpdateVaultItem(t.Context(), c.p, item, secureValue("Slack app token", "https://slack.com", rand.Text()))
				}

				if err != nil {
					t.Fatalf("%s the app token item: %v", change, err)
				}

				synctest.Wait()

				if c.listening() {
					t.Errorf("after the %s, the listener still takes messages with the old token", change)
				}

				if got := c.stateOf(ch.ID); got.State != port.ChannelFailed {
					t.Errorf("after the %s, the channel is %s, want failed", change, got.State)
				}
			})
		})
	}
}

// TestMailbox_aReadKeepsASendFailure: a mailbox whose outgoing server
// refuses its login stays failed, credentials, through a read of its
// folder that succeeds: replies still fail, so no read may clear the
// failure a Test found.
func TestMailbox_aReadKeepsASendFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChans(t)
		ch := c.create(c.mailboxInput())
		c.smtp.Password = rand.Text()

		if got, err := c.app.TestChannel(t.Context(), c.p, ch.ID); err != nil || got.Problem != port.ProblemChannelCredentials {
			t.Fatalf("TestChannel of a mailbox whose SMTP login is refused: %+v, %v, want failed credentials", got, err)
		}

		c.startChannels()
		time.Sleep(5 * time.Minute)
		synctest.Wait()

		if got := c.stateOf(ch.ID); got.State != port.ChannelFailed || got.Problem != port.ProblemChannelCredentials {
			t.Errorf("after a read of its folder, the mailbox is %s %q, want failed credentials", got.State, got.Problem)
		}

		for _, change := range c.stateChanges() {
			if change.Channel == ch.ID && change.State == port.ChannelReady {
				t.Errorf("the mailbox went ready while its SMTP login is refused: %+v", c.stateChanges())
			}
		}
	})
}

// TestMailbox_readsThoughItsOutgoingServerRefuses: reading mail needs no
// outgoing server, so a mailbox whose SMTP login is refused reads on and
// mail starts tasks, both on a listener that was running and on one that a
// refused IMAP login stopped and a Test brings back once IMAP lets it in.
func TestMailbox_readsThoughItsOutgoingServerRefuses(t *testing.T) {
	for _, start := range []string{"running", "after a Test"} {
		t.Run(start, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newChans(t)
				c.model.Script(model.Hold())

				if start == "after a Test" {
					c.mail.fail(fmt.Errorf("NO [AUTHENTICATIONFAILED]: %w", port.ErrMailSignIn))
				}

				ch := c.create(c.mailboxInput())
				c.smtp.Password = rand.Text()
				c.startChannels()
				synctest.Wait()

				if start == "after a Test" {
					c.mail.fail(nil)

					if got, err := c.app.TestChannel(t.Context(), c.p, ch.ID); err != nil || got.Problem != port.ProblemChannelCredentials {
						t.Fatalf("TestChannel of a mailbox whose SMTP login is refused: %+v, %v, want failed credentials", got, err)
					}

					synctest.Wait()
				}

				c.mail.deliver("carol@example.com", "Report", "Where is it?")
				time.Sleep(5 * time.Minute)
				synctest.Wait()

				if started := len(c.tasksStarted()); started != 1 {
					t.Errorf("%d tasks started on mail to a mailbox whose SMTP login is refused, want 1", started)
				}
			})
		})
	}
}
