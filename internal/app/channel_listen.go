package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

// mentionsEvery is how often the server reads the deployment X account's
// mentions.
const mentionsEvery = time.Minute

// listeners runs, from StartChannels until Shutdown, one listener for each
// enabled Slack and mailbox channel, and the reader of the X mentions.
// Teams posts its activities to the server, so it needs none. A listener
// runs on the context of what started it, without its cancel, and ends
// when its own cancel runs.
type listeners struct {
	a    *agent
	work sync.WaitGroup

	mu sync.Mutex
	// +checklocks:mu
	started bool
	// +checklocks:mu
	readers context.CancelFunc
	// +checklocks:mu
	running map[port.ChannelID]*channelListener
}

// channelListener is one running listener: the bot it serves and its cancel.
type channelListener struct {
	bot    port.BotID
	cancel context.CancelFunc
}

func newListeners(a *agent) *listeners {
	return &listeners{a: a, running: map[port.ChannelID]*channelListener{}}
}

// listened reports whether c is a channel the server listens on.
func listened(c port.Channel) bool {
	kind := c.Spec.Kind()

	return c.Enabled && (kind == port.ChannelSlack || kind == port.ChannelMailbox)
}

// StartChannels starts a listener for each enabled Slack and mailbox
// channel and the reader of the X mentions, and starts a task for the
// oldest waiting message of each bot with a channel and no open task. A
// server calls it once its tasks are resumed.
func (a *App) StartChannels(ctx context.Context) error {
	if err := a.listen.start(ctx); err != nil {
		return fmt.Errorf("start channels: %w", err)
	}

	return nil
}

func (l *listeners) start(ctx context.Context) error {
	var recs []port.ChannelRecord

	err := l.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		recs, err = tx.AllChannels(ctx)

		return err
	})
	if err != nil {
		return err
	}

	l.mu.Lock()
	if l.started {
		l.mu.Unlock()

		return errors.New("the channels' listeners run already")
	}

	l.started = true

	for _, rec := range recs {
		if listened(rec.Channel) {
			l.spawnLocked(ctx, rec)
		}
	}

	if l.a.ch.X != nil {
		readCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		l.readers = cancel
		l.work.Go(func() { l.a.readMentions(readCtx) })
	}
	l.mu.Unlock()

	for _, rec := range recs {
		if err := l.a.dispatch(ctx, rec.Channel.Bot); err != nil {
			return err
		}
	}

	return nil
}

// stop ends every listener and waits for them, or for ctx. Each ends as
// soon as the service call it is in returns, which ends with its context.
func (l *listeners) stop(ctx context.Context) error {
	l.mu.Lock()
	for _, ln := range l.running {
		ln.cancel()
	}

	if l.readers != nil {
		l.readers()
	}

	l.started, l.readers = false, nil
	clear(l.running)
	l.mu.Unlock()

	done := make(chan struct{})

	var waiter sync.WaitGroup
	waiter.Go(func() {
		l.work.Wait()
		close(done)
	})

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop the channels' listeners: %w", context.Cause(ctx))
	}
}

// restart ends the listener of rec's channel, if one runs, and starts one
// when the channel, as rec has it, is listened on. The old listener may
// still finish the call it is in: what it stores the new one finds stored.
func (l *listeners) restart(ctx context.Context, rec port.ChannelRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if old, ok := l.running[rec.Channel.ID]; ok {
		old.cancel()
		delete(l.running, rec.Channel.ID)
	}

	if l.started && listened(rec.Channel) {
		l.spawnLocked(ctx, rec)
	}
}

// runs reports whether a listener of channel id runs.
func (l *listeners) runs(id port.ChannelID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	_, ok := l.running[id]

	return ok
}

// relisten restarts the listeners of owner's channels that sign in with
// vault item id, which changed or went, so none listens on with what it
// held. A listener that storage keeps it from restarting goes on until
// its channel changes, and the log says so.
func (a *agent) relisten(ctx context.Context, owner port.AccountID, id port.VaultItemID) {
	// The item changed already, so the restart must not end with its caller.
	ctx = context.WithoutCancel(ctx)

	var recs []port.ChannelRecord

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		recs, err = tx.Channels(ctx, owner)

		return err
	})
	if err != nil {
		slog.ErrorContext(ctx, "the listeners on a changed vault item could not restart", "item", id, "err", err)

		return
	}

	for _, rec := range recs {
		if slices.ContainsFunc(itemsOf(rec.Channel.Spec), func(n itemNeed) bool { return n.id == id }) {
			a.listen.restart(ctx, rec)
		}
	}
}

// stopChannel ends the listener of channel id, if one runs.
func (l *listeners) stopChannel(id port.ChannelID) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if old, ok := l.running[id]; ok {
		old.cancel()
		delete(l.running, id)
	}
}

// stopBot ends the listeners of bot's channels.
func (l *listeners) stopBot(bot port.BotID) {
	l.mu.Lock()
	defer l.mu.Unlock()

	for id, ln := range l.running {
		if ln.bot == bot {
			ln.cancel()
			delete(l.running, id)
		}
	}
}

// spawnLocked starts the listener of rec's channel on ctx without its
// cancel, so it outlives the call that started it. A listener that ends
// by itself leaves running, so the channel counts as listened on only
// while it runs.
//
// +checklocks:l.mu
func (l *listeners) spawnLocked(ctx context.Context, rec port.ChannelRecord) {
	listenCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	ln := &channelListener{bot: rec.Channel.Bot, cancel: cancel}
	l.running[rec.Channel.ID] = ln

	l.work.Go(func() {
		defer cancel()

		l.a.listenOn(listenCtx, rec.Channel.ID)

		l.mu.Lock()
		if l.running[rec.Channel.ID] == ln {
			delete(l.running, rec.Channel.ID)
		}
		l.mu.Unlock()
	})
}

// listenOn listens on channel id in rounds, each on the channel as stored:
// a round holds Slack's connection, or reads the mailbox once and signs in
// to its outgoing server. After a
// round the service failed, it waits as listenerBackoff says and goes
// again. It ends when ctx ends, when the channel is gone, disabled or its
// bot archived, and when the channel's items or credentials fail, until an
// update or a Test starts it again.
func (a *agent) listenOn(ctx context.Context, id port.ChannelID) {
	for failures := 0; ; {
		var stop bool
		if failures, stop = a.listenOnce(ctx, id, failures); stop {
			return
		}

		wait := mailEvery
		if failures > 0 {
			wait = listenerBackoff(failures)
		}

		if pause(ctx, wait) != nil {
			return
		}
	}
}

// listenRound runs one round on rec's channel and records the state it
// found. It returns the failures in a row so far, and whether the listener
// stops: ctx ended, or the channel's items or credentials failed. A round
// that read its folder neither stops the listener nor slows it, whatever
// the outgoing server said, since reading needs no outgoing server.
func (a *agent) listenRound(ctx context.Context, rec port.ChannelRecord, failures int) (int, bool) {
	problem, read, err := a.round(ctx, rec)
	if ctx.Err() != nil {
		return failures, true
	}

	if err == nil {
		_, err = a.recordState(ctx, rec.Channel.ID, problem, channelStream(rec.Channel.ID))
	}

	switch {
	case err != nil:
		slog.WarnContext(ctx, "a channel's listener failed and tries again", "channel", rec.Channel.ID, "failures", failures+1, "err", err)

		return failures + 1, false
	case read:
		return 0, false
	case problem == port.ProblemChannelItem, problem == port.ProblemChannelCredentials:
		return failures, true
	case problem != "":
		return failures + 1, false
	default:
		return 0, false
	}
}

// listenOnce runs a round on channel id as stored, unless it is no longer
// listened on. A channel storage cannot read now counts as a failed round,
// so the listener tries again after its backoff.
func (a *agent) listenOnce(ctx context.Context, id port.ChannelID, failures int) (int, bool) {
	rec, ok, err := a.stillListened(ctx, id)

	switch {
	case ctx.Err() != nil, err == nil && !ok:
		return failures, true
	case err != nil:
		slog.WarnContext(ctx, "a channel's listener could not read its channel and tries again", "channel", id, "failures", failures+1, "err", err)

		return failures + 1, false
	default:
		return a.listenRound(ctx, rec, failures)
	}
}

// stillListened returns channel id as stored, and whether it is listened
// on and its bot is not archived; a channel that is gone is not.
func (a *agent) stillListened(ctx context.Context, id port.ChannelID) (port.ChannelRecord, bool, error) {
	var (
		rec port.ChannelRecord
		b   port.Bot
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if rec, err = tx.Channel(ctx, id); err != nil {
			return err
		}

		b, err = tx.Bot(ctx, rec.Channel.Bot)

		return err
	})
	if errors.Is(err, port.ErrNotFound) {
		return rec, false, nil
	}

	return rec, err == nil && listened(rec.Channel) && b.Status != port.BotArchived, err
}

// round listens on rec's channel once and returns the problem it found,
// and whether it read its folder. A Slack round holds the connection,
// marked ready once the tokens sign in, until it fails; a mailbox round
// reads the folder once and signs in to the outgoing server.
func (a *agent) round(ctx context.Context, rec port.ChannelRecord) (port.ChannelProblem, bool, error) {
	creds, problem, err := a.credsOf(ctx, rec)
	if problem != "" || err != nil {
		return problem, false, err
	}

	switch s := rec.Channel.Spec.(type) {
	case port.SlackChannel:
		return a.holdSlack(ctx, rec, creds.slack), false, nil
	case port.MailboxChannel:
		return a.readChannelMailbox(ctx, rec, s, creds)
	default:
		return "", false, fmt.Errorf("no listener reads %s channels", rec.Channel.Spec.Kind())
	}
}

// holdSlack signs in with tokens and holds the channel's Socket Mode
// connection, storing each message delivered. The channel is ready while a
// connection is open, and failed while none can open.
func (a *agent) holdSlack(ctx context.Context, rec port.ChannelRecord, tokens port.SlackTokens) port.ChannelProblem {
	if problem := problemOf(a.ch.Slack.CheckSlack(ctx, tokens)); problem != "" {
		return problem
	}

	id := rec.Channel.ID
	status := func(ctx context.Context, err error) {
		if _, err := a.recordState(ctx, id, problemOf(err), channelStream(id)); err != nil {
			slog.WarnContext(ctx, "a channel's state could not be stored", "channel", id, "err", err)
		}
	}

	err := a.ch.Slack.ListenSlack(ctx, tokens, status, func(ctx context.Context, in port.ChannelInbound) error {
		err := a.receive(ctx, id, in)
		if passedOver(err) {
			// Slack would deliver it again, and it would never be stored.
			return nil
		}

		return err
	})

	return problemOf(err)
}

// passedOver reports whether err, from receive, refuses a message for good:
// one that does not fit its channel, whose channel is disabled, or whose
// bot is archived.
func passedOver(err error) bool {
	return errors.Is(err, errUnfit) || errors.Is(err, errChannelOff) || errors.Is(err, errArchived)
}

// mailCursor is a mailbox channel's cursor: the mark of the folder read,
// and the source, from mailSource, that the mark belongs to.
type mailCursor struct {
	Source string `json:"source"`
	port.MailMark
}

// mailSource names the folder s reads as username: UIDs and UIDVALIDITY
// mean something only within one folder of one mailbox on one server.
func mailSource(s port.MailboxChannel, username string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{s.IMAPHost, strconv.Itoa(s.IMAPPort), username, s.Folder}, "\x00")))

	return hex.EncodeToString(sum[:])
}

// mailCursorOf reads a mailbox channel's cursor for the folder of source.
// The empty cursor, of a channel that never read its folder, and one of
// another source, as after the owner moved the channel to another folder,
// server or login, give the zero mark, so the read only marks the folder.
func mailCursorOf(cursor, source string) (mailCursor, error) {
	var c mailCursor
	if cursor != "" {
		if err := json.Unmarshal([]byte(cursor), &c); err != nil {
			return mailCursor{}, fmt.Errorf("the mailbox channel's cursor: %w", err)
		}
	}

	if c.Source != source {
		return mailCursor{Source: source}, nil
	}

	return c, nil
}

// readChannelMailbox reads the folder of s after the channel's cursor and stores
// each message, oldest first, moving the cursor past it. The first read
// only marks where the folder stands, so the mail already there starts
// nothing, as does a folder whose UIDVALIDITY changed or a channel moved to
// another folder, server or login. A message that can
// never be stored, as one whose sender is no address, is passed over, and
// the log says so; one
// that cannot be stored now, as when the channel keeps
// MaxWaitingChannelMessages, holds the cursor before it, so the next read
// gets it again. A read that stored what it could then signs in to the
// outgoing server, sending nothing, so the state it records covers the
// replies, as a Test's does; it reports that it read, so the listener
// reads on whatever that server says.
func (a *agent) readChannelMailbox(ctx context.Context, rec port.ChannelRecord, s port.MailboxChannel, creds channelCreds) (port.ChannelProblem, bool, error) {
	source := mailSource(s, creds.username)

	after, err := mailCursorOf(rec.Cursor, source)
	if err != nil {
		return "", false, err
	}

	batch, err := a.mail.ReadMail(ctx, port.MailQuery{
		Host: s.IMAPHost, Port: s.IMAPPort, Username: creds.username, Password: creds.password, Folder: s.Folder, After: after.MailMark, Max: mailBatch,
	})
	if err != nil {
		return problemOf(err), false, nil
	}

	next, held := a.storeMail(ctx, rec.Channel.ID, after, batch)
	if next != after {
		cursor, err := json.Marshal(next)
		if err == nil {
			err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
				return tx.SetChannelCursor(ctx, rec.Channel.ID, string(cursor))
			})
		}

		held = errors.Join(err, held)
	}

	if errors.Is(held, port.ErrRateLimited) {
		// The next read gets the message again.
		held = nil
	}

	if held != nil {
		return "", false, held
	}

	checkCtx, cancel := context.WithTimeout(ctx, channelCheckTimeout)
	defer cancel()

	return problemOf(a.ch.SMTP.CheckSMTP(checkCtx, smtpLogin(s, creds))), true, nil
}

// storeMail stores the messages of batch, read after after, oldest first,
// and returns the cursor past the last one stored or passed over, with the
// failure that held the rest, if any.
func (a *agent) storeMail(ctx context.Context, id port.ChannelID, after mailCursor, batch port.MailBatch) (mailCursor, error) {
	if len(batch.Messages) == 0 {
		return mailCursor{Source: after.Source, MailMark: batch.Mark}, nil
	}

	mark := after

	for _, m := range batch.Messages {
		err := a.receive(ctx, id, mailInbound(after.Source, batch.Mark.Validity, m))
		if errors.Is(err, errUnfit) {
			// The log quotes nothing of the mail: a server can echo a
			// secret into any part of it.
			slog.WarnContext(ctx, "a mail was passed over: no reply can go to its sender or reply address, or name its Message-ID",
				"channel", id, "uid", m.UID)
		}

		if err != nil && !errors.Is(err, port.ErrConflict) && !passedOver(err) {
			return mark, err
		}

		mark.MailMark = port.MailMark{Validity: batch.Mark.Validity, UID: m.UID}
	}

	return mark, nil
}

// mailInbound is message m of the folder of source, of UIDVALIDITY
// validity, as a channel message, made as port.ChannelInbound asks: its ID
// holds all three, as a UID names a message only within its folder, and the
// conversation a reply goes to is the address its Reply-To names, or its
// sender's when it names none, as RFC 5322 3.6.2 asks of a reply.
func mailInbound(source string, validity uint32, m port.MailMessage) port.ChannelInbound {
	from := mailAddress(m.From)

	to := from
	if m.ReplyTo != "" {
		to = mailAddress(m.ReplyTo)
	}

	return port.ChannelInbound{
		ExternalID: fmt.Sprintf("%s.%d.%d", source, validity, m.UID),
		From:       port.ChannelSender(from),
		Text:       port.ChannelText(string(m.Text)),
		ReplyTo:    port.ChannelAddress{Conversation: to, Thread: m.MessageID, Subject: subjectLine(string(m.Subject))},
		ReceivedAt: time.Now(),
	}
}

// mailAddress is address as a reply goes to it: its domain, whose case
// means nothing, in lowercase, and its local part as written, since RFC 5321
// 2.4 lets the mailbox's host tell its case apart.
func mailAddress(address port.UntrustedText) string {
	s := strings.TrimSpace(string(address))

	at := strings.LastIndexByte(s, '@')
	if at < 0 {
		return s
	}

	return s[:at] + strings.ToLower(s[at:])
}

// maxSubjectRunes is RFC 5322's cap of a line, which a subject must keep.
const maxSubjectRunes = 998

// subjectLine returns a mail's subject as one line of at most
// maxSubjectRunes characters: each control character a space, as a reply's
// Subject header must be.
func subjectLine(s string) string {
	return clipRunes(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}

		return r
	}, strings.ToValidUTF8(s, string(utf8.RuneError))), maxSubjectRunes)
}

// clipRunes cuts s to at most maxRunes runes, with no mark where it cut.
func clipRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}

	return string([]rune(s)[:maxRunes])
}

// errMentionsUnread is what the log says of a read of the mentions that X
// failed.
var errMentionsUnread = errors.New("X did not answer the read of the mentions")

// readMentions reads the mentions of the deployment's X account every
// mentionsEvery until ctx ends, backing off after reads that fail.
func (a *agent) readMentions(ctx context.Context) {
	for failures := 0; ; {
		if err := a.mentions(ctx); err != nil && ctx.Err() == nil {
			failures++
			slog.WarnContext(ctx, "the X mentions could not be read", "failures", failures, "err", err)
		} else {
			failures = 0
		}

		wait := mentionsEvery
		if failures > 0 {
			wait = max(mentionsEvery, listenerBackoff(failures))
		}

		if pause(ctx, wait) != nil {
			return
		}
	}
}

// mentions reads the mentions after the deployment's cursor and stores
// each post of an author who linked an X channel on that channel, then
// moves the cursor past all of them. A post its channel refuses, for being
// full or for any reason it would refuse again, is dropped: X keeps no
// mention for a reader that moved past it, and one account's full queue
// must not hold everyone else's posts (XMentionStore.XMentionsCursor). A
// storage failure holds the cursor, so the next read gets the posts again.
func (a *agent) mentions(ctx context.Context) error {
	var since string

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		since, err = tx.XMentionsCursor(ctx)
		if errors.Is(err, port.ErrNotFound) {
			return nil
		}

		return err
	})
	if err != nil {
		return err
	}

	got, err := a.ch.X.XMentions(ctx, since)
	if err != nil {
		// The log quotes no error of X's: an answer can echo what it was
		// sent.
		return errMentionsUnread
	}

	for _, post := range got.Posts {
		if err := a.receiveMention(ctx, post); err != nil {
			return err
		}
	}

	if got.Newest == "" || got.Newest == since {
		return nil
	}

	return a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return tx.SetXMentionsCursor(ctx, got.Newest)
	})
}

// receiveMention stores post on the X channel of its author, if one linked
// it, and drops a post the channel refuses.
func (a *agent) receiveMention(ctx context.Context, post port.XMention) error {
	var id port.ChannelID

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.ChannelByXUser(ctx, post.AuthorID)
		id = rec.Channel.ID

		return err
	})

	switch {
	case errors.Is(err, port.ErrNotFound):
		return nil
	case err != nil:
		return err
	}

	err = a.receive(ctx, id, port.ChannelInbound{
		ExternalID: post.PostID, From: post.Author, Text: post.Text, ReplyTo: port.ChannelAddress{Conversation: post.PostID}, ReceivedAt: time.Now(),
	})

	switch {
	case err == nil, errors.Is(err, port.ErrConflict), passedOver(err), errors.Is(err, port.ErrNotFound):
		return nil
	case errors.Is(err, port.ErrRateLimited):
		slog.WarnContext(ctx, "an X mention was dropped: its channel keeps the most messages that may wait", "channel", id)

		return nil
	default:
		return err
	}
}

// listenerBackoff is how long a listener waits after its failures-th failure in a
// row: retryAfter, doubled for each further one up to maxRetryAfter.
func listenerBackoff(failures int) time.Duration {
	wait := retryAfter
	for range failures - 1 {
		wait = min(2*wait, maxRetryAfter)
	}

	return wait
}
