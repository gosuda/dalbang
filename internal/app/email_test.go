package app_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sync/errgroup"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

const (
	memberEmail = "zed@example.com"
	memberName  = "Zed Quibble"
)

// confirming is an app with a relay and a public origin, and the two people
// the server makes first: its admin, whose address the operator named, and a
// member whose holder chose an address with an open invite.
type confirming struct {
	app    *app.App
	repo   *memrepo.Repo
	mailer *fakeMailer

	admin, member origin
}

func newConfirming(t *testing.T) *confirming {
	t.Helper()

	repo := memrepo.New()
	mailer := &fakeMailer{}
	a := appWith(t, repo, app.Computers{}, app.Agent{Notices: app.Notices{Mailer: mailer, Origin: testOrigin}})

	claim, adminSession := setUp(t, a)

	acceptance := acceptanceOf(invite(t, a, adminSession, ""), memberEmail)
	acceptance.Name = memberName

	memberSession, err := a.AcceptInvite(t.Context(), acceptance)
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}

	return &confirming{
		app: a, repo: repo, mailer: mailer,
		admin:  origin{"setup claim", authenticate(t, a, adminSession.AccessToken), claim.Password, true},
		member: origin{"open invite", authenticate(t, a, memberSession.AccessToken), acceptance.Password, false},
	}
}

// now is who is, as the next request finds them: their account is read from
// storage, so it holds what an earlier request changed.
func (c *confirming) now(t *testing.T, who origin) port.Principal {
	t.Helper()

	var account port.Account

	err := c.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		account, err = tx.Account(ctx, who.p.Account.ID)

		return err
	})
	if err != nil {
		t.Fatalf("Account: %v", err)
	}

	return port.Principal{Account: account, SessionID: who.p.SessionID}
}

// ask has the member ask for the link and returns its token.
func (c *confirming) ask(t *testing.T) string {
	t.Helper()

	if err := c.app.SendEmailConfirmation(t.Context(), c.now(t, c.member)); err != nil {
		t.Fatalf("SendEmailConfirmation: %v", err)
	}

	sent := c.mailer.emails()

	return tokenOf(t, sent[len(sent)-1])
}

// change has who change its address to email, with who's password.
func (c *confirming) change(t *testing.T, who origin, email string) (port.Account, error) {
	t.Helper()

	return c.app.ChangeEmail(t.Context(), c.now(t, who), port.EmailChange{Email: email, Password: who.password})
}

// waiting returns how many links the member has stored.
func (c *confirming) waiting(t *testing.T) int {
	t.Helper()

	var n int

	err := c.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		n, err = tx.CountEmailConfirmationsOf(ctx, c.member.p.Account.ID)

		return err
	})
	if err != nil {
		t.Fatalf("CountEmailConfirmationsOf: %v", err)
	}

	return n
}

// tokenOf returns the token of the link in a confirmation email.
func tokenOf(t *testing.T, mail port.NoticeEmail) string {
	t.Helper()

	_, rest, found := strings.Cut(mail.Text, testOrigin+"/confirm-email#")
	token, _, _ := strings.Cut(rest, "\n")

	if !found || token == "" {
		t.Fatalf("the email holds no link to %s/confirm-email: %q", testOrigin, mail.Text)
	}

	return token
}

// wantEmailState checks what the server tells who about email.
func (c *confirming) wantEmailState(t *testing.T, who origin, when string, want port.EmailState) {
	t.Helper()

	status, err := c.app.ServerStatus(t.Context(), c.now(t, who))
	if err != nil || status.Email != want {
		t.Errorf("%s: email is %q (%v), want %q", when, status.Email, err, want)
	}
}

// TestEmailConfirmation_theLinkConfirmsTheAddress: an account whose holder
// chose its address asks for a link, which the server mails to that address
// in its own words alone, and the link confirms it.
func TestEmailConfirmation_theLinkConfirmsTheAddress(t *testing.T) {
	t.Parallel()

	c := newConfirming(t)
	c.wantEmailState(t, c.member, "before the link", port.EmailUnconfirmed)

	token := c.ask(t)

	mail := c.mailer.emails()[0]
	if mail.To != memberEmail || mail.Subject == "" {
		t.Errorf("the email %+v, want one to %s with a subject", mail, memberEmail)
	}

	if words := mail.Subject + mail.Text; strings.Contains(words, "Zed") || strings.Contains(words, "Quibble") {
		t.Errorf("the email holds the member's name: %q", words)
	}

	if got, err := c.app.ConfirmEmail(t.Context(), token); err != nil || got != memberEmail {
		t.Fatalf("ConfirmEmail = %q, %v; want %q", got, err, memberEmail)
	}

	c.wantEmailState(t, c.member, "after the link", port.EmailAvailable)

	member := c.now(t, c.member)
	confirmed := decode[port.AccountEmailConfirmed](t, storedEvents(t, c.repo), port.KindAccountEmailConfirmed)

	if !member.Account.EmailConfirmed || confirmed != (port.AccountEmailConfirmed{AccountID: member.Account.ID, Email: memberEmail}) {
		t.Errorf("after the link: confirmed %v and logged %+v, want confirmed and the member with %s", member.Account.EmailConfirmed, confirmed, memberEmail)
	}
}

// TestEmailConfirmation_aLinkWorksOnce: a link confirms once, and another
// try finds nothing.
func TestEmailConfirmation_aLinkWorksOnce(t *testing.T) {
	t.Parallel()

	c := newConfirming(t)
	token := c.ask(t)

	if _, err := c.app.ConfirmEmail(t.Context(), token); err != nil {
		t.Fatalf("ConfirmEmail: %v", err)
	}

	_, err := c.app.ConfirmEmail(t.Context(), token)
	wantCode(t, "a second ConfirmEmail", err, port.CodeNotFound)
}

// TestEmailConfirmation_aCrowdFollowingAtOnceConfirmsOnce: of tries that
// follow one link at once, one wins and the rest find nothing.
func TestEmailConfirmation_aCrowdFollowingAtOnceConfirmsOnce(t *testing.T) {
	t.Parallel()

	const racers = 8

	c := newConfirming(t)
	token := c.ask(t)
	results := make([]error, racers)

	var crowd errgroup.Group

	crowd.SetLimit(racers)

	for i := range racers {
		crowd.Go(func() error {
			_, results[i] = c.app.ConfirmEmail(t.Context(), token)

			return nil
		})
	}

	_ = crowd.Wait()

	won := 0

	for _, err := range results {
		if err == nil {
			won++

			continue
		}

		wantCode(t, "a racing follow that lost", err, port.CodeNotFound)
	}

	if won != 1 {
		t.Errorf("%d of %d racing follows confirmed, want one", won, racers)
	}
}

// TestEmailConfirmation_aLinkLapses: a link works for EmailConfirmationLifetime
// and not a moment longer, and one that lapsed is spent and confirms nothing.
func TestEmailConfirmation_aLinkLapses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inTime, tooLate := newConfirming(t), newConfirming(t)
		early, late := inTime.ask(t), tooLate.ask(t)

		time.Sleep(port.EmailConfirmationLifetime - time.Nanosecond)

		if _, err := inTime.app.ConfirmEmail(t.Context(), early); err != nil {
			t.Errorf("ConfirmEmail a nanosecond before the lifetime ends: %v", err)
		}

		time.Sleep(time.Nanosecond)

		_, err := tooLate.app.ConfirmEmail(t.Context(), late)
		wantCode(t, "ConfirmEmail when the lifetime has ended", err, port.CodeExpired)

		if tooLate.now(t, tooLate.member).Account.EmailConfirmed {
			t.Errorf("a lapsed link confirmed the address")
		}

		_, err = tooLate.app.ConfirmEmail(t.Context(), late)
		wantCode(t, "a second ConfirmEmail of the lapsed link", err, port.CodeNotFound)
	})
}

// TestEmailConfirmation_asksAreCapped: an account has MaxEmailConfirmations
// links waiting at most, and no mail goes out past that until a link lapses.
func TestEmailConfirmation_asksAreCapped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newConfirming(t)

		for range port.MaxEmailConfirmations {
			c.ask(t)
		}

		err := c.app.SendEmailConfirmation(t.Context(), c.now(t, c.member))
		wantCode(t, "one ask past the cap", err, port.CodeRateLimited)

		if sent := len(c.mailer.emails()); sent != port.MaxEmailConfirmations {
			t.Errorf("%d emails, want %d and none for the refused ask", sent, port.MaxEmailConfirmations)
		}

		time.Sleep(port.EmailConfirmationLifetime)

		if err := c.app.SendEmailConfirmation(t.Context(), c.now(t, c.member)); err != nil {
			t.Errorf("SendEmailConfirmation once the links lapsed: %v", err)
		}
	})
}

// TestEmailConfirmation_noRoundOfAccountsMailsOneAddressMore: the cap holds
// for an address whichever account asked. The links one account had mailed to
// an address and then left count against the account that has it next, and
// against the account that left, which cannot start over with a new address.
func TestEmailConfirmation_noRoundOfAccountsMailsOneAddressMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newConfirming(t)

		for range port.MaxEmailConfirmations {
			c.ask(t)
		}

		if _, err := c.change(t, c.member, "zed2@example.com"); err != nil {
			t.Fatalf("the member leaves the address: %v", err)
		}

		err := c.app.SendEmailConfirmation(t.Context(), c.now(t, c.member))
		wantCode(t, "an ask of the account that left", err, port.CodeRateLimited)

		if _, err := c.change(t, c.admin, memberEmail); err != nil {
			t.Fatalf("another account takes the address the member left: %v", err)
		}

		err = c.app.SendEmailConfirmation(t.Context(), c.now(t, c.admin))
		wantCode(t, "an ask for the address the member left", err, port.CodeRateLimited)

		if sent := len(c.mailer.emails()); sent != port.MaxEmailConfirmations {
			t.Errorf("%d emails, want %d: no ask past the caps mailed", sent, port.MaxEmailConfirmations)
		}

		time.Sleep(port.EmailConfirmationLifetime)

		if err := c.app.SendEmailConfirmation(t.Context(), c.now(t, c.admin)); err != nil {
			t.Errorf("SendEmailConfirmation once the links lapsed: %v", err)
		}
	})
}

// TestEmailConfirmation_changingTheAddressClearsIt: a new address is
// unconfirmed, whoever named the old one, and the account signs in with it.
func TestEmailConfirmation_changingTheAddressClearsIt(t *testing.T) {
	t.Parallel()

	c := newConfirming(t)

	moved, err := c.change(t, c.admin, "root2@example.com")
	if err != nil || moved.Email != "root2@example.com" || moved.EmailConfirmed {
		t.Fatalf("ChangeEmail = %+v, %v; want root2@example.com, unconfirmed", moved, err)
	}

	if admin := c.now(t, c.admin); admin.Account != moved {
		t.Errorf("the account after the change is %+v, want %+v", admin.Account, moved)
	}

	c.wantEmailState(t, c.admin, "after the change", port.EmailUnconfirmed)

	changed := decode[port.AccountEmailChanged](t, storedEvents(t, c.repo), port.KindAccountEmailChanged)
	if changed != (port.AccountEmailChanged{AccountID: moved.ID, Email: "root2@example.com"}) {
		t.Errorf("account.email_changed payload %+v, want the admin and root2@example.com", changed)
	}

	if _, err := c.app.SignIn(t.Context(), port.Credentials{Email: "root2@example.com", Password: c.admin.password}); err != nil {
		t.Errorf("SignIn with the new address: %v", err)
	}

	_, err = c.app.SignIn(t.Context(), port.Credentials{Email: adminEmail, Password: c.admin.password})
	wantCode(t, "SignIn with the address the admin left", err, port.CodeUnauthenticated)
}

// TestEmailConfirmation_aLinkForTheAddressLeftConfirmsNothing: a link mailed
// for an address confirms nothing of the address that replaced it, and a new
// link confirms that one.
func TestEmailConfirmation_aLinkForTheAddressLeftConfirmsNothing(t *testing.T) {
	t.Parallel()

	c := newConfirming(t)
	old := c.ask(t)

	if _, err := c.change(t, c.member, "zed2@example.com"); err != nil {
		t.Fatalf("the member changes the address: %v", err)
	}

	_, err := c.app.ConfirmEmail(t.Context(), old)
	wantCode(t, "ConfirmEmail of a link for the address left", err, port.CodeConflict)

	if c.now(t, c.member).Account.EmailConfirmed {
		t.Errorf("the link for the old address confirmed the new one")
	}

	fresh := c.ask(t)

	if sent := c.mailer.emails(); sent[len(sent)-1].To != "zed2@example.com" {
		t.Errorf("the new link went to %s, want the new address", sent[len(sent)-1].To)
	}

	if got, err := c.app.ConfirmEmail(t.Context(), fresh); err != nil || got != "zed2@example.com" {
		t.Errorf("ConfirmEmail of the new link = %q, %v; want zed2@example.com", got, err)
	}
}

// TestEmailConfirmation_theAddressTheAccountHasChangesNothing: a change to
// the address the account has, in any ASCII letter case, since sign-in
// reads both spellings as one address, keeps the address as stored and its
// confirmation, and logs nothing.
func TestEmailConfirmation_theAddressTheAccountHasChangesNothing(t *testing.T) {
	t.Parallel()

	c := newConfirming(t)
	had := c.now(t, c.admin).Account

	for _, spelling := range []string{adminEmail, strings.ToUpper(adminEmail)} {
		same, err := c.change(t, c.admin, spelling)
		if got := c.now(t, c.admin).Account; err != nil || !same.EmailConfirmed || same != had || got != had {
			t.Errorf("ChangeEmail to %q = %+v, %v, and the account is %+v; want it kept as %+v, confirmed", spelling, same, err, got, had)
		}
	}

	if slices.ContainsFunc(storedEvents(t, c.repo), func(e port.Event) bool { return e.Kind == port.KindAccountEmailChanged }) {
		t.Errorf("a change to the address the account has logged account.email_changed")
	}
}

// TestEmailConfirmation_anotherAccountsAddressConflicts: an address another
// account has, in any letter case, is refused, and the account keeps its own.
func TestEmailConfirmation_anotherAccountsAddressConflicts(t *testing.T) {
	t.Parallel()

	c := newConfirming(t)

	_, err := c.change(t, c.admin, strings.ToUpper(memberEmail))
	wantCode(t, "ChangeEmail to another account's address", err, port.CodeConflict)

	if got := c.now(t, c.admin).Account; got.Email != adminEmail || !got.EmailConfirmed {
		t.Errorf("the refusal changed the account to %+v", got)
	}
}

// TestEmailConfirmation_wrongPasswordsAreLimited: a wrong password changes
// nothing and counts as a failed sign-in: after five, even the right one is
// refused until they leave the window.
func TestEmailConfirmation_wrongPasswordsAreLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newConfirming(t)

		for range 5 {
			_, err := c.app.ChangeEmail(t.Context(), c.now(t, c.admin), port.EmailChange{Email: "root2@example.com", Password: "not the password"})

			var invalid *port.InvalidError
			if !errors.As(err, &invalid) || invalid.Field != "password" {
				t.Fatalf("ChangeEmail with a wrong password: %v, want the password invalid", err)
			}
		}

		_, err := c.change(t, c.admin, "root2@example.com")
		wantCode(t, "ChangeEmail with the right password after five wrong ones", err, port.CodeRateLimited)

		if got := c.now(t, c.admin).Account; got.Email != adminEmail {
			t.Errorf("the refusals changed the address to %s", got.Email)
		}

		time.Sleep(time.Hour)

		if _, err := c.change(t, c.admin, "root2@example.com"); err != nil {
			t.Errorf("ChangeEmail once the failures left the window: %v", err)
		}
	})
}

// TestEmailConfirmation_aConfirmedAddressAsksNothing: a confirmed address is
// not mailed a link.
func TestEmailConfirmation_aConfirmedAddressAsksNothing(t *testing.T) {
	t.Parallel()

	c := newConfirming(t)

	err := c.app.SendEmailConfirmation(t.Context(), c.now(t, c.admin))
	wantCode(t, "SendEmailConfirmation of a confirmed address", err, port.CodeConflict)

	if sent := len(c.mailer.emails()); sent != 0 {
		t.Errorf("%d emails, want none", sent)
	}
}

// TestEmailConfirmation_needsARelayAndAnOrigin: a server that cannot mail the
// link says so, and keeps none.
func TestEmailConfirmation_needsARelayAndAnOrigin(t *testing.T) {
	t.Parallel()

	for name, notices := range map[string]app.Notices{
		"no relay":  {Origin: testOrigin},
		"no origin": {Mailer: &fakeMailer{}},
		"neither":   {},
	} {
		repo := memrepo.New()
		a := appWith(t, repo, app.Computers{}, app.Agent{Notices: notices})
		_, admin := setUp(t, a)

		err := a.SendEmailConfirmation(t.Context(), authenticate(t, a, admin.AccessToken))
		wantCode(t, name, err, port.CodeUnavailable)

		if !errors.Is(err, port.ErrNoConfirmationMail) {
			t.Errorf("%s: %v, want the error that names the fix", name, err)
		}
	}
}

// TestEmailConfirmation_aRelayThatRefusesLeavesNoLink: a mail the relay does
// not take leaves no link, nobody has it, so the failed asks of a relay that
// is down count against nobody.
func TestEmailConfirmation_aRelayThatRefusesLeavesNoLink(t *testing.T) {
	t.Parallel()

	c := newConfirming(t)
	c.mailer.failWith(errors.Join(port.ErrUnavailable, errors.New("the relay answered 451")))

	for range port.MaxEmailConfirmations + 1 {
		err := c.app.SendEmailConfirmation(t.Context(), c.now(t, c.member))
		wantCode(t, "SendEmailConfirmation to a relay that is down", err, port.CodeUnavailable)
	}

	if n := c.waiting(t); n != 0 {
		t.Errorf("%d links stored after mails the relay refused, want none", n)
	}

	c.mailer.failWith(nil)

	for range port.MaxEmailConfirmations {
		c.ask(t)
	}
}
