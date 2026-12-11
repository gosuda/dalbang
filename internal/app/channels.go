package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var (
	_ port.Channels        = (*App)(nil)
	_ port.XLinks          = (*App)(nil)
	_ port.TeamsActivities = (*App)(nil)
)

// Channels is what the app connects the bots' channels and meetings with.
// Each nil adapter leaves out what it serves: a channel of a kind whose
// adapter the server lacks cannot be made, and without Meetings no task
// joins a meeting.
type Channels struct {
	Slack        port.Slack
	BotFramework port.BotFramework
	// SMTP sends a mailbox channel's replies, and Agent.Mail reads its
	// mail: a mailbox channel needs both.
	SMTP port.MailSender
	// X reads the mentions of the deployment's X account and links the
	// people's X accounts.
	X port.X
	// XRedirectURI is where X sends a person back after a link's sign-in,
	// the public origin's /v1/x/oauth/callback. Empty leaves out X links.
	XRedirectURI string
	Meetings     port.MeetingDialer
	// Secrets returns the deployment's own channel secrets as they are now:
	// those of its X app and account, which no account's vault holds, and
	// the tokens X has given since the server started. The scrubber asks
	// each time it is made and masks them for every account as it masks the
	// account's vault values, so a service that echoes one hands it to no
	// model. Each is at least port.MinMaskedBytes long, as the scrubber
	// leaves a shorter value alone (newScrubber). It may be nil, and it is
	// called from any goroutine.
	Secrets func() []port.Secret
}

// channelCheckTimeout bounds one check of a channel's service.
const channelCheckTimeout = 30 * time.Second

func channelStream(id port.ChannelID) string { return "channel/" + string(id) }

// channelsServed reports whether the server connects any kind of channel, so only
// such a server looks for channel messages.
func (a *agent) channelsServed() bool {
	return a.ch.Slack != nil || a.ch.BotFramework != nil || a.mail != nil && a.ch.SMTP != nil || a.ch.X != nil
}

// serves reports whether the server connects channels of kind.
func (a *agent) serves(kind port.ChannelKind) bool { return a.kindServed(kind) == nil }

// errChatChannel refuses a channel, or an X link, for a chat with a Team Bot.
var errChatChannel = fmt.Errorf("a chat with a Team Bot holds no channel: its team archives it and brings it back, and a channel would pass over what came meanwhile: %w", port.ErrConflict)

// holdsChannel fails as changeableBot does for p's bot id, and with
// errChatChannel for a chat with a Team Bot, which holds no channel.
func holdsChannel(ctx context.Context, tx port.RepoTx, p port.Principal, id port.BotID) error {
	b, err := changeableBot(ctx, tx, p, id)
	if err == nil && b.TeamBot != "" {
		err = errChatChannel
	}

	return err
}

// kindServed fails with ErrUnavailable for a kind of channel whose adapter
// the server lacks, and for every kind on a server without its vault.
func (a *agent) kindServed(kind port.ChannelKind) error {
	if a.keys.server == nil {
		return errNoVault
	}

	served := map[port.ChannelKind]bool{
		port.ChannelSlack:   a.ch.Slack != nil,
		port.ChannelTeams:   a.ch.BotFramework != nil,
		port.ChannelMailbox: a.mail != nil && a.ch.SMTP != nil,
		port.ChannelX:       a.ch.X != nil,
	}
	if !served[kind] {
		return fmt.Errorf("the server does not connect %s channels: %w", kind, port.ErrUnavailable)
	}

	return nil
}

func (a *agent) ListChannels(ctx context.Context, p port.Principal) ([]port.Channel, error) {
	if a.keys.server == nil {
		return nil, fmt.Errorf("list channels: %w", errNoVault)
	}

	var recs []port.ChannelRecord

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		recs, err = tx.Channels(ctx, p.Account.ID)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list channels: %w", err)
	}

	channels := make([]port.Channel, len(recs))
	for i, rec := range recs {
		channels[i] = rec.Channel
	}

	return channels, nil
}

func (a *agent) CreateChannel(ctx context.Context, p port.Principal, bot port.BotID, in port.ChannelInput) (port.Channel, error) {
	if err := in.Validate(); err != nil {
		return port.Channel{}, fmt.Errorf("create channel: %w", err)
	}

	if err := a.kindServed(in.Spec.Kind()); err != nil {
		return port.Channel{}, fmt.Errorf("create channel: %w", err)
	}

	now := time.Now()
	rec := port.ChannelRecord{Owner: p.Account.ID, Channel: port.Channel{
		ID: port.ChannelID(rand.Text()), Bot: bot, Spec: in.Spec, Enabled: in.Enabled, State: port.ChannelReady, CreatedAt: now, UpdatedAt: now,
	}}

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := holdsChannel(ctx, tx, p, bot); err != nil {
			return err
		}

		if _, err := channelItems(ctx, tx, p.Account.ID, in.Spec); err != nil {
			return err
		}

		if err := a.refuseSharedSlackApp(ctx, tx, rec); err != nil {
			return err
		}

		return tx.CreateChannel(ctx, rec)
	})
	if err != nil {
		return port.Channel{}, fmt.Errorf("create channel: %w", err)
	}

	a.listen.restart(ctx, rec)

	c, _, err := a.check(ctx, rec, sessionStream(p.SessionID))
	if err != nil {
		return port.Channel{}, fmt.Errorf("create channel: %w", err)
	}

	return c, nil
}

func (a *agent) UpdateChannel(ctx context.Context, p port.Principal, id port.ChannelID, in port.ChannelInput) (port.Channel, error) {
	if err := in.Validate(); err != nil {
		return port.Channel{}, fmt.Errorf("update channel: %w", err)
	}

	if err := a.kindServed(in.Spec.Kind()); err != nil {
		return port.Channel{}, fmt.Errorf("update channel: %w", err)
	}

	var rec port.ChannelRecord

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var (
			b   port.Bot
			err error
		)

		if rec, b, err = ownedChannel(ctx, tx, p, id); err != nil {
			return err
		}

		switch kind := rec.Channel.Spec.Kind(); {
		case kind == port.ChannelX:
			return &port.InvalidError{Field: "spec.kind", Reason: "an X channel changes only by linking the X account again"}
		case kind != in.Spec.Kind():
			return &port.InvalidError{Field: "spec.kind", Reason: fmt.Sprintf("must stay %s, the channel's kind", kind)}
		case b.Status == port.BotArchived:
			return errArchived
		}

		if _, err := channelItems(ctx, tx, p.Account.ID, in.Spec); err != nil {
			return err
		}

		rec.Channel.Spec, rec.Channel.Enabled, rec.Channel.UpdatedAt = in.Spec, in.Enabled, time.Now()

		if err := a.refuseSharedSlackApp(ctx, tx, rec); err != nil {
			return err
		}

		return tx.UpdateChannel(ctx, rec)
	})
	if err != nil {
		return port.Channel{}, fmt.Errorf("update channel: %w", err)
	}

	a.listen.restart(ctx, rec)

	c, _, err := a.check(ctx, rec, sessionStream(p.SessionID))
	if err != nil {
		return port.Channel{}, fmt.Errorf("update channel: %w", err)
	}

	return c, nil
}

func (a *agent) DeleteChannel(ctx context.Context, p port.Principal, id port.ChannelID) error {
	if a.keys.server == nil {
		return fmt.Errorf("delete channel: %w", errNoVault)
	}

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		_, b, err := ownedChannel(ctx, tx, p, id)

		switch {
		case err != nil:
			return err
		case b.Status == port.BotArchived:
			return errArchived
		default:
			return tx.DeleteChannel(ctx, id)
		}
	})
	if err != nil {
		return fmt.Errorf("delete channel: %w", err)
	}

	a.listen.stopChannel(id)

	return nil
}

func (a *agent) TestChannel(ctx context.Context, p port.Principal, id port.ChannelID) (port.Channel, error) {
	if a.keys.server == nil {
		return port.Channel{}, fmt.Errorf("test channel: %w", errNoVault)
	}

	var rec port.ChannelRecord

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, _, err = ownedChannel(ctx, tx, p, id)

		return err
	})
	if err != nil {
		return port.Channel{}, fmt.Errorf("test channel: %w", err)
	}

	c, reads, err := a.check(ctx, rec, sessionStream(p.SessionID))
	if err != nil {
		return port.Channel{}, fmt.Errorf("test channel: %w", err)
	}

	// A channel the check finds able to take messages gets its listener
	// back when it stopped, or when the check cleared a failure; a running
	// one on a channel that was ready keeps its connection, and one the
	// check finds failing would fail again. A mailbox whose outgoing server
	// alone fails takes messages.
	if reads && (!a.listen.runs(id) || (c.State == port.ChannelReady && rec.Channel.State == port.ChannelFailed)) {
		rec.Channel = c
		a.listen.restart(ctx, rec)
	}

	return c, nil
}

// ownedChannel returns p's channel id with its bot, and fails with
// ErrNotFound for another account's, as ownedBot does.
func ownedChannel(ctx context.Context, tx port.RepoTx, p port.Principal, id port.ChannelID) (port.ChannelRecord, port.Bot, error) {
	rec, err := tx.Channel(ctx, id)
	if err != nil {
		return port.ChannelRecord{}, port.Bot{}, err
	}

	b, err := ownedBot(ctx, tx, p, rec.Channel.Bot)
	if err != nil || rec.Owner != p.Account.ID {
		return port.ChannelRecord{}, port.Bot{}, fmt.Errorf("channel %s: %w", id, port.ErrNotFound)
	}

	return rec, b, nil
}

// check checks rec's channel now and records the state the check finds.
// It returns the channel as stored, and whether it can take messages, as
// probe says. It runs to its end though ctx ends, within
// channelCheckTimeout: the change it checks is stored already, so its state
// must follow.
func (a *agent) check(ctx context.Context, rec port.ChannelRecord, actor string) (port.Channel, bool, error) {
	ctx = context.WithoutCancel(ctx)

	problem, reads, err := a.probe(ctx, rec)
	if err != nil {
		return port.Channel{}, false, err
	}

	c, err := a.recordState(ctx, rec.Channel.ID, problem, actor)

	return c, reads, err
}

// probe checks rec's channel: its vault items, and a sign-in to its service
// with them. It returns the problem it found, empty for none, and whether
// the channel can take messages with it: a mailbox whose outgoing server
// alone fails can. It fails only on storage.
func (a *agent) probe(ctx context.Context, rec port.ChannelRecord) (port.ChannelProblem, bool, error) {
	creds, problem, err := a.credsOf(ctx, rec)
	if problem != "" || err != nil {
		return problem, false, err
	}

	checkCtx, cancel := context.WithTimeout(ctx, channelCheckTimeout)
	defer cancel()

	err = a.signIn(checkCtx, rec.Channel.Spec, creds)

	problem = problemOf(err)
	if problem != "" {
		// The log quotes no error: a service's answer can echo what it was
		// sent.
		slog.WarnContext(ctx, "a channel's check failed", "channel", rec.Channel.ID, "kind", rec.Channel.Spec.Kind(), "problem", problem)
	}

	return problem, err == nil || errors.Is(err, errOutgoing), nil
}

// credsOf opens the vault items of rec's channel. It returns the problem
// that keeps the channel from signing in instead, when its service is not
// one the server connects, an item does not fit, or the channel is a Slack
// channel whose app another listened channel opens: a listener that starts
// on an app that one listens with already fails, so no event of the app
// can reach the wrong bot. Each stays failed until its owner fixes it,
// since create and update refuse it.
func (a *agent) credsOf(ctx context.Context, rec port.ChannelRecord) (channelCreds, port.ChannelProblem, error) {
	if !a.serves(rec.Channel.Spec.Kind()) {
		return channelCreds{}, port.ProblemChannelUnreachable, nil
	}

	var creds channelCreds

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if creds, err = a.openCreds(ctx, tx, rec); err != nil {
			return err
		}

		if _, ok := rec.Channel.Spec.(port.SlackChannel); !ok {
			return nil
		}

		shared, err := a.slackAppShared(ctx, tx, rec, creds.slack.App)
		if err == nil && shared {
			err = errItemUnfit
		}

		return err
	})
	if errors.Is(err, errItemUnfit) {
		return channelCreds{}, port.ProblemChannelItem, nil
	}

	return creds, "", err
}

// errOutgoing marks a failure of a mailbox's outgoing server alone: the
// channel still reads its folder, and only its replies fail.
var errOutgoing = errors.New("the outgoing mail server failed")

// signIn signs in to spec's service with creds, sending nothing. A
// mailbox's outgoing server that fails fails with errOutgoing.
func (a *agent) signIn(ctx context.Context, spec port.ChannelSpec, creds channelCreds) error {
	switch s := spec.(type) {
	case port.SlackChannel:
		return a.ch.Slack.CheckSlack(ctx, creds.slack)
	case port.TeamsChannel:
		return a.ch.BotFramework.CheckTeams(ctx, creds.teams)
	case port.MailboxChannel:
		_, err := a.mail.ReadMail(ctx, port.MailQuery{
			Host: s.IMAPHost, Port: s.IMAPPort, Username: creds.username, Password: creds.password, Folder: s.Folder, Max: 1,
		})
		if err != nil {
			return err
		}

		if err := a.ch.SMTP.CheckSMTP(ctx, smtpLogin(s, creds)); err != nil {
			return fmt.Errorf("%w: %w", errOutgoing, err)
		}

		return nil
	case port.XChannel:
		_, err := a.ch.X.XMentions(ctx, "")

		return err
	default:
		return fmt.Errorf("unknown channel kind %q", spec.Kind())
	}
}

// problemOf is the problem err, from a service, makes of a channel: none
// for nil, credentials for a refused sign-in, and unreachable for any other
// failure.
func problemOf(err error) port.ChannelProblem {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, port.ErrChannelCredentials), errors.Is(err, port.ErrMailSignIn):
		return port.ProblemChannelCredentials
	default:
		return port.ProblemChannelUnreachable
	}
}

// recordState gives channel id the state problem makes, ready for none, and logs
// channel.state_changed as actor's doing when that changes its state. It
// returns the channel as stored.
func (a *agent) recordState(ctx context.Context, id port.ChannelID, problem port.ChannelProblem, actor string) (port.Channel, error) {
	state := port.ChannelReady
	if problem != "" {
		state = port.ChannelFailed
	}

	var c port.Channel

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.Channel(ctx, id)
		if err != nil {
			return err
		}

		c = rec.Channel
		if c.State == state && c.Problem == problem {
			return nil
		}

		c.State, c.Problem, c.UpdatedAt = state, problem, time.Now()
		rec.Channel = c

		if err := tx.UpdateChannel(ctx, rec); err != nil {
			return err
		}

		changed := port.ChannelStateChanged{Channel: id, Kind: c.Spec.Kind(), State: state, Problem: problem}

		return appendEvents(ctx, tx, actor, fact{botStream(c.Bot), changed})
	})

	return c, err
}

// errSharedSlackApp refuses a Slack channel whose app another bot's
// listened Slack channel opens: Slack hands each event to any one of an
// app's open Socket Mode connections, so a message could start a task of
// the wrong bot.
var errSharedSlackApp = fmt.Errorf("another bot's Slack channel listens with the same app, and Slack hands each event to any one of an app's connections: %w", port.ErrConflict)

// refuseSharedSlackApp fails with errSharedSlackApp when rec's channel is a
// listened Slack channel whose app token another listened Slack channel
// opens. A channel whose items do not fit passes: its check fails it.
func (a *agent) refuseSharedSlackApp(ctx context.Context, tx port.RepoTx, rec port.ChannelRecord) error {
	if _, ok := rec.Channel.Spec.(port.SlackChannel); !ok || !listened(rec.Channel) {
		return nil
	}

	creds, err := a.openCreds(ctx, tx, rec)

	switch {
	case errors.Is(err, errItemUnfit):
		return nil
	case err != nil:
		return err
	}

	shared, err := a.slackAppShared(ctx, tx, rec, creds.slack.App)
	if err == nil && shared {
		err = errSharedSlackApp
	}

	return err
}

// slackAppShared reports whether a listened Slack channel other than rec's,
// of any account, opens the app token app. A Slack app is known by its app
// token: Slack names no app in what its tokens sign in to.
func (a *agent) slackAppShared(ctx context.Context, tx port.RepoTx, rec port.ChannelRecord, app port.Secret) (bool, error) {
	all, err := tx.AllChannels(ctx)
	if err != nil {
		return false, err
	}

	for _, other := range all {
		c := other.Channel
		if _, ok := c.Spec.(port.SlackChannel); !ok || c.ID == rec.Channel.ID || !listened(c) {
			continue
		}

		creds, err := a.openCreds(ctx, tx, other)

		switch {
		case errors.Is(err, errItemUnfit):
		case err != nil:
			return false, err
		case creds.slack.App.Equal(app):
			return true, nil
		}
	}

	return false, nil
}

// errItemUnfit marks a channel whose vault item is gone, no longer of the
// kind or origins the channel needs, or holds a value shorter than
// port.MinMaskedBytes, which no mask could hide when a service echoes it.
var errItemUnfit = errors.New("a vault item the channel names is gone, no longer of the kind or origins it needs, or holds a value too short to mask")

// itemNeed is a vault item a channel signs in with: the spec field that
// names it, and the kind and origins it must have.
type itemNeed struct {
	field   string
	id      port.VaultItemID
	kind    port.VaultItemKind
	origins []port.Origin
}

// itemsOf returns the items spec signs in with. Each origin is the
// service's, so no value goes to a host its owner did not list.
func itemsOf(spec port.ChannelSpec) []itemNeed {
	switch s := spec.(type) {
	case port.SlackChannel:
		slack := []port.Origin{"https://slack.com"}

		return []itemNeed{
			{"spec.app_token_item", s.AppToken, port.VaultSecureValue, slack},
			{"spec.bot_token_item", s.BotToken, port.VaultSecureValue, slack},
		}
	case port.TeamsChannel:
		return []itemNeed{{"spec.client_secret_item", s.ClientSecret, port.VaultSecureValue, []port.Origin{"https://login.microsoftonline.com"}}}
	case port.MailboxChannel:
		origins := []port.Origin{port.Origin("https://" + s.IMAPHost), port.Origin("https://" + s.SMTPHost)}

		return []itemNeed{{"spec.login_item", s.Login, port.VaultLogin, origins}}
	default:
		return nil
	}
}

// fits reports whether rec is an item owner saved to the vault, of n's kind,
// whose origins list each of n's.
func (n itemNeed) fits(rec port.VaultRecord, owner port.AccountID) bool {
	return rec.Owner == owner && rec.Task == "" && rec.Item.Kind == n.kind &&
		!slices.ContainsFunc(n.origins, func(o port.Origin) bool { return !slices.Contains(rec.Item.Origins, o) })
}

func (n itemNeed) refusal() *port.InvalidError {
	origins := make([]string, len(n.origins))
	for i, o := range n.origins {
		origins[i] = string(o)
	}

	return &port.InvalidError{Field: n.field, Reason: fmt.Sprintf("must be a %s item of yours whose origins list %s", n.kind, strings.Join(origins, " and "))}
}

// channelItems returns owner's vault items that spec names, by ID. An item
// that is missing, or does not fit, fails with an *InvalidError for its
// field.
func channelItems(ctx context.Context, tx port.RepoTx, owner port.AccountID, spec port.ChannelSpec) (map[port.VaultItemID]port.VaultRecord, error) {
	recs := map[port.VaultItemID]port.VaultRecord{}

	for _, n := range itemsOf(spec) {
		rec, err := tx.VaultItem(ctx, n.id)

		switch {
		case errors.Is(err, port.ErrNotFound), err == nil && !n.fits(rec, owner):
			return nil, n.refusal()
		case err != nil:
			return nil, err
		}

		recs[n.id] = rec
	}

	return recs, nil
}

// channelCreds is what a channel signs in with, opened from its vault
// items: those of its kind are set.
type channelCreds struct {
	slack    port.SlackTokens
	teams    port.TeamsApp
	username string
	password port.Secret
}

// openCreds opens the vault items of rec's channel. An item that is
// missing, does not fit or holds a value shorter than port.MinMaskedBytes
// fails with errItemUnfit, so no channel signs in with a value the scrubber
// leaves out (newScrubber).
func (a *agent) openCreds(ctx context.Context, tx port.RepoTx, rec port.ChannelRecord) (channelCreds, error) {
	items, err := channelItems(ctx, tx, rec.Owner, rec.Channel.Spec)

	switch {
	case errors.As(err, new(*port.InvalidError)):
		return channelCreds{}, errItemUnfit
	case err != nil:
		return channelCreds{}, err
	case len(items) == 0:
		return channelCreds{}, nil
	}

	key, err := a.keys.account(ctx, tx, rec.Owner)
	if err != nil {
		return channelCreds{}, err
	}

	value := func(id port.VaultItemID, field port.VaultField) (port.Secret, error) {
		values, err := openValues(items[id].Values, key)
		if err != nil {
			return port.Secret{}, err
		}

		v := values[field]
		if !v.Maskable() {
			return v, errItemUnfit
		}

		return v, nil
	}

	var c channelCreds

	switch s := rec.Channel.Spec.(type) {
	case port.SlackChannel:
		if c.slack.App, err = value(s.AppToken, port.FieldValue); err == nil {
			c.slack.Bot, err = value(s.BotToken, port.FieldValue)
		}
	case port.TeamsChannel:
		c.teams = port.TeamsApp{AppID: s.AppID, TenantID: s.TenantID}
		c.teams.Secret, err = value(s.ClientSecret, port.FieldValue)
	case port.MailboxChannel:
		c.username = items[s.Login].Item.Username
		c.password, err = value(s.Login, port.FieldPassword)
	}

	return c, err
}

func smtpLogin(s port.MailboxChannel, c channelCreds) port.SMTPLogin {
	return port.SMTPLogin{Host: s.SMTPHost, Port: s.SMTPPort, Username: c.username, Password: c.password}
}
