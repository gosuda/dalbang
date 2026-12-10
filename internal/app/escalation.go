package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// Notices is how the app escalates the attentions its bots raise beyond the
// connected clients. Each nil field skips its rung, and the escalation goes
// on to the next.
type Notices struct {
	// Pusher sends the push rung; nil skips it. It needs an https Origin,
	// since browsers offer Web Push only to secure origins.
	Pusher port.Pusher
	// Mailer sends the email rung, and the link that confirms an address; nil
	// skips the rung. An account whose address is unconfirmed never reaches
	// that rung.
	Mailer port.NoticeMailer
	// Escalation is the ladder's delays; zero fields take the defaults.
	Escalation port.EscalationOptions
	// Origin is the server's public origin, which emails link to and push
	// requires to be https; empty links nothing, and then the server cannot
	// mail the link that confirms an address.
	Origin string
}

// pushTTL is how long a push service keeps a push for a device that is
// offline: past it, the email rung, or the person's next look at the app,
// says the same.
const pushTTL = 30 * time.Minute

// escalateBatch bounds the attentions one read of the due ones returns.
const escalateBatch = 16

// escalateRetry is how long the escalator waits after storage failed it.
const escalateRetry = time.Minute

// notices is Notices resolved, and the escalator that runs from
// StartEscalation until Shutdown.
type notices struct {
	pusher  port.Pusher
	mailer  port.NoticeMailer
	options port.EscalationOptions
	origin  string

	mu sync.Mutex
	// +checklocks:mu
	stop context.CancelFunc
	// done is closed when the escalator's loop returns.
	// +checklocks:mu
	done chan struct{}
	// loop runs the escalator.
	// +checklocks:mu
	loop sync.WaitGroup
	// queued holds, by account, the rungs taken and not sent yet. An
	// account is a key for as long as its sender runs.
	// +checklocks:mu
	queued map[port.AccountID][]queuedRung
	// senders runs one sender for each account with queued rungs, so a
	// slow push service or relay delays only the rungs of the account
	// whose endpoint or address it serves.
	senders sync.WaitGroup
}

// queuedRung is rung stage of attention id, taken and waiting for its
// account's sender.
type queuedRung struct {
	id    port.AttentionID
	stage port.AttentionStage
}

func newNotices(n Notices) (*notices, error) {
	opts, err := n.Escalation.Resolve()
	if err != nil {
		return nil, fmt.Errorf("escalation: %w", err)
	}

	if n.Origin != "" {
		if u, err := url.Parse(n.Origin); err != nil || u.Host == "" || u.Scheme+"://"+u.Host != n.Origin {
			return nil, fmt.Errorf("escalation: the origin %q is not an origin", n.Origin)
		}
	}

	if n.Pusher != nil && !strings.HasPrefix(n.Origin, "https://") {
		return nil, errors.New("escalation: Web Push needs an https origin")
	}

	return &notices{pusher: n.Pusher, mailer: n.Mailer, options: opts, origin: n.Origin}, nil
}

// StartEscalation makes the server's VAPID key when it pushes and has none,
// then escalates every attention whose next rung is due, those that came
// due while the server was down first, until Shutdown. A server calls it
// once storage is migrated.
func (a *App) StartEscalation(ctx context.Context) error {
	if a.notices.pusher != nil {
		if err := a.makePushKey(ctx); err != nil {
			return fmt.Errorf("start escalation: %w", err)
		}
	}

	a.notices.mu.Lock()
	defer a.notices.mu.Unlock()

	if a.notices.stop != nil {
		return errors.New("start escalation: it runs already")
	}

	run, stop := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	a.notices.stop, a.notices.done = stop, done

	a.notices.loop.Go(func() {
		defer close(done)
		a.agent.escalate(run)
		// The escalator queues no rung once it returns, so the senders
		// are only draining.
		a.notices.senders.Wait()
	})

	return nil
}

// stopEscalation stops the escalator and the sends in flight, and waits for
// both, or for ctx.
func (n *notices) stopEscalation(ctx context.Context) error {
	n.mu.Lock()
	stop, done := n.stop, n.done
	n.mu.Unlock()

	if stop == nil {
		return nil
	}

	stop()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop the escalation: %w", context.Cause(ctx))
	}
}

// makePushKey stores a fresh VAPID key unless the server has one. A
// conflict means another start stored one first, which is the key.
func (a *App) makePushKey(ctx context.Context) error {
	k, err := port.NewPushKey()
	if err != nil {
		return err
	}

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		_, err := tx.PushKey(ctx)
		if !errors.Is(err, port.ErrNotFound) {
			return err
		}

		return tx.CreatePushKey(ctx, k)
	})
	if errors.Is(err, port.ErrConflict) {
		return nil
	}

	return err
}

// escalate climbs every due rung, then sleeps until the next one comes due
// or a commit rings the bell, as one that raised an attention does, until
// ctx ends.
func (a *agent) escalate(ctx context.Context) {
	for {
		ring := a.bell.wait()

		wait, err := a.escalateDue(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}

			slog.ErrorContext(ctx, "escalating the attentions failed", "err", err)

			wait = escalateRetry
		}

		timer := time.NewTimer(wait)

		select {
		case <-ring:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()

			return
		}

		timer.Stop()
	}
}

// escalateDue climbs the rung of each attention due now, again until none
// is due, since one that waited out a stop may owe its push and its email,
// and returns how long until the next rung comes due.
func (a *agent) escalateDue(ctx context.Context) (time.Duration, error) {
	for {
		now := time.Now()

		due, err := a.dueAttentions(ctx, now, escalateBatch)
		if err != nil {
			return 0, err
		}

		if len(due) == 0 {
			break
		}

		for _, at := range due {
			if err := a.climb(ctx, at); err != nil {
				return 0, err
			}
		}
	}

	// Every rung comes due within EmailAfter of its raise, so the first
	// open one due by then is the next.
	now := time.Now()

	next, err := a.dueAttentions(ctx, now.Add(a.notices.options.EmailAfter), 1)
	if err != nil || len(next) == 0 {
		return a.notices.options.EmailAfter, err
	}

	return max(next[0].NextAt.Sub(now), 0), nil
}

func (a *agent) dueAttentions(ctx context.Context, at time.Time, limit int) ([]port.Attention, error) {
	var due []port.Attention

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		due, err = tx.DueAttentions(ctx, at, limit)

		return err
	})

	return due, err
}

// climb takes at's next rung and logs attention.escalated in one
// transaction, and queues the rung's send only once that commits, so a
// rung goes out at most once: storage gives it to one taker, and a crash
// between the commit and the send loses that send rather than repeating it.
// A rung another taker took, or of an attention that ended, sends nothing.
func (a *agent) climb(ctx context.Context, at port.Attention) error {
	to, ok := port.NextStage(at.Kind, at.Stage)
	if !ok {
		return nil
	}

	var owner port.AccountID

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		b, err := tx.Bot(ctx, at.Bot)
		if err != nil {
			return err
		}

		owner = b.Owner

		account, err := tx.Account(ctx, owner)
		if err != nil {
			return err
		}

		if err := tx.EscalateAttention(ctx, at.ID, to, nextAt(a.notices.options, at, to, account)); err != nil {
			return err
		}

		escalated := fact{botStream(at.Bot), port.AttentionEscalated{Attention: at.ID, Stage: to}}

		return appendEvents(ctx, tx, instanceStream, escalated)
	})

	switch {
	case errors.Is(err, port.ErrConflict):
		return nil
	case err != nil:
		return fmt.Errorf("escalate attention %s: %w", at.ID, err)
	}

	if to == port.StagePushed && a.notices.pusher != nil || to == port.StageEmailed && a.notices.mailer != nil {
		a.queueRung(ctx, owner, queuedRung{id: at.ID, stage: to})
	}

	return nil
}

// nextAt is when the rung after to is due for at, owned by account. The email
// rung is never due for an account whose address is unconfirmed: that ladder
// stops at the push, so the push has no next time.
func nextAt(o port.EscalationOptions, at port.Attention, to port.AttentionStage, account port.Account) time.Time {
	if after, _ := port.NextStage(at.Kind, to); after == port.StageEmailed && !account.EmailConfirmed {
		return time.Time{}
	}

	return o.NextAt(at.Kind, to, at.RaisedAt, at.LapsesAt)
}

// rungDelivery reads, when the sender reaches it, what rung sends: nothing
// once its attention ended, since an acknowledgement or what it was about
// ending stops every rung not yet sent. The subscriptions and words are read
// then too, so a session that signed out or a value the vault took meanwhile
// is left out.
func (a *agent) rungDelivery(ctx context.Context, rung queuedRung) (delivery, error) {
	var d delivery

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		at, err := tx.Attention(ctx, rung.id)
		if err != nil || at.End != nil {
			return err
		}

		d, err = a.delivery(ctx, tx, at, rung.stage)

		return err
	})

	return d, err
}

// delivery is what one rung sends: a push to each subscription, or an
// email.
type delivery struct {
	key   port.PushKey
	subs  []port.PushSubscription
	push  port.PushMessage
	email *port.NoticeEmail
}

// delivery reads, in tx, what rung to of at sends: nothing when the server
// lacks the rung's channel. Its words pass the owner's scrubber again, so a
// value the vault took after the raise is masked too.
func (a *agent) delivery(ctx context.Context, tx port.RepoTx, at port.Attention, to port.AttentionStage) (delivery, error) {
	b, err := tx.Bot(ctx, at.Bot)
	if err != nil {
		return delivery{}, err
	}

	// An owner whose vault the server cannot open gets the server's own
	// words alone, as raise gives them.
	s, err := a.keys.ownerScrubber(ctx, tx, b.Owner)

	switch {
	case errors.Is(err, errKeyLocked):
		at.Title, at.Body = lockedTitles[at.Kind], ""
	case err != nil:
		return delivery{}, err
	}

	at.Title, at.Body = attentionTitle(s, at.Title), attentionBody(s, at.Body)

	switch {
	case to == port.StagePushed && a.notices.pusher != nil:
		return a.pushDelivery(ctx, tx, at, b.Owner)
	case to == port.StageEmailed && a.notices.mailer != nil:
		return a.emailDelivery(ctx, tx, at, b.Owner)
	default:
		return delivery{}, nil
	}
}

// emailDelivery is the email rung of at to owner's own address, linking to
// the bot's chat when the server has an origin. It is the one place that
// addresses a notification email, and it sends nothing to an address nobody
// confirmed: it could be anyone's, and the mail would come from the
// operator's relay and under its name. SendEmailConfirmation mails such an
// address its link, and nothing else.
func (a *agent) emailDelivery(ctx context.Context, tx port.RepoTx, at port.Attention, owner port.AccountID) (delivery, error) {
	account, err := tx.Account(ctx, owner)

	switch {
	case err != nil:
		return delivery{}, err
	case !account.EmailConfirmed:
		return delivery{}, nil
	}

	return delivery{email: &port.NoticeEmail{To: account.Email, Subject: at.Title, Text: a.emailText(at)}}, nil
}

// emailText is the text of at's email: first the server's own line, the
// link to the bot's chat, then at's body as one quoted line. The body can be
// a bot's or an MCP server's words (Invariant 5), so it is set apart: none
// of its lines can pass for the server's.
func (a *agent) emailText(at port.Attention) string {
	var lines []string

	if a.notices.origin != "" {
		lines = append(lines, "Open the chat: "+a.notices.origin+"/?bot="+url.QueryEscape(string(at.Bot)))
	}

	if body := strings.Join(strings.Fields(at.Body), " "); body != "" {
		lines = append(lines, "The notification says:", "> "+body)
	}

	return strings.Join(lines, "\n\n")
}

// pushDelivery is the push rung of at to the live subscriptions of owner.
func (a *agent) pushDelivery(ctx context.Context, tx port.RepoTx, at port.Attention, owner port.AccountID) (delivery, error) {
	// StartEscalation made the key before the escalator ran.
	key, err := tx.PushKey(ctx)
	if err != nil {
		return delivery{}, fmt.Errorf("the server's VAPID key: %w", err)
	}

	subs, err := liveSubscriptions(ctx, tx, owner, time.Now())
	if err != nil {
		return delivery{}, err
	}

	payload, err := json.Marshal(at.Push())
	if err != nil {
		return delivery{}, err
	}

	urgency := port.PushUrgencyNormal
	if len(at.Kind.Ladder()) > 2 {
		urgency = port.PushUrgencyHigh
	}

	return delivery{key: key, subs: subs, push: port.PushMessage{Payload: payload, TTL: pushTTL, Urgency: urgency}}, nil
}

// liveSubscriptions returns owner's subscriptions whose session is live at
// now, and deletes those of a session that was revoked or is past its
// refresh expiry: the device signed out or can no longer sign in.
func liveSubscriptions(ctx context.Context, tx port.RepoTx, owner port.AccountID, now time.Time) ([]port.PushSubscription, error) {
	subs, err := tx.PushSubscriptions(ctx, owner)
	if err != nil {
		return nil, err
	}

	live := subs[:0]

	for _, sub := range subs {
		s, err := tx.Session(ctx, sub.Session)
		if err != nil {
			return nil, err
		}

		if !s.Revoked && now.Before(s.Current.RefreshExpiresAt) {
			live = append(live, sub)

			continue
		}

		if err := tx.DeletePushSubscription(ctx, sub.ID); err != nil {
			return nil, err
		}
	}

	return live, nil
}

// queueRung queues rung behind the earlier rungs of owner's, and starts
// owner's sender when none runs.
func (a *agent) queueRung(ctx context.Context, owner port.AccountID, rung queuedRung) {
	n := a.notices

	n.mu.Lock()
	defer n.mu.Unlock()

	if n.queued == nil {
		n.queued = map[port.AccountID][]queuedRung{}
	}

	q, running := n.queued[owner]
	n.queued[owner] = append(q, rung)

	if !running {
		n.senders.Go(func() { a.sendQueued(ctx, owner) })
	}
}

// sendQueued sends owner's queued rungs in order until none is left. Once
// ctx ends, a rung still queued is dropped: it was taken, and a rung goes
// out at most once.
func (a *agent) sendQueued(ctx context.Context, owner port.AccountID) {
	for {
		rung, ok := a.notices.next(owner)
		if !ok {
			return
		}

		if ctx.Err() != nil {
			slog.WarnContext(ctx, "the escalation stopped before a rung went out", "attention", rung.id)

			continue
		}

		d, err := a.rungDelivery(ctx, rung)
		if err != nil {
			slog.WarnContext(ctx, "a rung could not be read for its send", "attention", rung.id, "err", err)

			continue
		}

		a.sendRung(ctx, rung.id, d)
	}
}

// next takes owner's oldest queued rung, and ends owner's sender when it
// has none.
func (n *notices) next(owner port.AccountID) (queuedRung, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()

	q := n.queued[owner]
	if len(q) == 0 {
		delete(n.queued, owner)

		return queuedRung{}, false
	}

	n.queued[owner] = q[1:]

	return q[0], true
}

// sendRung sends d for attention id: its pushes, each bounded by the push
// adapter, then its email. A failure stays in the log: the rung is
// taken, and the next rung, or the person's next look at the app, follows.
// A subscription its push service forgot is deleted.
func (a *agent) sendRung(ctx context.Context, id port.AttentionID, d delivery) {
	for _, sub := range d.subs {
		a.push(ctx, id, d, sub)
	}

	if d.email != nil {
		if err := a.notices.mailer.SendNotice(ctx, *d.email); err != nil {
			slog.WarnContext(ctx, "a notification email failed", "attention", id, "err", err)
		}
	}
}

// push sends d's push of attention id to sub.
func (a *agent) push(ctx context.Context, id port.AttentionID, d delivery, sub port.PushSubscription) {
	err := a.notices.pusher.Push(ctx, d.key, sub, d.push)

	switch {
	case errors.Is(err, port.ErrPushGone):
		err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
			return tx.DeletePushSubscription(ctx, sub.ID)
		})
		if err != nil && !errors.Is(err, port.ErrNotFound) {
			slog.WarnContext(ctx, "a push subscription its push service forgot could not be deleted", "subscription", sub.ID, "err", err)
		}
	case err != nil:
		slog.WarnContext(ctx, "a push failed", "attention", id, "subscription", sub.ID, "err", err)
	}
}
