package app_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/channels"
	"gosuda.org/dalbang/internal/port"
)

const (
	teamsAppID    = "0f8fad5b-d9cb-469f-a165-70867728950e"
	teamsTenantID = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	mailboxUser   = "bot@example.com"
	xRedirect     = "https://dalbang.example.com/v1/x/oauth/callback"
)

// chans is a bots rig whose app connects every kind of channel, and joins
// meetings, through the in-process fakes of internal/fake/channels, each
// with credentials made for the test.
type chans struct {
	*bots
	slack    *channels.Slack
	teams    *channels.BotFramework
	smtp     *channels.SMTP
	x        *channels.X
	mail     *fakeMail
	meetings *channels.Meetings
	// deployment is what Channels.Secrets gives, which a test sets while the
	// server runs, as the tokens X gives appear.
	deployment atomic.Pointer[[]port.Secret]
}

// newChans returns a chans rig. Make it inside a synctest bubble.
func newChans(t *testing.T) *chans {
	t.Helper()

	c := &chans{
		slack:    channels.NewSlack(rand.Text(), rand.Text()),
		teams:    &channels.BotFramework{Token: rand.Text(), AppID: teamsAppID, Secret: rand.Text()},
		smtp:     &channels.SMTP{Username: mailboxUser, Password: rand.Text()},
		x:        channels.NewX(),
		mail:     newFakeMail(),
		meetings: &channels.Meetings{},
	}

	c.bots = newBotsOn(t, echoExec, port.ComputerFunctions, app.Agent{Mail: c.mail, Channels: app.Channels{
		Slack: c.slack, BotFramework: c.teams, SMTP: c.smtp, X: c.x, XRedirectURI: xRedirect, Meetings: c.meetings, Secrets: c.deployed,
	}})

	return c
}

func (c *chans) deployed() []port.Secret {
	if secrets := c.deployment.Load(); secrets != nil {
		return *secrets
	}

	return nil
}

func secureValue(name port.VaultItemName, origin port.Origin, value string) port.VaultItemInput {
	return port.VaultItemInput{
		Name: name, Kind: port.VaultSecureValue, Origins: []port.Origin{origin},
		Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(value))},
	}
}

// slackInput is a Slack channel on items that hold the fake's tokens.
func (c *chans) slackInput() port.ChannelInput {
	c.t.Helper()

	appToken := c.addItem(secureValue("Slack app token", "https://slack.com", c.slack.AppToken))
	botToken := c.addItem(secureValue("Slack bot token", "https://slack.com", c.slack.BotToken))

	return port.ChannelInput{Spec: port.SlackChannel{AppToken: appToken.ID, BotToken: botToken.ID}, Enabled: true}
}

// teamsInput is a Teams channel on an item that holds the fake's secret.
func (c *chans) teamsInput() port.ChannelInput {
	c.t.Helper()

	secret := c.addItem(secureValue(port.VaultItemName("Teams secret "+rand.Text()), "https://login.microsoftonline.com", c.teams.Secret))

	return port.ChannelInput{Spec: port.TeamsChannel{AppID: teamsAppID, TenantID: teamsTenantID, ClientSecret: secret.ID}, Enabled: true}
}

// mailboxInput is a mailbox channel on a login that holds the fake's.
func (c *chans) mailboxInput() port.ChannelInput {
	c.t.Helper()

	login := c.addItem(port.VaultItemInput{
		Name: "Bot mailbox", Kind: port.VaultLogin, Origins: []port.Origin{"https://imap.example.com", "https://smtp.example.com"},
		Username: mailboxUser, Values: port.VaultValues{port.FieldPassword: port.NewSecret([]byte(c.smtp.Password))},
	})

	return port.ChannelInput{Spec: port.MailboxChannel{
		Login: login.ID, Address: mailboxUser, IMAPHost: "imap.example.com", IMAPPort: 993, SMTPHost: "smtp.example.com", SMTPPort: 465, Folder: "INBOX",
	}, Enabled: true}
}

func (c *chans) create(in port.ChannelInput) port.Channel {
	c.t.Helper()

	ch, err := c.app.CreateChannel(c.t.Context(), c.p, c.bot.ID, in)
	if err != nil {
		c.t.Fatalf("CreateChannel %s: %v", in.Spec.Kind(), err)
	}

	return ch
}

func (c *chans) startChannels() {
	c.t.Helper()

	if err := c.app.StartChannels(c.t.Context()); err != nil {
		c.t.Fatalf("StartChannels: %v", err)
	}
}

// activity is the body of a Teams message activity.
func activity(id, from, text string) []byte {
	b, _ := json.Marshal(channels.Activity{ID: id, From: from, Text: text, Conversation: "19:general@thread.tacv2", ServiceURL: "https://smba.trafficmanager.net/amer/"})

	return b
}

// postTeams has Bot Framework post an activity to channel id.
func (c *chans) postTeams(id port.ChannelID, body []byte) error {
	return c.app.ReceiveTeamsActivity(c.t.Context(), id, "Bearer "+c.teams.Token, body)
}

// linkX links p's X account, user 4242 ada_lovelace, to bot.
func (c *chans) linkX(p port.Principal, bot port.BotID) port.Channel {
	c.t.Helper()

	ch, err := c.app.FinishXLink(c.t.Context(), p, c.landX(p, bot, adaOnX))
	if err != nil {
		c.t.Fatalf("FinishXLink: %v", err)
	}

	return ch
}

// adaOnX is the X account the X links of the tests sign in to.
var adaOnX = port.XUser{ID: "4242", Username: "ada_lovelace"}

// landX starts a link of p's X account to bot, has the person sign in to X
// as user, and lands X's redirect, returning the handoff its page gives.
func (c *chans) landX(p port.Principal, bot port.BotID, user port.XUser) port.XHandoff {
	c.t.Helper()

	code := rand.Text()
	c.x.SignIn(code, user)

	h, ret, err := c.app.LandXLink(c.t.Context(), c.startLink(p, bot), port.NewSecret([]byte(code)))
	if err != nil || ret != port.XReturnWeb {
		c.t.Fatalf("LandXLink: return %q, %v; want a landing for the web", ret, err)
	}

	return h
}

func linkState(t *testing.T, signIn string) string {
	t.Helper()

	_, query, _ := strings.Cut(signIn, "?")
	for kv := range strings.SplitSeq(query, "&") {
		if v, ok := strings.CutPrefix(kv, "state="); ok {
			return v
		}
	}

	t.Fatalf("sign-in URL %s has no state", signIn)

	return ""
}

// tasksStarted returns the channel.task_started events, in order.
func (c *chans) tasksStarted() []port.ChannelTaskStarted {
	return payloads[port.ChannelTaskStarted](c.rig, port.KindChannelTaskStarted)
}

// stateChanges returns the channel.state_changed events, in order.
func (c *chans) stateChanges() []port.ChannelStateChanged {
	return payloads[port.ChannelStateChanged](c.rig, port.KindChannelStateChanged)
}

// waiting returns the messages waiting on the rig bot's channels.
func (c *chans) waiting() []port.ChannelMessage {
	c.t.Helper()

	var msgs []port.ChannelMessage

	c.read(func(ctx context.Context, tx port.RepoTx) error {
		var err error

		msgs, err = tx.WaitingChannelMessages(ctx, c.bot.ID)

		return err
	})

	return msgs
}
