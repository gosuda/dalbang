package app_test

import (
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/port"
)

// TestChannelListener_stopsWithItsArchivedChat: a member's chat with a Team
// Bot has a Slack channel, and the Team Bot's owner making it private
// archives the chat, whose listener then takes no message.
func TestChannelListener_stopsWithItsArchivedChat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newChans(t)
		tm := newTeamOf(t, c.bots, port.TeamMember)
		ctx := t.Context()

		appToken := must(c.app.CreateVaultItem(ctx, tm.bob, secureValue("Slack app token", "https://slack.com", c.slack.AppToken)))(t, "CreateVaultItem")
		botToken := must(c.app.CreateVaultItem(ctx, tm.bob, secureValue("Slack bot token", "https://slack.com", c.slack.BotToken)))(t, "CreateVaultItem")
		in := port.ChannelInput{Spec: port.SlackChannel{AppToken: appToken.ID, BotToken: botToken.ID}, Enabled: true}

		must(c.app.CreateChannel(ctx, tm.bob, tm.chat.ID, in))(t, "CreateChannel")
		c.startChannels()
		synctest.Wait()

		if !c.listening() {
			t.Fatal("the chat's Slack channel has no listener")
		}

		must(c.app.ShareBot(ctx, c.p, c.bot.ID, false))(t, "ShareBot")
		synctest.Wait()
		tm.wantSharing("", port.BotArchived)

		if c.listening() {
			t.Error("the archived chat's listener still takes messages")
		}
	})
}
