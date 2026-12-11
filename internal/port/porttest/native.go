package porttest

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"fmt"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// nativeChecks are the contracts of the stores the native apps and the
// escalation of attentions rely on.
var nativeChecks = []check{
	{"AppCodeTakenOnce", checkAppCodeTakenOnce},
	{"AppCodeRefusesBadShapes", checkAppCodeRefusesBadShapes},
	{"RaceToTakeAppCode", checkRaceToTakeAppCode},
	{"LapsedAppCodesDeleted", checkLapsedAppCodesDeleted},
	{"PushKeyOnceForGood", checkPushKeyOnceForGood},
	{"PushSubscriptionRoundTrip", checkPushSubscriptionRoundTrip},
	{"PushSubscriptionEndpointUnique", checkPushSubscriptionEndpointUnique},
	{"PushSubscriptionsFollowSessions", checkPushSubscriptionsFollowSessions},
	{"AttentionRoundTrip", checkAttentionRoundTrip},
	{"AttentionRungTakenOnce", checkAttentionRungTakenOnce},
	{"AttentionLadderMayStopAtPush", checkAttentionLadderMayStopAtPush},
	{"AttentionFirstEndWins", checkAttentionFirstEndWins},
	{"RaceToEscalateAttention", checkRaceToEscalateAttention},
	{"RaceToEndAttention", checkRaceToEndAttention},
	{"DueAttentionsInOrder", checkDueAttentionsInOrder},
	{"OpenAttentionsPerBot", checkOpenAttentionsPerBot},
}

func newAppCode(account port.AccountID) port.AppCodeRecord {
	return port.AppCodeRecord{
		Hash: newHash(), Account: account, Redirect: port.AppSchemeRedirect,
		Challenge: port.CodeVerifier(rand.Text() + rand.Text()).Challenge(), ExpiresAt: created.Add(port.AppCodeLifetime),
	}
}

func createAppCode(rec port.AppCodeRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateAppCode(ctx, rec) }
}

func takeAppCode(h port.TokenHash) func(ctx context.Context, tx port.RepoTx) (port.AppCodeRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.AppCodeRecord, error) { return tx.TakeAppCode(ctx, h) }
}

// checkAppCodeTakenOnce: a code comes back whole from its one take, and is
// gone after; a taken hash conflicts.
func checkAppCodeTakenOnce(t *testing.T, repo port.Repo) {
	rec := newAppCode(addAccount(t, repo, "acc-ada", "ada@example.com").ID)
	rec.Redirect = "http://[::1]:49152/oauth/callback"
	commit(t, repo, createAppCode(rec))

	failsWith(t, repo, port.ErrConflict, createAppCode(rec))
	deepEqual(t, "taken code", read(t, repo, takeAppCode(rec.Hash)), rec)
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeAppCode(rec.Hash)))
}

// checkAppCodeRefusesBadShapes: a code of a missing account, or with a
// redirect or challenge that fails Validate, is refused.
func checkAppCodeRefusesBadShapes(t *testing.T, repo port.Repo) {
	account := addAccount(t, repo, "acc-ada", "ada@example.com").ID

	missing := newAppCode("acc-nobody")
	refused(t, repo, "code of a missing account", createAppCode(missing))

	badRedirect := newAppCode(account)
	badRedirect.Redirect = "http://localhost:8080/oauth/callback"
	refused(t, repo, "code with a localhost redirect", createAppCode(badRedirect))

	badChallenge := newAppCode(account)
	badChallenge.Challenge = "plain-verifier-sent-as-its-own-challenge-0123456789"
	refused(t, repo, "code with a plain challenge", createAppCode(badChallenge))
}

// checkRaceToTakeAppCode: of takes racing on one code, exactly one gets it.
func checkRaceToTakeAppCode(t *testing.T, repo port.Repo) {
	rec := newAppCode(addAccount(t, repo, "acc-ada", "ada@example.com").ID)
	commit(t, repo, createAppCode(rec))

	oneWins(t, race(t, repo, func(int) txFunc { return onlyErr(takeAppCode(rec.Hash)) }), port.ErrNotFound)
}

// checkLapsedAppCodesDeleted: deleting the lapsed codes deletes those whose
// expiry is not after the time given, at the instant included, and keeps
// the rest; each account's codes are counted apart.
func checkLapsedAppCodesDeleted(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID

	lapsed, lapsing, live := newAppCode(ada), newAppCode(ada), newAppCode(bob)
	lapsed.ExpiresAt = created.Add(-time.Second)
	lapsing.ExpiresAt = created.Add(500 * time.Millisecond)
	live.ExpiresAt = created.Add(time.Second + time.Nanosecond)

	for _, rec := range []port.AppCodeRecord{lapsed, lapsing, live} {
		commit(t, repo, createAppCode(rec))
	}

	deepEqual(t, "ada's codes", read(t, repo, countAppCodes(ada)), 2)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.DeleteLapsedAppCodes(ctx, created.Add(500*time.Millisecond))
	})

	deepEqual(t, "ada's codes after the lapsed went", read(t, repo, countAppCodes(ada)), 0)
	deepEqual(t, "bob's codes after the lapsed went", read(t, repo, countAppCodes(bob)), 1)
	deepEqual(t, "the live code", read(t, repo, takeAppCode(live.Hash)), live)
}

func countAppCodes(account port.AccountID) func(ctx context.Context, tx port.RepoTx) (int, error) {
	return func(ctx context.Context, tx port.RepoTx) (int, error) { return tx.CountAppCodes(ctx, account) }
}

func pushKey(ctx context.Context, tx port.RepoTx) (port.PushKey, error) { return tx.PushKey(ctx) }

func createPushKey(k port.PushKey) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreatePushKey(ctx, k) }
}

// checkPushKeyOnceForGood: there is no key before the first, a key that is
// not ECDSA P-256 is refused, the first comes back as it went in, and a
// second conflicts and leaves the first.
func checkPushKeyOnceForGood(t *testing.T, repo port.Repo) {
	failsWith(t, repo, port.ErrNotFound, onlyErr(pushKey))
	refused(t, repo, "a key that is no PKCS #8", createPushKey(port.PushKey{PKCS8: []byte("not a key")}))

	first, err := port.NewPushKey()
	if err != nil {
		t.Fatal(err)
	}
	commit(t, repo, createPushKey(first))

	second, err := port.NewPushKey()
	if err != nil {
		t.Fatal(err)
	}
	failsWith(t, repo, port.ErrConflict, createPushKey(second))
	deepEqual(t, "push key", read(t, repo, pushKey), first)
}

// newPushSubscription returns subscription id of session, at an endpoint
// named for the ID, with keys a browser would make.
func newPushSubscription(t *testing.T, id port.PushSubscriptionID, session port.SessionID, at time.Time) port.PushSubscription {
	t.Helper()

	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}

	return port.PushSubscription{
		ID: id, Session: session, Endpoint: "https://push.example.com/send/" + string(id),
		P256DH: key.PublicKey().Bytes(), Auth: auth, CreatedAt: at,
	}
}

func putPush(s port.PushSubscription) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.PutPushSubscription(ctx, s) }
}

func pushesOf(account port.AccountID) func(ctx context.Context, tx port.RepoTx) ([]port.PushSubscription, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.PushSubscription, error) {
		return tx.PushSubscriptions(ctx, account)
	}
}

func deletePush(id port.PushSubscriptionID) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.DeletePushSubscription(ctx, id) }
}

// checkPushSubscriptionRoundTrip: subscriptions come back whole, oldest
// first; one of a missing session or with a bad key is refused; a deleted
// one is gone.
func checkPushSubscriptionRoundTrip(t *testing.T, repo port.Repo) {
	s := addSession(t, repo)
	later := newPushSubscription(t, "push-a", s.ID, created.Add(time.Second))
	earlier := newPushSubscription(t, "push-b", s.ID, created)
	commit(t, repo, putPush(later))
	commit(t, repo, putPush(earlier))

	deepEqual(t, "subscriptions", read(t, repo, pushesOf(s.AccountID)), []port.PushSubscription{earlier, later})

	refused(t, repo, "subscription of a missing session",
		putPush(newPushSubscription(t, "push-c", "ses-nobody", created)))

	badKey := newPushSubscription(t, "push-d", s.ID, created)
	badKey.P256DH = badKey.P256DH[:33]
	refused(t, repo, "subscription with a compressed point", putPush(badKey))

	commit(t, repo, deletePush(later.ID))
	failsWith(t, repo, port.ErrNotFound, deletePush(later.ID))
	deepEqual(t, "subscriptions after a delete", read(t, repo, pushesOf(s.AccountID)), []port.PushSubscription{earlier})
}

// checkPushSubscriptionEndpointUnique: subscribing an endpoint again
// replaces its earlier subscription, even another session's; an ID that
// another endpoint holds conflicts and changes nothing.
func checkPushSubscriptionEndpointUnique(t *testing.T, repo port.Repo) {
	ada := addSession(t, repo)
	grace := newSession("ses-grace", addAccount(t, repo, "acc-grace", "grace@example.com").ID)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateSession(ctx, grace) })

	first := newPushSubscription(t, "push-ada", ada.ID, created)
	commit(t, repo, putPush(first))

	other := newPushSubscription(t, "push-other", ada.ID, created)
	commit(t, repo, putPush(other))

	stolen := newPushSubscription(t, "push-ada", grace.ID, created)
	stolen.Endpoint = "https://push.example.com/send/elsewhere"
	failsWith(t, repo, port.ErrConflict, putPush(stolen))

	again := newPushSubscription(t, "push-grace", grace.ID, created.Add(time.Minute))
	again.Endpoint = first.Endpoint
	commit(t, repo, putPush(again))

	deepEqual(t, "ada's after grace took the browser", read(t, repo, pushesOf(ada.AccountID)), []port.PushSubscription{other})
	deepEqual(t, "grace's", read(t, repo, pushesOf(grace.AccountID)), []port.PushSubscription{again})
}

// checkPushSubscriptionsFollowSessions: an account's list holds the
// subscriptions of all its sessions, revoked ones too, and no other
// account's.
func checkPushSubscriptionsFollowSessions(t *testing.T, repo port.Repo) {
	first := addSession(t, repo)
	second := newSession("ses-ada-2", first.AccountID)
	stranger := newSession("ses-grace", addAccount(t, repo, "acc-grace", "grace@example.com").ID)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.CreateSession(ctx, second); err != nil {
			return err
		}

		if err := tx.CreateSession(ctx, stranger); err != nil {
			return err
		}

		return tx.RevokeSession(ctx, first.ID)
	})

	a := newPushSubscription(t, "push-1", first.ID, created)
	b := newPushSubscription(t, "push-2", second.ID, created.Add(time.Second))
	c := newPushSubscription(t, "push-3", stranger.ID, created)
	for _, s := range []port.PushSubscription{a, b, c} {
		commit(t, repo, putPush(s))
	}

	deepEqual(t, "ada's", read(t, repo, pushesOf(first.AccountID)), []port.PushSubscription{a, b})
	deepEqual(t, "an account with none", read(t, repo, pushesOf("acc-nobody")), []port.PushSubscription(nil))
}

func newAttention(id port.AttentionID, bot port.BotID, kind port.AttentionKind, raised time.Time) port.Attention {
	return port.Attention{
		ID: id, Bot: bot, Kind: kind, Subject: "apr-" + string(id),
		Title: "Scout needs your approval: Send an email", Body: "To ada@example.com",
		Stage: port.StageNotified, RaisedAt: raised, NextAt: raised.Add(time.Minute),
	}
}

func createAttention(a port.Attention) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateAttention(ctx, a) }
}

func attentionOf(id port.AttentionID) func(ctx context.Context, tx port.RepoTx) (port.Attention, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.Attention, error) { return tx.Attention(ctx, id) }
}

func escalate(id port.AttentionID, to port.AttentionStage, next time.Time) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.EscalateAttention(ctx, id, to, next) }
}

func endAttention(id port.AttentionID, end port.AttentionEnd) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.EndAttention(ctx, id, end) }
}

func acknowledged(by port.SessionID) port.AttentionEnd {
	return port.AttentionEnd{Outcome: port.AttentionAcknowledged, At: created.Add(30 * time.Second), By: by}
}

// checkAttentionRoundTrip: an attention comes back whole, with the time it
// lapses at, which a rung leaves as it is; a taken ID conflicts; one of a
// missing bot, one that fails Check and one that has ended already are
// refused.
func checkAttentionRoundTrip(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	a := newAttention("att-1", bot.ID, port.AttentionApproval, created)
	commit(t, repo, createAttention(a))

	deepEqual(t, "attention", read(t, repo, attentionOf(a.ID)), a)
	failsWith(t, repo, port.ErrConflict, createAttention(a))
	failsWith(t, repo, port.ErrNotFound, onlyErr(attentionOf("att-none")))

	refused(t, repo, "attention of a missing bot", createAttention(newAttention("att-2", "bot-none", port.AttentionApproval, created)))

	noNext := newAttention("att-3", bot.ID, port.AttentionApproval, created)
	noNext.NextAt = time.Time{}
	refused(t, repo, "attention with a rung to come and no time for it", createAttention(noNext))

	ended := newAttention("att-4", bot.ID, port.AttentionApproval, created)
	end := acknowledged("ses-ada")
	ended.End = &end
	refused(t, repo, "attention that has ended", createAttention(ended))

	lapsing := newAttention("att-5", bot.ID, port.AttentionMCPQuestion, created)
	lapsing.LapsesAt = created.Add(5 * time.Minute)
	commit(t, repo, createAttention(lapsing))
	deepEqual(t, "attention that lapses", read(t, repo, attentionOf(lapsing.ID)), lapsing)

	lapsing.Stage, lapsing.NextAt = port.StagePushed, created.Add(200*time.Second)
	commit(t, repo, escalate(lapsing.ID, lapsing.Stage, lapsing.NextAt))
	deepEqual(t, "attention that lapses, after its push", read(t, repo, attentionOf(lapsing.ID)), lapsing)
}

// checkAttentionRungTakenOnce: each rung is taken once and in order; the
// last rung has no next time, and a kind that stops at Web Push has no
// email rung.
func checkAttentionRungTakenOnce(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	card := newAttention("att-card", bot.ID, port.AttentionApproval, created)
	failed := newAttention("att-failed", bot.ID, port.AttentionTaskFailed, created)
	commit(t, repo, createAttention(card))
	commit(t, repo, createAttention(failed))

	pushAt, emailAt := created.Add(time.Minute), created.Add(10*time.Minute)
	failsWith(t, repo, port.ErrConflict, escalate(card.ID, port.StageEmailed, time.Time{}))
	commit(t, repo, escalate(card.ID, port.StagePushed, emailAt))
	failsWith(t, repo, port.ErrConflict, escalate(card.ID, port.StagePushed, emailAt))
	refused(t, repo, "the last rung with a next time", escalate(card.ID, port.StageEmailed, emailAt.Add(time.Hour)))
	commit(t, repo, escalate(card.ID, port.StageEmailed, time.Time{}))
	failsWith(t, repo, port.ErrNotFound, escalate("att-none", port.StagePushed, pushAt))

	got := read(t, repo, attentionOf(card.ID))
	equal(t, "stage", got.Stage, port.StageEmailed)
	equal(t, "next", got.NextAt.IsZero(), true)

	commit(t, repo, escalate(failed.ID, port.StagePushed, time.Time{}))
	failsWith(t, repo, port.ErrConflict, escalate(failed.ID, port.StageEmailed, time.Time{}))
}

// checkAttentionLadderMayStopAtPush: a card takes its push rung with no next
// time, for an address the server does not mail, and is then never due. No
// other rung may go without its time.
func checkAttentionLadderMayStopAtPush(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	card := newAttention("att-card", bot.ID, port.AttentionApproval, created)
	commit(t, repo, createAttention(card))
	commit(t, repo, escalate(card.ID, port.StagePushed, time.Time{}))

	got := read(t, repo, attentionOf(card.ID))
	equal(t, "stage", got.Stage, port.StagePushed)
	equal(t, "next", got.NextAt.IsZero(), true)

	due := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Attention, error) {
		return tx.DueAttentions(ctx, created.Add(24*time.Hour), 10)
	})
	equal(t, "attentions due", len(due), 0)

	untimed := newAttention("att-untimed", bot.ID, port.AttentionApproval, created)
	untimed.NextAt = time.Time{}
	refused(t, repo, "a raised attention without its push time", createAttention(untimed))
}

// checkAttentionFirstEndWins: the first end stays; a second end and a rung
// after the end conflict; an end that fails Check is refused.
func checkAttentionFirstEndWins(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	a := newAttention("att-1", bot.ID, port.AttentionSecureForm, created)
	commit(t, repo, createAttention(a))

	refused(t, repo, "an acknowledgement without its session", endAttention(a.ID, port.AttentionEnd{Outcome: port.AttentionAcknowledged, At: created}))
	refused(t, repo, "a resolution naming a session", endAttention(a.ID, port.AttentionEnd{Outcome: port.AttentionResolved, At: created, By: "ses-ada"}))

	first := acknowledged("ses-phone")
	commit(t, repo, endAttention(a.ID, first))
	failsWith(t, repo, port.ErrConflict, endAttention(a.ID, port.AttentionEnd{Outcome: port.AttentionResolved, At: created.Add(time.Hour)}))
	failsWith(t, repo, port.ErrConflict, escalate(a.ID, port.StagePushed, created.Add(10*time.Minute)))
	failsWith(t, repo, port.ErrNotFound, endAttention("att-none", first))

	want := a
	want.End = &first
	deepEqual(t, "ended attention", read(t, repo, attentionOf(a.ID)), want)
}

// checkRaceToEscalateAttention: of schedulers racing to take one rung,
// exactly one takes it, so one push goes out.
func checkRaceToEscalateAttention(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	a := newAttention("att-1", bot.ID, port.AttentionMCPQuestion, created)
	commit(t, repo, createAttention(a))

	oneWins(t, race(t, repo, func(int) txFunc { return escalate(a.ID, port.StagePushed, created.Add(10*time.Minute)) }), port.ErrConflict)
}

// checkRaceToEndAttention: of devices and resolutions racing to end one
// attention, exactly one ends it, and it keeps that end.
func checkRaceToEndAttention(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	a := newAttention("att-1", bot.ID, port.AttentionApproval, created)
	commit(t, repo, createAttention(a))

	end := func(i int) port.AttentionEnd {
		if i%2 == 0 {
			return port.AttentionEnd{Outcome: port.AttentionResolved, At: created.Add(time.Duration(i) * time.Second)}
		}

		return port.AttentionEnd{Outcome: port.AttentionAcknowledged, At: created.Add(time.Duration(i) * time.Second), By: port.SessionID(fmt.Sprintf("ses-%d", i))}
	}

	winner := oneWins(t, race(t, repo, func(i int) txFunc { return endAttention(a.ID, end(i)) }), port.ErrConflict)
	deepEqual(t, "end", *read(t, repo, attentionOf(a.ID)).End, end(winner))
}

// checkDueAttentionsInOrder: only open attentions with a rung due at or
// before the time come back, by due time then ID, up to the limit. The due
// times differ in their written width, so a store that compares them as
// text sorts them wrong.
func checkDueAttentionsInOrder(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	at := time.Date(2026, 12, 8, 9, 31, 0, 0, time.UTC)

	whole := newAttention("att-whole", bot.ID, port.AttentionApproval, at.Add(-time.Minute))
	fraction := newAttention("att-fraction", bot.ID, port.AttentionApproval, at.Add(-time.Minute-500*time.Millisecond))
	tie := newAttention("att-a-tie", bot.ID, port.AttentionMessage, at.Add(-time.Minute))
	later := newAttention("att-later", bot.ID, port.AttentionApproval, at.Add(-time.Minute+time.Nanosecond))
	ended := newAttention("att-ended", bot.ID, port.AttentionApproval, at.Add(-2*time.Minute))
	last := newAttention("att-last", bot.ID, port.AttentionTaskFailed, at.Add(-2*time.Minute))
	for _, a := range []port.Attention{whole, fraction, tie, later, ended, last} {
		commit(t, repo, createAttention(a))
	}
	commit(t, repo, endAttention(ended.ID, acknowledged("ses-ada")))
	commit(t, repo, escalate(last.ID, port.StagePushed, time.Time{}))

	due := func(limit int) func(ctx context.Context, tx port.RepoTx) ([]port.Attention, error) {
		return func(ctx context.Context, tx port.RepoTx) ([]port.Attention, error) {
			return tx.DueAttentions(ctx, at, limit)
		}
	}

	deepEqual(t, "due", read(t, repo, due(10)), []port.Attention{fraction, tie, whole})
	deepEqual(t, "due, two", read(t, repo, due(2)), []port.Attention{fraction, tie})
	deepEqual(t, "due, none asked", read(t, repo, due(0)), []port.Attention(nil))
}

// checkOpenAttentionsPerBot: a bot's open attentions come back by raise
// time, without the ended ones or another bot's.
func checkOpenAttentionsPerBot(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	other := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(other))

	second := newAttention("att-2", bot.ID, port.AttentionApproval, created.Add(time.Second))
	first := newAttention("att-1", bot.ID, port.AttentionMemoryEntry, created)
	ended := newAttention("att-0", bot.ID, port.AttentionApproval, created)
	elsewhere := newAttention("att-x", other.ID, port.AttentionApproval, created)
	for _, a := range []port.Attention{second, first, ended, elsewhere} {
		commit(t, repo, createAttention(a))
	}
	commit(t, repo, endAttention(ended.ID, port.AttentionEnd{Outcome: port.AttentionResolved, At: created}))

	open := func(ctx context.Context, tx port.RepoTx) ([]port.Attention, error) {
		return tx.OpenAttentions(ctx, bot.ID)
	}
	deepEqual(t, "open", read(t, repo, open), []port.Attention{first, second})
}
