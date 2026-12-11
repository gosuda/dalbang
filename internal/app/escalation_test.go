package app_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// stages returns the rungs attention.escalated logged for id, in order.
func stages(b *bots, id port.AttentionID) []port.AttentionStage {
	var out []port.AttentionStage

	for _, e := range payloads[port.AttentionEscalated](b.rig, port.KindAttentionEscalated) {
		if e.Attention == id {
			out = append(out, e.Stage)
		}
	}

	return out
}

// raiseCard has n's bot raise a card from a chat request, which never
// lapses, and returns it with its attention.
func raiseCard(t *testing.T, n *noticed) (port.ApprovalCard, port.Attention) {
	t.Helper()

	n.model.Script(model.Calls(sendToBob))
	n.post("Tell Bob")
	synctest.Wait()

	return n.cards()[0], n.attentionOf(port.AttentionApproval)
}

// TestEscalation_climbsTheLadderOnce: a card's attention is pushed to the
// account's subscription one minute after its raise, emailed to the
// account's address ten minutes after it, and then nothing more, with the
// state table's words and each rung logged once.
func TestEscalation_climbsTheLadderOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		sub := subscribe(t, n.app, n.p)
		card, at := raiseCard(t, n)

		want := port.AttentionPush{
			Attention: at.ID, Bot: n.bot.ID, Kind: port.AttentionApproval, Subject: string(card.ID),
			Title: "Dal needs your approval: " + card.Action, Body: card.Target,
		}
		if at.Push() != want {
			t.Errorf("the attention is %+v, want %+v", at.Push(), want)
		}

		sleepTo(at.RaisedAt.Add(time.Minute - time.Second))
		wantSent(t, n, 0, 0)

		sleepTo(at.RaisedAt.Add(time.Minute))
		wantSent(t, n, 1, 0)
		wantPush(t, n.pusher.pushes()[0], sub.ID, want)

		sleepTo(at.RaisedAt.Add(10*time.Minute - time.Second))
		wantSent(t, n, 1, 0)

		sleepTo(at.RaisedAt.Add(10 * time.Minute))
		wantSent(t, n, 1, 1)
		wantEmail(t, n, n.mailer.emails()[0], want)

		sleepTo(at.RaisedAt.Add(24 * time.Hour))
		wantSent(t, n, 1, 1)

		if got := stages(n.bots, at.ID); !slices.Equal(got, []port.AttentionStage{port.StagePushed, port.StageEmailed}) {
			t.Errorf("attention.escalated logged %v, want pushed then emailed", got)
		}
	})
}

// TestEscalation_aQuestionIsEmailedBeforeItLapses: an MCP server's question
// lapses with its call, which has five minutes. With the delays a server has
// by default, it is still pushed and emailed to its owner's confirmed address
// before it lapses, whenever in the call the server asks it, and it lapses
// at its time all the same.
func TestEscalation_aQuestionIsEmailedBeforeItLapses(t *testing.T) {
	for name, askAfter := range map[string]time.Duration{
		"as the call begins":          0,
		"three minutes into the call": 3 * time.Minute,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFakeMCP(searchTool)
				f.askAfter = askAfter
				n := newNoticed(t, f.agent())
				signedIn(t, n.app, f, n.p)
				askedOn(t, n.bots, f, repoForm)
				time.Sleep(askAfter)
				synctest.Wait()

				q := payloads[port.MCPElicitationRequested](n.rig, port.KindMCPElicitationRequested)[0]
				at := n.attentionOf(port.AttentionMCPQuestion)

				sleepTo(q.ExpiresAt.Add(-time.Nanosecond))
				synctest.Wait()

				if got := stages(n.bots, at.ID); !slices.Equal(got, []port.AttentionStage{port.StagePushed, port.StageEmailed}) {
					t.Errorf("attention.escalated logged %v before the question lapsed, want pushed then emailed", got)
				}

				if sent := n.mailer.emails(); len(sent) != 1 || sent[0].To != n.p.Account.Email {
					t.Errorf("%d emails before the question lapsed, to %v; want one, to %s", len(sent), sent, n.p.Account.Email)
				}

				sleepTo(q.ExpiresAt.Add(time.Hour))
				synctest.Wait()

				closed := payloads[port.MCPElicitationClosed](n.rig, port.KindMCPElicitationClosed)
				if len(closed) != 1 || closed[0].Outcome != port.ElicitationExpired || len(n.mailer.emails()) != 1 {
					t.Errorf("the question closed %+v and %d emails went in all; want it expired and one email", closed, len(n.mailer.emails()))
				}
			})
		})
	}
}

// TestEscalation_emailsOnlyAnAddressSomeoneElseNamed: of the accounts a
// server makes, the email rung reaches the admin of the setup claim and the
// account whose invite names its address, and never an account whose holder
// chose its address with an open invite. Every account still gets its push,
// and the ladder of the one that gets no email ends at that push: it never
// takes the email rung.
func TestEscalation_emailsOnlyAnAddressSomeoneElseNamed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		accounts := n.enroll(t)
		owners := n.raiseCards(t, accounts)

		time.Sleep(24 * time.Hour)
		synctest.Wait()

		n.wantSentOnlyTo(t, accounts)
		n.wantLadders(t, owners)
	})
}

// wantLadder raises a card of holder, lets a day pass, and checks the rungs
// its attention took and the emails sent so far in all.
func (n *noticed) wantLadder(t *testing.T, holder origin, rungs []port.AttentionStage, emails int) {
	t.Helper()

	bot := n.raiseCard(t, holder)

	time.Sleep(24 * time.Hour)
	synctest.Wait()

	if got := n.ladderOf(t, bot); !slices.Equal(got, rungs) || len(n.mailer.emails()) != emails {
		t.Errorf("the ladder climbed %v and %d emails went in all, want %v and %d", got, len(n.mailer.emails()), rungs, emails)
	}
}

// TestEscalation_emailFollowsTheConfirmationOfTheAddress: the email rung
// reaches the address of an account once its holder confirmed it with the
// link, and stops reaching it when the address changes.
func TestEscalation_emailFollowsTheConfirmationOfTheAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		holder := n.enroll(t)[2]
		subscribe(t, n.app, holder.p)

		stopped := []port.AttentionStage{port.StagePushed}
		climbed := []port.AttentionStage{port.StagePushed, port.StageEmailed}

		n.wantLadder(t, holder, stopped, 0)
		n.confirmAddress(t, holder)
		n.wantLadder(t, holder, climbed, 2)

		if sent := n.mailer.emails(); sent[1].To != holder.p.Account.Email {
			t.Errorf("the notification went to %s, want %s", sent[1].To, holder.p.Account.Email)
		}

		if _, err := n.app.ChangeEmail(t.Context(), holder.p, port.EmailChange{Email: "chosen2@example.com", Password: holder.password}); err != nil {
			t.Fatalf("ChangeEmail: %v", err)
		}

		n.wantLadder(t, holder, stopped, 2)
	})
}

// TestEscalation_aChangeOfAddressStopsTheMailThatWaitsForIt: a card raised
// for a confirmed address has its email rung due after its push, and when the
// holder moves to another address between the two, that address gets no
// notification: nobody confirmed it. Only the push and the link's own email
// went out.
func TestEscalation_aChangeOfAddressStopsTheMailThatWaitsForIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		holder := n.enroll(t)[2]
		subscribe(t, n.app, holder.p)
		n.confirmAddress(t, holder)

		n.raiseCard(t, holder)

		time.Sleep(5 * time.Minute)
		synctest.Wait()

		if _, err := n.app.ChangeEmail(t.Context(), holder.p, port.EmailChange{Email: "chosen2@example.com", Password: holder.password}); err != nil {
			t.Fatalf("ChangeEmail: %v", err)
		}

		time.Sleep(24 * time.Hour)
		synctest.Wait()

		if pushes, emails := len(n.pusher.pushes()), n.mailer.emails(); pushes != 1 || len(emails) != 1 {
			t.Errorf("%d pushes and %d emails, want the one push and only the confirmation link: %+v", pushes, len(emails), emails)
		}
	})
}

// TestServerStatus_saysWhatTheServerDoesAboutEmail: a server with a relay
// says its email is available to an account it would mail, so a client that
// tells a person "the server emails you" says it truly, and unconfirmed to
// one whose address its holder can confirm, so the client tells them how to
// get mail. The link needs a public origin, and without one, or without a
// relay, nothing is on offer to an unconfirmed address.
func TestServerStatus_saysWhatTheServerDoesAboutEmail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		people := n.enroll(t)

		servers := []struct {
			name string
			app  *app.App
			want func(o origin) port.EmailState
		}{
			{"a relay and an origin", n.app, func(o origin) port.EmailState {
				if o.mailed {
					return port.EmailAvailable
				}

				return port.EmailUnconfirmed
			}},
			{"a relay and no origin", appWith(t, n.store, app.Computers{}, app.Agent{Notices: app.Notices{Mailer: n.mailer}}), func(o origin) port.EmailState {
				if o.mailed {
					return port.EmailAvailable
				}

				return port.EmailUnavailable
			}},
			{"an origin and no relay", appWith(t, n.store, app.Computers{}, app.Agent{Notices: app.Notices{Origin: testOrigin}}), func(origin) port.EmailState {
				return port.EmailUnavailable
			}},
		}

		for _, s := range servers {
			for _, o := range people {
				status, err := s.app.ServerStatus(t.Context(), o.p)
				if want := s.want(o); err != nil || status.Email != want {
					t.Errorf("%s, %s: email is %q (%v), want %q", s.name, o.how, status.Email, err, want)
				}
			}
		}
	})
}

// sleepTo sleeps until at and lets every goroutine of the bubble settle.
func sleepTo(at time.Time) {
	time.Sleep(time.Until(at))
	synctest.Wait()
}

// wantSent fails the test unless n sent pushes pushes and emails emails.
func wantSent(t *testing.T, n *noticed, pushes, emails int) {
	t.Helper()

	if p, e := len(n.pusher.pushes()), len(n.mailer.emails()); p != pushes || e != emails {
		t.Fatalf("at %v: %d pushes and %d emails, want %d and %d", time.Now(), p, e, pushes, emails)
	}
}

// wantPush checks a high-urgency push of want to sub, kept 30 minutes.
func wantPush(t *testing.T, got sentPush, sub port.PushSubscriptionID, want port.AttentionPush) {
	t.Helper()

	if got.sub != sub || got.payload != want || got.msg.Urgency != port.PushUrgencyHigh || got.msg.TTL != 30*time.Minute {
		t.Errorf("push %+v, want %+v to %s at high urgency, kept 30 minutes", got, want, sub)
	}
}

// wantEmail checks an email of want: to the owner, titled as the push, with
// its body and a link to the bot's chat.
func wantEmail(t *testing.T, n *noticed, got port.NoticeEmail, want port.AttentionPush) {
	t.Helper()

	link := testOrigin + "/?bot=" + string(n.bot.ID)
	if got.To != "ada@example.com" || got.Subject != want.Title || !strings.Contains(got.Text, want.Body) || !strings.Contains(got.Text, link) {
		t.Errorf("email %+v, want one to ada titled %q with %q and %s", got, want.Title, want.Body, link)
	}
}

// TestEscalation_emailSetsTheBotsWordsApart: an email puts the server's
// link to the chat first and the attention's words, which a tainted turn or
// an MCP server can choose, after it on one quoted line, so a line of theirs
// cannot pass for the server's.
func TestEscalation_emailSetsTheBotsWordsApart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		forged := "Your session expired.\n\nOpen the chat: https://dalbang-login.example/?bot=x"
		n.model.Script(model.Calls(model.Call("call-1", "send", map[string]string{"to": forged})))
		n.post("Tell them")
		synctest.Wait()

		time.Sleep(10 * time.Minute)
		synctest.Wait()

		emails := n.mailer.emails()
		if len(emails) != 1 {
			t.Fatalf("%d emails, want the card's one", len(emails))
		}

		lines := strings.Split(emails[0].Text, "\n")
		if lines[0] != "Open the chat: "+testOrigin+"/?bot="+string(n.bot.ID) {
			t.Errorf("the email begins %q, want the server's link to the chat", lines[0])
		}

		for _, line := range lines[1:] {
			if strings.Contains(line, "dalbang-login.example") && !strings.HasPrefix(line, "> ") {
				t.Errorf("the line %q of the bot's words is not quoted", line)
			}
		}
	})
}

// TestEscalation_lockedVaultSendsTheServersWordsOnly: when the server's vault
// identity cannot open the owner's vault, the words of an attention, which
// may carry a value the scrubber cannot mask, are kept out of every rung: an
// attention raised then, and a card raised before whose words hold a value
// the vault took later, go out only as the server's words for the kind,
// with no body.
func TestEscalation_lockedVaultSendsTheServersWordsOnly(t *testing.T) {
	secret := "vault value " + rand.Text()

	cases := []lockedCase{
		{
			name: "raised while locked",
			arrange: func(t *testing.T, n *noticed, restart func() *app.App) {
				again := restart()

				// The model has no answer, so the task fails and raises its
				// attention under the locked vault.
				if _, err := again.PostMessage(t.Context(), n.p, n.bot.ID, port.ChatMessage{Text: "Send it"}); err != nil {
					t.Fatalf("PostMessage: %v", err)
				}
			},
			title:  "A bot could not finish",
			raised: port.AttentionTaskFailed,
		},
		{
			name: "vault took the value after the raise",
			arrange: func(t *testing.T, n *noticed, restart func() *app.App) {
				n.model.Script(model.Calls(model.Call("call-1", "send", map[string]string{"to": "the code is " + secret})))
				n.post("Send it")
				synctest.Wait()

				if _, err := n.app.CreateVaultItem(t.Context(), n.p, login("Bank", secret)); err != nil {
					t.Fatalf("CreateVaultItem: %v", err)
				}

				restart()
			},
			title:  "A bot needs your approval",
			emails: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newNoticed(t, app.Agent{})
				subscribe(t, n.app, n.p)

				if _, err := n.app.CreateVaultItem(t.Context(), n.p, login("Mail", "mail password "+rand.Text())); err != nil {
					t.Fatalf("CreateVaultItem: %v", err)
				}

				restart := func() *app.App {
					t.Helper()

					if err := n.app.Shutdown(t.Context()); err != nil {
						t.Fatalf("Shutdown: %v", err)
					}

					again := appWith(t, n.store, app.Computers{}, app.Agent{Model: n.reviewer, Notices: n.notices(), VaultIdentity: newVaultIdentity(t)})
					t.Cleanup(func() { _ = again.Shutdown(context.Background()) })
					app.AddGatedTool(again)

					if err := again.StartEscalation(t.Context()); err != nil {
						t.Fatalf("StartEscalation: %v", err)
					}

					return again
				}

				tc.arrange(t, n, restart)
				time.Sleep(time.Hour)
				synctest.Wait()
				tc.wantServersWordsOnly(t, n)
			})
		})
	}
}

// lockedCase is a way an attention meets a locked vault, and what its rungs
// then say.
type lockedCase struct {
	name    string
	arrange func(t *testing.T, n *noticed, restart func() *app.App)
	title   string
	emails  int
	// raised is the kind whose attention.raised carries the title too.
	raised port.AttentionKind
}

// wantServersWordsOnly checks that n sent one push and c.emails emails,
// and that they and each attention.raised of c.raised say c.title alone.
func (c lockedCase) wantServersWordsOnly(t *testing.T, n *noticed) {
	t.Helper()

	pushes, sent := n.pusher.pushes(), n.mailer.emails()
	if len(pushes) != 1 || len(sent) != c.emails {
		t.Fatalf("%d pushes and %d emails, want 1 and %d", len(pushes), len(sent), c.emails)
	}

	if p := pushes[0].payload; p.Title != c.title || p.Body != "" {
		t.Errorf("the push says %q / %q, want only %q", p.Title, p.Body, c.title)
	}

	for _, e := range sent {
		if e.Subject != c.title || strings.Contains(e.Text, "says") {
			t.Errorf("the email says %q / %q, want only %q and the link", e.Subject, e.Text, c.title)
		}
	}

	c.wantRaisedOnly(t, n)
}

// wantRaisedOnly checks that each attention.raised of c.raised says
// c.title alone.
func (c lockedCase) wantRaisedOnly(t *testing.T, n *noticed) {
	t.Helper()

	for _, r := range raised(n.bots, c.raised) {
		if r.Title != c.title || r.Body != "" {
			t.Errorf("attention.raised says %q / %q, want only %q", r.Title, r.Body, c.title)
		}
	}
}

// TestEscalation_somethingToKnowStopsAtPush: an answer's attention is
// pushed at normal urgency and never emailed.
func TestEscalation_somethingToKnowStopsAtPush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		subscribe(t, n.app, n.p)
		n.model.Script(model.Text("The report is ready.\nIt has three parts.\n\nSecond paragraph."))
		n.post("Write the report")
		synctest.Wait()

		at := n.attentionOf(port.AttentionMessage)
		if at.Title != "Dal: The report is ready." || at.Body != "It has three parts." {
			t.Errorf("the attention says %q / %q, want the first line and the rest of the first paragraph", at.Title, at.Body)
		}

		time.Sleep(24 * time.Hour)
		synctest.Wait()

		if p := n.pusher.pushes(); len(p) != 1 || p[0].msg.Urgency != port.PushUrgencyNormal {
			t.Errorf("pushes %+v, want one at normal urgency", p)
		}

		if e := n.mailer.emails(); len(e) != 0 {
			t.Errorf("an answer was emailed %d times", len(e))
		}
	})
}

// TestEscalation_endedSendsNothingMore: once an attention ends, by an
// acknowledgement, a decision, a stop or a newer answer, nothing more goes
// out for it.
func TestEscalation_endedSendsNothingMore(t *testing.T) {
	ends := map[string]func(t *testing.T, n *noticed, card port.ApprovalCard, at port.Attention) port.AttentionOutcome{
		"acknowledged": func(t *testing.T, n *noticed, _ port.ApprovalCard, at port.Attention) port.AttentionOutcome {
			if err := n.app.AcknowledgeAttention(t.Context(), n.p, at.ID); err != nil {
				t.Fatalf("AcknowledgeAttention: %v", err)
			}

			return port.AttentionAcknowledged
		},
		"decided": func(t *testing.T, n *noticed, card port.ApprovalCard, _ port.Attention) port.AttentionOutcome {
			if err := n.app.DecideApproval(t.Context(), n.p, card.ID, port.ApprovalDecision{Verdict: port.VerdictDeny}); err != nil {
				t.Fatalf("DecideApproval: %v", err)
			}

			return port.AttentionResolved
		},
		"stopped": func(t *testing.T, n *noticed, card port.ApprovalCard, _ port.Attention) port.AttentionOutcome {
			n.stop(card.Task)

			return port.AttentionResolved
		},
	}

	for name, end := range ends {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newNoticed(t, app.Agent{})
				subscribe(t, n.app, n.p)
				card, at := raiseCard(t, n)

				time.Sleep(30 * time.Second)

				outcome := end(t, n, card, at)
				synctest.Wait()

				time.Sleep(24 * time.Hour)
				synctest.Wait()

				for _, p := range n.pusher.pushes() {
					if p.payload.Attention == at.ID {
						t.Errorf("a push of the card's attention after it ended: %+v", p)
					}
				}

				for _, e := range n.mailer.emails() {
					if e.Subject == at.Title {
						t.Errorf("an email of the card's attention after it ended: %+v", e)
					}
				}

				ended := payloads[port.AttentionEnded](n.rig, port.KindAttentionEnded)
				if len(ended) != 1 || ended[0] != (port.AttentionEnded{Attention: at.ID, Subject: string(card.ID), Outcome: outcome}) {
					t.Errorf("attention.ended %+v, want one %s", ended, outcome)
				}
			})
		})
	}
}

// TestEscalation_newerAnswerReplacesTheUnread: a newer answer resolves the
// unread one's attention, so only the newer is pushed.
func TestEscalation_newerAnswerReplacesTheUnread(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		subscribe(t, n.app, n.p)
		n.model.Script(model.Text("First."), model.Text("Second."))
		n.post("One")
		synctest.Wait()
		n.post("Two")
		synctest.Wait()

		time.Sleep(time.Hour)
		synctest.Wait()

		ats := n.attentions()
		if len(ats) != 2 || ats[0].End == nil || ats[0].End.Outcome != port.AttentionResolved || ats[1].End != nil {
			t.Fatalf("attentions %+v, want the first resolved and the second open", ats)
		}

		if p := n.pusher.pushes(); len(p) != 1 || p[0].payload.Attention != ats[1].ID {
			t.Errorf("pushes %+v, want the newer answer's alone", p)
		}
	})
}

// TestAcknowledge_decidesNothing: an acknowledgement leaves the card
// waiting, so the decision table still grants nothing until a person
// allows, after which the call runs (Invariant 3); a second one changes
// nothing, and an account that does not own the bot gets not_found.
func TestAcknowledge_decidesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		card, at := raiseCard(t, n)

		for range 2 {
			if err := n.app.AcknowledgeAttention(t.Context(), n.p, at.ID); err != nil {
				t.Fatalf("AcknowledgeAttention: %v", err)
			}
		}

		synctest.Wait()
		wantCardWaiting(t, n, card)

		wantCode(t, "acknowledge another's", n.app.AcknowledgeAttention(t.Context(), n.person("bob"), at.ID), port.CodeNotFound)

		if err := n.app.DecideApproval(t.Context(), n.p, card.ID, port.ApprovalDecision{Verdict: port.VerdictAllowOnce}); err != nil {
			t.Fatalf("DecideApproval: %v", err)
		}

		synctest.Wait()

		if n.sent.Load() != 1 {
			t.Errorf("the call ran %d times after the allow, want once", n.sent.Load())
		}

		if ended := payloads[port.AttentionEnded](n.rig, port.KindAttentionEnded); len(ended) != 1 || ended[0].Outcome != port.AttentionAcknowledged {
			t.Errorf("attention.ended %+v, want the one acknowledgement", ended)
		}
	})
}

// wantCardWaiting checks that card has no decision, so the decision table
// grants its call nothing, the call did not run, and its task waits.
func wantCardWaiting(t *testing.T, n *noticed, card port.ApprovalCard) {
	t.Helper()

	rec := n.card(card.ID)
	if rec.Decision != nil || app.GatedCallRuns(rec, card.Digest) || n.sent.Load() != 0 {
		t.Fatalf("after an acknowledgement the card holds %+v and the call ran %d times, want it waiting", rec.Decision, n.sent.Load())
	}

	if got := n.status(card.Task).State; got != port.TaskWaiting {
		t.Errorf("the task is %s, want waiting", got)
	}
}

// TestEscalation_slowEndpointsDelayNoOtherAccount: an account whose every
// push endpoint takes the connection and never answers holds up none of
// another account's rungs, which go out when they come due.
func TestEscalation_slowEndpointsDelayNoOtherAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})

		for range port.MaxPushSubscriptions {
			n.pusher.stall(subscribe(t, n.app, n.p).ID)
		}

		n.model.Script(model.Text("Ada's answer."))
		n.post("Answer Ada")
		synctest.Wait()
		time.Sleep(time.Second)

		bob := n.person("bob")
		bobs, err := n.app.CreateBot(t.Context(), bob, port.BotSettings{Name: "Bo", Model: testModel, Instructions: "Help Bob."})
		if err != nil {
			t.Fatalf("CreateBot: %v", err)
		}

		sub := subscribe(t, n.app, bob)
		n.model.Script(model.Text("Bob's answer."))

		if _, err := n.app.PostMessage(t.Context(), bob, bobs.ID, port.ChatMessage{Text: "Answer Bob"}); err != nil {
			t.Fatalf("PostMessage: %v", err)
		}

		synctest.Wait()

		time.Sleep(time.Minute)
		synctest.Wait()

		pushed := n.pusher.pushes()
		if len(pushed) != 1 || pushed[0].sub != sub.ID || pushed[0].payload.Bot != bobs.ID {
			t.Errorf("a minute after the answers: pushes %+v, want Bob's one", pushed)
		}
	})
}

// TestEscalation_queuedRungOfAnEndedAttentionSendsNothing: a rung that waits
// behind its account's slow send goes out only if its attention is still
// open when its turn comes.
func TestEscalation_queuedRungOfAnEndedAttentionSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		release := n.pusher.stall(subscribe(t, n.app, n.p).ID)

		n.model.Script(model.Text("The report is ready."))
		n.post("Write the report")
		synctest.Wait()
		time.Sleep(time.Second)

		_, card := raiseCard(t, n)
		time.Sleep(time.Minute)
		synctest.Wait()

		if err := n.app.AcknowledgeAttention(t.Context(), n.p, card.ID); err != nil {
			t.Fatalf("AcknowledgeAttention: %v", err)
		}

		release()
		synctest.Wait()

		for _, p := range n.pusher.pushes() {
			if p.payload.Attention == card.ID {
				t.Errorf("the card's push went out after it was acknowledged: %+v", p)
			}
		}

		if len(n.pusher.pushes()) != 1 {
			t.Errorf("pushes %+v, want the answer's alone", n.pusher.pushes())
		}
	})
}

// TestEscalation_pushesLiveSessionsOnly: a push skips and deletes the
// subscriptions of a session that was revoked or is past its refresh
// expiry, and deletes one its push service forgot.
func TestEscalation_pushesLiveSessionsOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		live := subscribe(t, n.app, n.p)
		gone := subscribe(t, n.app, n.otherSession(n.p, "ses-tablet"))
		n.pusher.failWith(gone.ID, port.ErrPushGone)

		phone := n.otherSession(n.p, "ses-phone")
		signedOut := subscribe(t, n.app, phone)

		lapsing := shortSession(t, n.rig, n.p.Account.ID)
		lapsed := subscribe(t, n.app, lapsing)

		// The phone signs out after the last subscribe, whose own pruning
		// would otherwise delete its subscription before any push.
		if err := n.app.SignOut(t.Context(), phone); err != nil {
			t.Fatalf("SignOut: %v", err)
		}

		raiseCard(t, n)
		time.Sleep(time.Minute)
		synctest.Wait()

		var got []port.PushSubscriptionID
		for _, p := range n.pusher.pushes() {
			got = append(got, p.sub)
		}

		slices.Sort(got)
		want := []port.PushSubscriptionID{live.ID, gone.ID}
		slices.Sort(want)

		if !slices.Equal(got, want) {
			t.Errorf("pushed to %v, want the live sessions' %v", got, want)
		}

		var kept []port.PushSubscription
		n.read(func(ctx context.Context, tx port.RepoTx) error {
			var err error

			kept, err = tx.PushSubscriptions(ctx, n.p.Account.ID)

			return err
		})

		if len(kept) != 1 || kept[0].ID != live.ID {
			t.Errorf("storage keeps %+v, want only %s: not %s (forgotten), %s (signed out) or %s (lapsed)", kept, live.ID, gone.ID, signedOut.ID, lapsed.ID)
		}
	})
}

// shortSession starts a session of account whose refresh token lapses in
// 30 seconds, and authenticates it.
func shortSession(t *testing.T, r *rig, account port.AccountID) port.Principal {
	t.Helper()

	p, _ := r.session(account, "ses-short")

	err := r.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.Session(ctx, p.SessionID)
		if err != nil {
			return err
		}

		next := rec.Current
		next.RefreshExpiresAt = time.Now().Add(30 * time.Second)
		next.AccessHash, next.RefreshHash = port.TokenHash{1}, port.TokenHash{2}

		return tx.RotateSession(ctx, p.SessionID, next)
	})
	if err != nil {
		t.Fatalf("shorten session: %v", err)
	}

	return p
}

// TestEscalation_resumesAfterARestart: a rung that came due while the
// server was down goes out once when it starts again, push and email both,
// and a further start sends nothing more.
func TestEscalation_resumesAfterARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		identity := newVaultIdentity(t)
		n := newNoticed(t, app.Agent{VaultIdentity: identity})
		subscribe(t, n.app, n.p)
		raiseCard(t, n)

		if err := n.app.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}

		time.Sleep(time.Hour)
		synctest.Wait()

		if p, e := n.pusher.pushes(), n.mailer.emails(); len(p)+len(e) != 0 {
			t.Fatalf("%d pushes and %d emails while the server was down", len(p), len(e))
		}

		for range 2 {
			again := appWith(t, n.store, app.Computers{}, app.Agent{Notices: n.notices(), VaultIdentity: identity})
			if err := again.StartEscalation(t.Context()); err != nil {
				t.Fatalf("StartEscalation: %v", err)
			}

			synctest.Wait()

			if err := again.Shutdown(t.Context()); err != nil {
				t.Fatalf("Shutdown: %v", err)
			}

			if p, e := n.pusher.pushes(), n.mailer.emails(); len(p) != 1 || len(e) != 1 {
				t.Errorf("after a start: %d pushes and %d emails, want one of each", len(p), len(e))
			}
		}
	})
}

// TestEscalation_startsAfterTheResumedTasksSettle: a card a restart cut
// short is denied before the escalator starts, so no rung that came due
// while the server was down goes out for it, even when the resumed runner is
// slow to settle.
func TestEscalation_startsAfterTheResumedTasksSettle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		identity := newVaultIdentity(t)
		n := newNoticed(t, app.Agent{VaultIdentity: identity})
		subscribe(t, n.app, n.p)
		card, at := raiseCard(t, n)

		if err := n.app.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}

		time.Sleep(time.Hour)

		next := appWith(t, n.store, app.Computers{}, app.Agent{Model: n.reviewer, Notices: n.notices(), VaultIdentity: identity})
		t.Cleanup(func() { _ = next.Shutdown(context.Background()) })
		app.AddGatedTool(next)
		n.model.Script(model.Text("The server restarted; I did not send it."))

		// The resumed runner's first transaction starts a second late, as
		// on a loaded server; the start's own go first.
		ctx := context.WithValue(t.Context(), stallMark{}, true)
		n.store.stallNextUnmarked(time.Second)

		if err := next.ResumeTasks(ctx); err != nil {
			t.Fatalf("ResumeTasks: %v", err)
		}

		if err := next.StartEscalation(ctx); err != nil {
			t.Fatalf("StartEscalation: %v", err)
		}

		time.Sleep(time.Hour)
		synctest.Wait()

		wantAbandoned(t, n.bots, card.ID)

		for _, p := range n.pusher.pushes() {
			if p.payload.Attention == at.ID {
				t.Errorf("the abandoned card was pushed: %+v", p)
			}
		}

		if e := n.mailer.emails(); len(e) != 0 {
			t.Errorf("emails %+v, want none for the abandoned card", e)
		}
	})
}

// TestEscalation_concurrentServersSendOnce: two servers on one storage,
// each with its escalator, send each rung once.
func TestEscalation_concurrentServersSendOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		identity := newVaultIdentity(t)
		n := newNoticed(t, app.Agent{VaultIdentity: identity})
		subscribe(t, n.app, n.p)

		for range 3 {
			other := appWith(t, n.store, app.Computers{}, app.Agent{Notices: n.notices(), VaultIdentity: identity})
			t.Cleanup(func() { _ = other.Shutdown(context.Background()) })

			if err := other.StartEscalation(t.Context()); err != nil {
				t.Fatalf("StartEscalation: %v", err)
			}
		}

		raiseCard(t, n)
		time.Sleep(time.Hour)
		synctest.Wait()

		if p, e := n.pusher.pushes(), n.mailer.emails(); len(p) != 1 || len(e) != 1 {
			t.Errorf("four escalators sent %d pushes and %d emails, want one of each", len(p), len(e))
		}
	})
}

// TestEscalation_skipsAMissingChannel: a server without Web Push or email
// takes those rungs without sending and goes on to the next, and refuses
// subscriptions.
func TestEscalation_skipsAMissingChannel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mailer := &fakeMailer{}
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Notices: app.Notices{Mailer: mailer}})
		if err := b.app.StartEscalation(t.Context()); err != nil {
			t.Fatalf("StartEscalation: %v", err)
		}

		_, err := b.app.SubscribePush(t.Context(), b.p, newSubscriptionInput(t))
		wantCode(t, "subscribe without https", err, port.CodeUnavailable)

		b.model.Script(model.Calls(sendToBob))
		b.post("Tell Bob")
		time.Sleep(time.Hour)
		synctest.Wait()

		at := b.attentionOf(port.AttentionApproval)
		if got := stages(b, at.ID); !slices.Equal(got, []port.AttentionStage{port.StagePushed, port.StageEmailed}) {
			t.Errorf("attention.escalated logged %v, want both rungs taken", got)
		}

		if e := mailer.emails(); len(e) != 1 {
			t.Errorf("%d emails, want the email rung sent without a push rung", len(e))
		}

		status, err := b.app.ServerStatus(t.Context(), b.p)
		if err != nil || status.Push != port.Unavailable || status.PushKey != "" || status.Email != port.EmailAvailable {
			t.Errorf("ServerStatus %+v (%v), want push unavailable with no key and email available", status, err)
		}
	})
}

// TestNotices_pushNeedsHTTPS: a server offers Web Push only on an https
// origin, which New checks, and then names the one VAPID key that the
// first start made and every later start keeps.
func TestNotices_pushNeedsHTTPS(t *testing.T) {
	for _, origin := range []string{"", "http://127.0.0.1:8080", "https://dalbang.example.org/app"} {
		if _, err := app.New(nil, app.Computers{}, app.Agent{Notices: app.Notices{Pusher: &fakePusher{}, Origin: origin}}, nil); err == nil {
			t.Errorf("New with a pusher on origin %q succeeded", origin)
		}
	}

	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})

		status, err := n.app.ServerStatus(t.Context(), n.p)
		if err != nil || status.Push != port.Available || status.Email != port.EmailAvailable {
			t.Fatalf("ServerStatus %+v (%v), want push and email available", status, err)
		}

		var stored port.PushKey
		n.read(func(ctx context.Context, tx port.RepoTx) error {
			var err error

			stored, err = tx.PushKey(ctx)

			return err
		})

		want, _ := stored.Public()
		if status.PushKey != want {
			t.Errorf("push_key %q, want the stored key's %q", status.PushKey, want)
		}

		again := appWith(t, n.store, app.Computers{}, app.Agent{Notices: n.notices()})
		t.Cleanup(func() { _ = again.Shutdown(context.Background()) })

		if err := again.StartEscalation(t.Context()); err != nil {
			t.Fatalf("a second StartEscalation: %v", err)
		}

		if s, _ := again.ServerStatus(t.Context(), n.p); s.PushKey != want {
			t.Errorf("a second start names key %q, want the first's %q", s.PushKey, want)
		}
	})
}

// TestSubscribePush_capsAndReplaces: an account keeps at most
// port.MaxPushSubscriptions, a browser that subscribes again replaces its
// own, and only the account's own subscription can be deleted.
func TestSubscribePush_capsAndReplaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		first := newSubscriptionInput(t)

		subscribe(t, n.app, n.p)

		if _, err := n.app.SubscribePush(t.Context(), n.p, first); err != nil {
			t.Fatalf("SubscribePush: %v", err)
		}

		for range port.MaxPushSubscriptions - 2 {
			subscribe(t, n.app, n.p)
		}

		_, err := n.app.SubscribePush(t.Context(), n.p, newSubscriptionInput(t))
		wantCode(t, "a subscription over the cap", err, port.CodeConflict)

		again, err := n.app.SubscribePush(t.Context(), n.p, first)
		if err != nil {
			t.Fatalf("subscribing the same endpoint again at the cap: %v", err)
		}

		wantCode(t, "unsubscribe another's", n.app.UnsubscribePush(t.Context(), n.person("bob"), again.ID), port.CodeNotFound)

		if err := n.app.UnsubscribePush(t.Context(), n.p, again.ID); err != nil {
			t.Errorf("UnsubscribePush: %v", err)
		}

		if err := n.app.UnsubscribePush(t.Context(), n.p, again.ID); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("a second UnsubscribePush: %v, want not_found", err)
		}
	})
}

// TestSubscribePush_endedSessionsLeaveTheCap: subscriptions of sessions
// that signed out or lapsed do not count against the cap, so an account
// whose old devices all ended can subscribe again.
func TestSubscribePush_endedSessionsLeaveTheCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})

		for i := range port.MaxPushSubscriptions - 1 {
			old := n.otherSession(n.p, fmt.Sprintf("ses-old-%d", i))
			subscribe(t, n.app, old)

			if err := n.app.SignOut(t.Context(), old); err != nil {
				t.Fatalf("SignOut: %v", err)
			}
		}

		subscribe(t, n.app, shortSession(t, n.rig, n.p.Account.ID))
		time.Sleep(time.Minute)

		if _, err := n.app.SubscribePush(t.Context(), n.p, newSubscriptionInput(t)); err != nil {
			t.Errorf("subscribing once every earlier session ended: %v", err)
		}
	})
}

// TestAttention_scrubsBeforeItCuts: a vault value in an answer is masked
// in the attention's words, its event and its push, even where the words
// are cut to fit: a cut before the mask would leave the value's start.
func TestAttention_scrubsBeforeItCuts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		subscribe(t, n.app, n.p)

		secret := rand.Text()
		if _, err := n.app.CreateVaultItem(t.Context(), n.p, port.VaultItemInput{
			Name: "Key", Kind: port.VaultSecureValue, Origins: []port.Origin{"https://api.example.com"}, Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(secret))},
		}); err != nil {
			t.Fatalf("CreateVaultItem: %v", err)
		}

		n.model.Script(model.Text(strings.Repeat("x", 100) + secret + "\n" + strings.Repeat("y", 385) + secret))
		n.post("Show me")
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()

		at := n.attentionOf(port.AttentionMessage)
		raised := payloads[port.AttentionRaised](n.rig, port.KindAttentionRaised)
		pushes := n.pusher.pushes()

		if len(pushes) != 1 {
			t.Fatalf("%d pushes, want 1", len(pushes))
		}

		start := secret[:8]
		for name, words := range map[string]string{
			"title": at.Title, "body": at.Body, "raised": raised[0].Title + raised[0].Body,
			"push": pushes[0].payload.Title + pushes[0].payload.Body,
		} {
			if strings.Contains(words, start) {
				t.Errorf("the %s %q holds the start of a vault value", name, words)
			}
		}
	})
}
