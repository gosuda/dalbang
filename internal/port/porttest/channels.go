package porttest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// channelChecks are the contracts of the stores channels keep their
// connections, received messages and X links in.
var channelChecks = []check{
	{"ChannelRoundTrip", checkChannelRoundTrip},
	{"ChannelConflicts", checkChannelConflicts},
	{"ChannelRefusesInvalid", checkChannelRefusesInvalid},
	{"ChannelMessageStoredOnce", checkChannelMessageStoredOnce},
	{"ChannelMessageTakenUpOnce", checkChannelMessageTakenUpOnce},
	{"ChannelWaitingCapped", checkChannelWaitingCapped},
	{"ChannelWaitingInTimeOrder", checkChannelWaitingInTimeOrder},
	{"ChannelMessagesDropped", checkChannelMessagesDropped},
	{"XSignInTakenOnce", checkXSignInTakenOnce},
	{"XSignInsDropped", checkXSignInsDropped},
	{"XLandingParkedAndTakenOnce", checkXLandingParkedAndTakenOnce},
	{"XMentionsCursor", checkXMentionsCursor},
}

func newSlackChannel(id port.ChannelID, bot port.Bot) port.ChannelRecord {
	return port.ChannelRecord{Owner: bot.Owner, Channel: port.Channel{
		ID: id, Bot: bot.ID, Spec: port.SlackChannel{AppToken: "item-app", BotToken: "item-bot"}, Enabled: true,
		State: port.ChannelReady, CreatedAt: created, UpdatedAt: created,
	}}
}

func newMailboxChannel(id port.ChannelID, bot port.Bot) port.ChannelRecord {
	rec := newSlackChannel(id, bot)
	rec.Channel.Spec = port.MailboxChannel{
		Login: "item-login", Address: "bot@example.com", IMAPHost: "imap.example.com", IMAPPort: 993,
		SMTPHost: "smtp.example.com", SMTPPort: 465, Folder: "INBOX",
	}
	rec.Cursor = `{"validity":7,"uid":41}`

	return rec
}

func newXChannel(id port.ChannelID, bot port.Bot, user string) port.ChannelRecord {
	rec := newSlackChannel(id, bot)
	rec.Channel.Spec = port.XChannel{UserID: user, Username: "ada_" + user}

	return rec
}

func createChannel(rec port.ChannelRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateChannel(ctx, rec) }
}

func updateChannel(rec port.ChannelRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateChannel(ctx, rec) }
}

func channelOf(id port.ChannelID) func(ctx context.Context, tx port.RepoTx) (port.ChannelRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.ChannelRecord, error) { return tx.Channel(ctx, id) }
}

func newChannelMessage(id port.ChannelMessageID, channel port.ChannelID, external string, at time.Time) port.ChannelMessage {
	return port.ChannelMessage{
		ID: id, Channel: channel, ExternalID: external, From: "Ada Lovelace", Text: "Can you book lunch for Friday?\nThanks",
		ReplyTo: port.ChannelAddress{Conversation: "D0ADA", Thread: "1702000000.000100"}, ReceivedAt: at,
	}
}

func receive(m port.ChannelMessage) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.ReceiveChannelMessage(ctx, m) }
}

func takeUp(id port.ChannelMessageID, task port.TaskID) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.TakeUpChannelMessage(ctx, id, task) }
}

func waitingOf(bot port.BotID) func(ctx context.Context, tx port.RepoTx) ([]port.ChannelMessage, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.ChannelMessage, error) {
		return tx.WaitingChannelMessages(ctx, bot)
	}
}

// checkChannelRoundTrip: a channel comes back whole; an update replaces
// only what the owner and checks change; the cursor moves on its own; a
// delete takes the channel's messages with it.
func checkChannelRoundTrip(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	second := newBot("bot-0", bot.Owner, created)
	commit(t, repo, createBot(second))

	mailbox, slack, other := newMailboxChannel("chn-b", bot), newSlackChannel("chn-c", bot), newSlackChannel("chn-a", second)
	for _, rec := range []port.ChannelRecord{mailbox, slack, other} {
		commit(t, repo, createChannel(rec))
	}

	deepEqual(t, "mailbox channel", read(t, repo, channelOf(mailbox.Channel.ID)), mailbox)
	deepEqual(t, "channels of ada", read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.ChannelRecord, error) {
		return tx.Channels(ctx, bot.Owner)
	}), []port.ChannelRecord{other, mailbox, slack})
	deepEqual(t, "every channel", read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.ChannelRecord, error) {
		return tx.AllChannels(ctx)
	}), []port.ChannelRecord{other, mailbox, slack})

	next := mailbox
	next.Owner, next.Cursor = "acc-x", "ignored"
	next.Channel.Bot, next.Channel.CreatedAt = second.ID, created.Add(time.Hour)
	next.Channel.Enabled, next.Channel.State, next.Channel.Problem = false, port.ChannelFailed, port.ProblemChannelCredentials
	next.Channel.UpdatedAt = created.Add(time.Minute)
	commit(t, repo, updateChannel(next))

	want := next
	want.Owner, want.Cursor, want.Channel.Bot, want.Channel.CreatedAt = mailbox.Owner, mailbox.Cursor, bot.ID, created
	deepEqual(t, "updated channel", read(t, repo, channelOf(mailbox.Channel.ID)), want)

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.SetChannelCursor(ctx, mailbox.Channel.ID, `{"validity":7,"uid":42}`)
	})
	equal(t, "cursor", read(t, repo, channelOf(mailbox.Channel.ID)).Cursor, `{"validity":7,"uid":42}`)

	commit(t, repo, receive(newChannelMessage("cmsg-1", slack.Channel.ID, "Ev1", created)))
	deleteChannel := func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteChannel(ctx, slack.Channel.ID) }
	commit(t, repo, deleteChannel)
	failsWith(t, repo, port.ErrNotFound, onlyErr(channelOf(slack.Channel.ID)))
	failsWith(t, repo, port.ErrNotFound, deleteChannel)
	failsWith(t, repo, port.ErrNotFound, updateChannel(slack))
	deepEqual(t, "waiting after the delete", read(t, repo, waitingOf(bot.ID)), []port.ChannelMessage(nil))
}

// checkChannelConflicts: a bot has one channel of each kind; an account has
// one X channel, and an X user links one account.
func checkChannelConflicts(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	second := newBot("bot-2", bot.Owner, created)
	grace := newBot("bot-3", addAccount(t, repo, "acc-grace", "grace@example.com").ID, created)
	commit(t, repo, createBot(second))
	commit(t, repo, createBot(grace))

	x := newXChannel("chn-x", bot, "1001")
	commit(t, repo, createChannel(newSlackChannel("chn-1", bot)))
	commit(t, repo, createChannel(x))

	failsWith(t, repo, port.ErrConflict, createChannel(newSlackChannel("chn-1", second)))
	failsWith(t, repo, port.ErrConflict, createChannel(newSlackChannel("chn-2", bot)))
	failsWith(t, repo, port.ErrConflict, createChannel(newXChannel("chn-x2", second, "1002")))
	failsWith(t, repo, port.ErrConflict, createChannel(newXChannel("chn-x3", grace, "1001")))
	commit(t, repo, createChannel(newSlackChannel("chn-2", second)))

	graceX := newXChannel("chn-x3", grace, "1003")
	commit(t, repo, createChannel(graceX))
	deepEqual(t, "channel of X user 1001", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.ChannelRecord, error) {
		return tx.ChannelByXUser(ctx, "1001")
	}), x)
	failsWith(t, repo, port.ErrNotFound, onlyErr(func(ctx context.Context, tx port.RepoTx) (port.ChannelRecord, error) {
		return tx.ChannelByXUser(ctx, "9999")
	}))

	relinked := graceX
	relinked.Channel.Spec = port.XChannel{UserID: "1001", Username: "ada_again"}
	failsWith(t, repo, port.ErrConflict, updateChannel(relinked))
}

// checkChannelRefusesInvalid: storage keeps no channel that breaks Check,
// names a bot of another account or a missing one, or changes kind.
func checkChannelRefusesInvalid(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	grace := addAccount(t, repo, "acc-grace", "grace@example.com")

	for name, change := range map[string]func(*port.ChannelRecord){
		"no spec":            func(rec *port.ChannelRecord) { rec.Channel.Spec = nil },
		"invalid spec":       func(rec *port.ChannelRecord) { rec.Channel.Spec = port.SlackChannel{AppToken: "item-1"} },
		"failed, no problem": func(rec *port.ChannelRecord) { rec.Channel.State = port.ChannelFailed },
		"another's bot":      func(rec *port.ChannelRecord) { rec.Owner = grace.ID },
		"missing bot":        func(rec *port.ChannelRecord) { rec.Channel.Bot = "bot-missing" },
	} {
		rec := newSlackChannel("chn-1", bot)
		change(&rec)
		refused(t, repo, "create with "+name, createChannel(rec))
	}

	rec := newSlackChannel("chn-1", bot)
	commit(t, repo, createChannel(rec))

	mailbox := newMailboxChannel("chn-1", bot)
	refused(t, repo, "an update to another kind", updateChannel(mailbox))

	broken := rec
	broken.Channel.Problem = port.ProblemChannelUnreachable
	refused(t, repo, "an update that breaks Check", updateChannel(broken))
	deepEqual(t, "channel after refused updates", read(t, repo, channelOf(rec.Channel.ID)), rec)
}

// checkChannelMessageStoredOnce: a message the service delivers twice is
// stored once, per channel; a message that fails Check for its channel's
// kind, names a task already, or names no stored channel, is refused.
func checkChannelMessageStoredOnce(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	second := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(second))

	slack, other, mailbox := newSlackChannel("chn-1", bot), newSlackChannel("chn-2", second), newMailboxChannel("chn-3", bot)
	for _, rec := range []port.ChannelRecord{slack, other, mailbox} {
		commit(t, repo, createChannel(rec))
	}

	late := newChannelMessage("cmsg-b", slack.Channel.ID, "Ev1", created.Add(time.Second))
	tieA, tieB := newChannelMessage("cmsg-c", slack.Channel.ID, "Ev2", created), newChannelMessage("cmsg-a", slack.Channel.ID, "Ev3", created)

	for _, m := range []port.ChannelMessage{late, tieA, tieB, newChannelMessage("cmsg-d", other.Channel.ID, "Ev1", created)} {
		commit(t, repo, receive(m))
	}

	failsWith(t, repo, port.ErrConflict, receive(newChannelMessage("cmsg-e", slack.Channel.ID, "Ev1", created)))
	failsWith(t, repo, port.ErrConflict, receive(newChannelMessage("cmsg-a", slack.Channel.ID, "Ev9", created)))
	deepEqual(t, "waiting messages of bot-1", read(t, repo, waitingOf(bot.ID)), []port.ChannelMessage{tieB, tieA, late})

	named := newChannelMessage("cmsg-f", slack.Channel.ID, "Ev4", created)
	named.Task = "task-1"
	refused(t, repo, "a received message that names a task", receive(named))
	refused(t, repo, "a Slack address on a mailbox", receive(newChannelMessage("cmsg-g", mailbox.Channel.ID, "m1", created)))
	refused(t, repo, "a message of a missing channel", receive(newChannelMessage("cmsg-h", "chn-missing", "Ev5", created)))
}

// checkChannelMessageTakenUpOnce: a message is taken up by one task of its
// channel's bot, and a task takes up one message.
func checkChannelMessageTakenUpOnce(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	stranger := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(stranger))
	commit(t, repo, createChannel(newSlackChannel("chn-1", bot)))

	first, second := newChannelMessage("cmsg-1", "chn-1", "Ev1", created), newChannelMessage("cmsg-2", "chn-1", "Ev2", created.Add(time.Second))
	commit(t, repo, receive(first))
	commit(t, repo, receive(second))

	task := newTask("task-1", bot.ID, port.TaskIdle)
	task.Origin = port.OriginBackground
	commit(t, repo, createTask(task))
	commit(t, repo, createTask(newTask("task-2", stranger.ID, port.TaskIdle)))

	refused(t, repo, "a task of another bot", takeUp(first.ID, "task-2"))
	refused(t, repo, "a missing task", takeUp(first.ID, "task-missing"))
	commit(t, repo, takeUp(first.ID, task.ID))
	failsWith(t, repo, port.ErrConflict, takeUp(first.ID, task.ID))
	failsWith(t, repo, port.ErrConflict, takeUp(second.ID, task.ID))
	failsWith(t, repo, port.ErrNotFound, takeUp("cmsg-missing", task.ID))

	want := first
	want.Task = task.ID
	deepEqual(t, "message of task-1", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.ChannelMessage, error) {
		return tx.ChannelMessageOfTask(ctx, task.ID)
	}), want)
	deepEqual(t, "waiting after the take-up", read(t, repo, waitingOf(bot.ID)), []port.ChannelMessage{second})
	failsWith(t, repo, port.ErrNotFound, onlyErr(func(ctx context.Context, tx port.RepoTx) (port.ChannelMessage, error) {
		return tx.ChannelMessageOfTask(ctx, "task-2")
	}))
}

// checkChannelWaitingCapped: a channel keeps at most
// MaxWaitingChannelMessages waiting, and a take-up makes room.
func checkChannelWaitingCapped(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	commit(t, repo, createChannel(newSlackChannel("chn-1", bot)))

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		for i := range port.MaxWaitingChannelMessages {
			if err := tx.ReceiveChannelMessage(ctx, newChannelMessage(port.ChannelMessageID(fmt.Sprintf("cmsg-%02d", i)), "chn-1", fmt.Sprintf("Ev%d", i), created)); err != nil {
				return err
			}
		}

		return nil
	})

	failsWith(t, repo, port.ErrRateLimited, receive(newChannelMessage("cmsg-over", "chn-1", "EvOver", created)))

	task := newTask("task-1", bot.ID, port.TaskIdle)
	commit(t, repo, createTask(task))
	commit(t, repo, takeUp("cmsg-00", task.ID))
	commit(t, repo, receive(newChannelMessage("cmsg-over", "chn-1", "EvOver", created)))
}

// checkChannelWaitingInTimeOrder: waiting messages come in the order of
// their receive times, not of the text of the times, which drops trailing
// zeros: a message received on a whole second comes before one received a
// millisecond later, though "…:15Z" sorts after "…:15.001Z" as text, and
// one at …:15.123 before one at …:15.1234, though "…:15.123Z" sorts after
// "…:15.1234Z".
func checkChannelWaitingInTimeOrder(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	commit(t, repo, createChannel(newSlackChannel("chn-1", bot)))

	second := created.Truncate(time.Second)
	onTheSecond, aMilliLater := newChannelMessage("cmsg-d", "chn-1", "Ev1", second), newChannelMessage("cmsg-c", "chn-1", "Ev2", second.Add(time.Millisecond))
	milli, tenthOfAMilliLater := newChannelMessage("cmsg-b", "chn-1", "Ev3", second.Add(123*time.Millisecond)), newChannelMessage("cmsg-a", "chn-1", "Ev4", second.Add(123400*time.Microsecond))

	for _, m := range []port.ChannelMessage{tenthOfAMilliLater, milli, aMilliLater, onTheSecond} {
		commit(t, repo, receive(m))
	}

	deepEqual(t, "waiting messages", read(t, repo, waitingOf(bot.ID)), []port.ChannelMessage{onTheSecond, aMilliLater, milli, tenthOfAMilliLater})
}

// checkChannelMessagesDropped: DropChannelMessages removes the messages of
// the bot's channels received before the cutoff, taken up or waiting, and
// counts them; a message at the cutoff or after it, and another bot's, stay,
// and the external ID of a dropped one can be stored again.
func checkChannelMessagesDropped(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	stranger := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(stranger))
	commit(t, repo, createChannel(newSlackChannel("chn-1", bot)))
	commit(t, repo, createChannel(newSlackChannel("chn-2", stranger)))

	cutoff := created.Add(48 * time.Hour)
	taken, waiting := newChannelMessage("cmsg-1", "chn-1", "Ev1", created), newChannelMessage("cmsg-2", "chn-1", "Ev2", created.Add(time.Hour))
	atCutoff, later := newChannelMessage("cmsg-3", "chn-1", "Ev3", cutoff), newChannelMessage("cmsg-4", "chn-1", "Ev4", cutoff.Add(time.Second))
	strangers := newChannelMessage("cmsg-5", "chn-2", "Ev5", created)

	for _, m := range []port.ChannelMessage{taken, waiting, atCutoff, later, strangers} {
		commit(t, repo, receive(m))
	}

	task := newTask("task-1", bot.ID, port.TaskIdle)
	commit(t, repo, createTask(task))
	commit(t, repo, takeUp(taken.ID, task.ID))

	drop := func(ctx context.Context, tx port.RepoTx) (int, error) {
		return tx.DropChannelMessages(ctx, bot.ID, cutoff)
	}

	if n := read(t, repo, drop); n != 2 {
		t.Errorf("DropChannelMessages = %d, want the 2 before the cutoff", n)
	}

	deepEqual(t, "waiting after the drop", read(t, repo, waitingOf(bot.ID)), []port.ChannelMessage{atCutoff, later})
	deepEqual(t, "waiting of another bot", read(t, repo, waitingOf(stranger.ID)), []port.ChannelMessage{strangers})
	failsWith(t, repo, port.ErrNotFound, onlyErr(func(ctx context.Context, tx port.RepoTx) (port.ChannelMessage, error) {
		return tx.ChannelMessageOfTask(ctx, task.ID)
	}))

	if n := read(t, repo, drop); n != 0 {
		t.Errorf("a second DropChannelMessages = %d, want none left to drop", n)
	}

	commit(t, repo, receive(newChannelMessage("cmsg-6", "chn-1", "Ev1", cutoff.Add(time.Minute))))
}

// checkXSignInTakenOnce: a redirect completes a link at most once; storage
// keeps no plaintext verifier and no link to another account's bot.
func checkXSignInTakenOnce(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	grace := addAccount(t, repo, "acc-grace", "grace@example.com")

	s := port.XSignIn{StateHash: newHash(), Account: bot.Owner, Bot: bot.ID, Verifier: sealed(), RedirectURI: "https://dalbang.example.com/v1/x/oauth/callback", Return: port.XReturnWeb, ExpiresAt: created.Add(port.XSignInLifetime)}
	create := func(s port.XSignIn) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateXSignIn(ctx, s) }
	}
	take := func(ctx context.Context, tx port.RepoTx) (port.XSignIn, error) {
		return tx.TakeXSignIn(ctx, s.StateHash)
	}

	commit(t, repo, create(s))
	failsWith(t, repo, port.ErrConflict, create(s))
	deepEqual(t, "taken sign-in", read(t, repo, take), s)
	failsWith(t, repo, port.ErrNotFound, onlyErr(take))

	plain := s
	plain.StateHash, plain.Verifier = newHash(), port.Sealed("verifier-in-the-clear")
	refused(t, repo, "a plaintext verifier", create(plain))

	another := s
	another.StateHash, another.Account = newHash(), grace.ID
	refused(t, repo, "another account's bot", create(another))

	for _, ret := range []port.XReturn{"", "email"} {
		unreturned := s
		unreturned.StateHash, unreturned.Return = newHash(), ret
		refused(t, repo, fmt.Sprintf("the return %q", ret), create(unreturned))
	}

	app := s
	app.StateHash, app.Return = newHash(), port.XReturnApp
	commit(t, repo, create(app))
	deepEqual(t, "taken sign-in of the app", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.XSignIn, error) {
		return tx.TakeXSignIn(ctx, app.StateHash)
	}), app)
}

func newXLanding(b port.Bot, expires time.Time) port.XLanding {
	return port.XLanding{
		StateHash: newHash(), Account: b.Owner, Bot: b.ID, User: port.XUser{ID: "4242", Username: "ada_lovelace"}, Handoff: newHash(), ExpiresAt: expires,
	}
}

func parkXLanding(l port.XLanding) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.ParkXLanding(ctx, l) }
}

func takeXLanding(h port.TokenHash) func(ctx context.Context, tx port.RepoTx) (port.XLanding, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.XLanding, error) { return tx.TakeXLanding(ctx, h) }
}

// checkXLandingParkedAndTakenOnce: a landing is taken once, whole; an
// account parks one, the latest; a landing on another account's bot is
// refused, one with another account's state hash conflicts and leaves that
// landing; a drop deletes the account's landing and every lapsed one, to
// the nanosecond.
func checkXLandingParkedAndTakenOnce(t *testing.T, repo port.Repo) {
	ada := addBot(t, repo)
	grace := newBot("bot-grace", addAccount(t, repo, "acc-grace", "grace@example.com").ID, created)
	commit(t, repo, createBot(grace))

	l := newXLanding(ada, created.Add(port.XSignInLifetime))
	commit(t, repo, parkXLanding(l))
	deepEqual(t, "taken landing", read(t, repo, takeXLanding(l.StateHash)), l)
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeXLanding(l.StateHash)))

	replaced, latest := newXLanding(ada, l.ExpiresAt), newXLanding(ada, l.ExpiresAt)
	commit(t, repo, parkXLanding(replaced))
	commit(t, repo, parkXLanding(latest))
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeXLanding(replaced.StateHash)))
	deepEqual(t, "the latest landing", read(t, repo, takeXLanding(latest.StateHash)), latest)

	elsewhere := newXLanding(ada, l.ExpiresAt)
	elsewhere.Bot = grace.ID
	refused(t, repo, "a landing on another account's bot", parkXLanding(elsewhere))

	graces := newXLanding(grace, l.ExpiresAt)
	commit(t, repo, parkXLanding(graces))

	stolen := newXLanding(ada, l.ExpiresAt)
	stolen.StateHash = graces.StateHash
	failsWith(t, repo, port.ErrConflict, parkXLanding(stolen))

	now := created.Add(time.Minute)
	adas, lapsed, live := newXLanding(ada, now.Add(time.Hour)), newXLanding(grace, now), graces
	commit(t, repo, parkXLanding(adas))
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DropXSignIns(ctx, ada.Owner, now) })
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeXLanding(adas.StateHash)))
	deepEqual(t, "grace's live landing", read(t, repo, takeXLanding(live.StateHash)), live)

	commit(t, repo, parkXLanding(lapsed))
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DropXSignIns(ctx, ada.Owner, now) })
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeXLanding(lapsed.StateHash)))

	kept := newXLanding(grace, now.Add(time.Nanosecond))
	commit(t, repo, parkXLanding(kept))
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DropXSignIns(ctx, ada.Owner, now) })
	deepEqual(t, "a landing that lapses a nanosecond after the drop", read(t, repo, takeXLanding(kept.StateHash)), kept)
}

// checkXSignInsDropped: a drop for an account deletes that account's
// sign-ins and every one that expired, to the nanosecond, and keeps the
// rest.
func checkXSignInsDropped(t *testing.T, repo port.Repo) {
	ada := addBot(t, repo)
	grace := newBot("bot-grace", addAccount(t, repo, "acc-grace", "grace@example.com").ID, created)
	commit(t, repo, createBot(grace))

	signIn := func(b port.Bot, expires time.Time) port.XSignIn {
		return port.XSignIn{StateHash: newHash(), Account: b.Owner, Bot: b.ID, Verifier: sealed(), RedirectURI: "https://dalbang.example.com/v1/x/oauth/callback", Return: port.XReturnWeb, ExpiresAt: expires}
	}

	now := created.Add(time.Minute)
	adas := signIn(ada, now.Add(port.XSignInLifetime))
	lapsed := signIn(grace, now)
	live := signIn(grace, now.Add(time.Nanosecond))

	for _, s := range []port.XSignIn{adas, lapsed, live} {
		commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateXSignIn(ctx, s) })
	}

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DropXSignIns(ctx, ada.Owner, now) })

	for _, s := range []port.XSignIn{adas, lapsed} {
		failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error {
			_, err := tx.TakeXSignIn(ctx, s.StateHash)

			return err
		})
	}

	deepEqual(t, "the live sign-in", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.XSignIn, error) {
		return tx.TakeXSignIn(ctx, live.StateHash)
	}), live)
}

// checkXMentionsCursor: the cursor is missing until set, and each set
// replaces it.
func checkXMentionsCursor(t *testing.T, repo port.Repo) {
	cursor := func(ctx context.Context, tx port.RepoTx) (string, error) { return tx.XMentionsCursor(ctx) }
	set := func(id string) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error { return tx.SetXMentionsCursor(ctx, id) }
	}

	failsWith(t, repo, port.ErrNotFound, onlyErr(cursor))
	commit(t, repo, set("1460000000000000001"))
	commit(t, repo, set("1460000000000000002"))
	equal(t, "cursor", read(t, repo, cursor), "1460000000000000002")
	refused(t, repo, "an empty cursor", set(""))
	refused(t, repo, "a cursor with a space", set("1 2"))
}
