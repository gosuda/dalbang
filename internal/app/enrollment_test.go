package app_test

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/argon2"

	"gosuda.org/dalbang/internal/port"
)

// TestApp_IssueSetupToken_latestOnly: an operator who restarts before the
// claim gets a new token, and the one in the older log must stop working.
func TestApp_IssueSetupToken_latestOnly(t *testing.T) {
	t.Parallel()

	a, _ := newApp()
	older, newer := issue(t, a), issue(t, a)

	_, err := a.Setup(t.Context(), claimWith(older))
	wantCode(t, "Setup with the older token", err, port.CodeUnauthenticated)

	if _, err := a.Setup(t.Context(), claimWith(newer)); err != nil {
		t.Errorf("Setup with the newer token: %v", err)
	}
}

// TestApp_IssueSetupToken_claimed: a claimed instance must never accept a
// setup token again, so none may be issued.
func TestApp_IssueSetupToken_claimed(t *testing.T) {
	t.Parallel()

	a, _ := newApp()
	setUp(t, a)

	_, err := a.IssueSetupToken(t.Context())
	wantCode(t, "IssueSetupToken after the claim", err, port.CodeSetupClaimed)
}

// TestApp_Setup: the claim makes its admin, signs it in, and logs the three
// facts in order.
func TestApp_Setup(t *testing.T) {
	t.Parallel()

	a, repo := newApp()
	claim, sess := setUp(t, a)

	p := authenticate(t, a, sess.AccessToken)
	if p.Account.Email != claim.Email || p.Account.Name != claim.Name || p.Account.Role != port.RoleAdmin {
		t.Errorf("Setup made account %+v, want %s (%s) as admin", p.Account, claim.Email, claim.Name)
	}

	events := storedEvents(t, repo)
	wantKinds(t, events, port.KindSetupClaimed, port.KindAccountCreated, port.KindSessionStarted)

	claimed := decode[port.SetupClaimed](t, events, port.KindSetupClaimed)
	created := decode[port.AccountCreated](t, events, port.KindAccountCreated)
	started := decode[port.SessionStarted](t, events, port.KindSessionStarted)

	wantCreated := port.AccountCreated{AccountID: p.Account.ID, Email: claim.Email, Name: claim.Name, Role: port.RoleAdmin}
	if claimed.AccountID != p.Account.ID || created != wantCreated || started != (port.SessionStarted{SessionID: p.SessionID, AccountID: p.Account.ID}) {
		t.Errorf("payloads %+v, %+v, %+v do not name admin %s and session %s", claimed, created, started, p.Account.ID, p.SessionID)
	}
}

// TestApp_Setup_storesOWASPArgon2id: the stored hash must be argon2id in PHC
// form with OWASP's parameters. The oracle derives the key itself.
func TestApp_Setup_storesOWASPArgon2id(t *testing.T) {
	t.Parallel()

	a, repo := newApp()
	claim, _ := setUp(t, a)
	stored := string(storedPasswordHash(t, repo, claim.Email))

	encoded, ok := strings.CutPrefix(stored, "$argon2id$v=19$m=19456,t=2,p=1$")
	salt64, key64, _ := strings.Cut(encoded, "$")
	salt, saltErr := base64.RawStdEncoding.DecodeString(salt64)
	key, keyErr := base64.RawStdEncoding.DecodeString(key64)

	if !ok || saltErr != nil || keyErr != nil || len(salt) != 16 || len(key) != 32 {
		t.Fatalf("stored hash %q is not argon2id with m=19456,t=2,p=1, a 16-byte salt and a 32-byte key", stored)
	}

	if want := argon2.IDKey([]byte(claim.Password), salt, 2, 19456, 1, 32); !bytes.Equal(key, want) {
		t.Errorf("stored key is not argon2id of the password under the stored salt")
	}
}

// TestApp_passwordsAreSalted: two accounts with one password must not share
// a stored hash, or cracking one would crack both.
func TestApp_passwordsAreSalted(t *testing.T) {
	t.Parallel()

	a, repo := newApp()
	claim, admin := setUp(t, a)
	acceptance := acceptanceOf(invite(t, a, admin, ""), inviteeEmail)
	acceptance.Password = claim.Password

	if _, err := a.AcceptInvite(t.Context(), acceptance); err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}

	if storedPasswordHash(t, repo, claim.Email) == storedPasswordHash(t, repo, acceptance.Email) {
		t.Errorf("two accounts with one password store the same hash")
	}
}

// TestApp_tokenShape: every token is 32 random bytes in unpadded base64url.
// Fewer bits would make guessing a token, or its unsalted hash, feasible.
func TestApp_tokenShape(t *testing.T) {
	t.Parallel()

	a, _ := newApp()
	setupToken := issue(t, a)

	sess, err := a.Setup(t.Context(), claimWith(setupToken))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	tokens := map[string]string{
		"setup token":   setupToken,
		"access token":  sess.AccessToken,
		"refresh token": sess.RefreshToken,
		"invite code":   invite(t, a, sess, "").Code,
	}

	for name, token := range tokens {
		if b, err := base64.RawURLEncoding.Strict().DecodeString(token); err != nil || len(b) != 32 {
			t.Errorf("%s %q is not 32 bytes in unpadded base64url", name, token)
		}
	}
}

// TestApp_Setup_rejected: a failed claim must leave no account and no event,
// and the instance must stay claimable with the issued token.
func TestApp_Setup_rejected(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		issue bool
		edit  func(*port.SetupClaim)
		code  port.Code
	}{
		{"token never issued", false, func(*port.SetupClaim) {}, port.CodeUnauthenticated},
		{"wrong token", true, func(c *port.SetupClaim) { c.Token = rand.Text() }, port.CodeUnauthenticated},
		{"password too short", true, func(c *port.SetupClaim) { c.Password = "short" }, port.CodeInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a, repo := newApp()
			claim := claimWith(rand.Text())

			if tc.issue {
				claim.Token = issue(t, a)
			}

			bad := claim
			tc.edit(&bad)

			_, err := a.Setup(t.Context(), bad)
			wantCode(t, "Setup", err, tc.code)
			wantKinds(t, storedEvents(t, repo))

			claim.Token = issue(t, a)
			if _, err := a.Setup(t.Context(), claim); err != nil {
				t.Errorf("Setup after the failure: %v", err)
			}
		})
	}
}

// TestApp_Setup_claimed: the claim happens once; the same token used again
// must not make a second admin.
func TestApp_Setup_claimed(t *testing.T) {
	t.Parallel()

	a, repo := newApp()
	claim := claimWith(issue(t, a))

	if _, err := a.Setup(t.Context(), claim); err != nil {
		t.Fatalf("first Setup: %v", err)
	}

	claim.Email = "eve@example.com"
	_, err := a.Setup(t.Context(), claim)
	wantCode(t, "second Setup", err, port.CodeSetupClaimed)
	wantKinds(t, storedEvents(t, repo), port.KindSetupClaimed, port.KindAccountCreated, port.KindSessionStarted)
}

// TestApp_Setup_rateLimited: five wrong setup tokens within 15 minutes lock
// out every claim, the right token included, until the window passes.
func TestApp_Setup_rateLimited(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		a, _ := newApp()
		claim := claimWith(issue(t, a))

		for range 5 {
			_, err := a.Setup(t.Context(), claimWith(rand.Text()))
			wantCode(t, "Setup with a wrong token", err, port.CodeUnauthenticated)
		}

		_, err := a.Setup(t.Context(), claim)
		wantCode(t, "Setup with the right token after five failures", err, port.CodeRateLimited)

		time.Sleep(15*time.Minute - time.Nanosecond)

		_, err = a.Setup(t.Context(), claim)
		wantCode(t, "Setup just before the window passes", err, port.CodeRateLimited)

		time.Sleep(time.Nanosecond)

		if _, err := a.Setup(t.Context(), claim); err != nil {
			t.Errorf("Setup once the window passed: %v", err)
		}
	})
}

// TestApp_CreateInvite: the invite lives 7 days, its code is the only way in,
// and the log records it without the code.
func TestApp_CreateInvite(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		a, repo := newApp()
		_, admin := setUp(t, a)
		p := authenticate(t, a, admin.AccessToken)
		start := time.Now()

		inv, err := a.CreateInvite(t.Context(), p, port.InviteRequest{Email: inviteeEmail, Role: port.RoleMember})
		if err != nil {
			t.Fatalf("CreateInvite: %v", err)
		}

		if inv.Code == "" || inv.CreatedBy != p.Account.ID || !inv.ExpiresAt.Equal(start.Add(7*24*time.Hour)) {
			t.Errorf("invite %+v, want a code, created by %s, expiring 7 days after %v", inv, p.Account.ID, start)
		}

		want := port.InviteCreated{InviteID: inv.ID, Email: inviteeEmail, Role: port.RoleMember, ExpiresAt: inv.ExpiresAt}
		if got := decode[port.InviteCreated](t, storedEvents(t, repo), port.KindInviteCreated); got != want {
			t.Errorf("invite.created payload %+v, want %+v", got, want)
		}
	})
}

// TestApp_CreateInvite_rejected: only an admin invites, and a refused invite
// leaves nothing in the log.
func TestApp_CreateInvite_rejected(t *testing.T) {
	t.Parallel()

	a, repo := newApp()
	_, admin := setUp(t, a)
	p := authenticate(t, a, admin.AccessToken)
	member := p
	member.Account.Role = port.RoleMember

	_, err := a.CreateInvite(t.Context(), member, port.InviteRequest{Role: port.RoleMember})
	wantCode(t, "CreateInvite by a member", err, port.CodeForbidden)

	_, err = a.CreateInvite(t.Context(), p, port.InviteRequest{Role: "owner"})
	wantCode(t, "CreateInvite with an unknown role", err, port.CodeInvalid)

	wantKinds(t, storedEvents(t, repo), port.KindSetupClaimed, port.KindAccountCreated, port.KindSessionStarted)
}

// TestApp_AcceptInvite: the invitee gets an account with the invite's role
// and a session, and the log records the three facts in order.
func TestApp_AcceptInvite(t *testing.T) {
	t.Parallel()

	a, repo := newApp()
	_, admin := setUp(t, a)
	inv := invite(t, a, admin, inviteeEmail)
	before := len(storedEvents(t, repo))

	sess, err := a.AcceptInvite(t.Context(), acceptanceOf(inv, "Bob@EXAMPLE.com"))
	if err != nil {
		t.Fatalf("AcceptInvite with the invited email in other ASCII case: %v", err)
	}

	p := authenticate(t, a, sess.AccessToken)
	if p.Account.Role != port.RoleMember || p.Account.Email != "Bob@EXAMPLE.com" {
		t.Errorf("AcceptInvite made account %+v, want a member as Bob@EXAMPLE.com", p.Account)
	}

	events := storedEvents(t, repo)[before:]
	wantKinds(t, events, port.KindInviteAccepted, port.KindAccountCreated, port.KindSessionStarted)

	if got := decode[port.InviteAccepted](t, events, port.KindInviteAccepted); got != (port.InviteAccepted{InviteID: inv.ID, AccountID: p.Account.ID}) {
		t.Errorf("invite.accepted payload %+v, want invite %s and account %s", got, inv.ID, p.Account.ID)
	}
}

// TestApp_AcceptInvite_rejected: each refusal has its own code for the
// client, and leaves the log and the invite as they were.
func TestApp_AcceptInvite_rejected(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		bound string
		edit  func(*port.InviteAcceptance)
		code  port.Code
	}{
		{"unknown code", inviteeEmail, func(acc *port.InviteAcceptance) { acc.Code = rand.Text() }, port.CodeNotFound},
		{"another email", inviteeEmail, func(acc *port.InviteAcceptance) { acc.Email = "eve@example.com" }, port.CodeForbidden},
		{"email equal only under Unicode folding", "kim@example.com", func(acc *port.InviteAcceptance) { acc.Email = "\u212Aim@example.com" }, port.CodeForbidden},
		{"taken email", "", func(acc *port.InviteAcceptance) { acc.Email = strings.ToUpper(adminEmail) }, port.CodeConflict},
		{"password too short", inviteeEmail, func(acc *port.InviteAcceptance) { acc.Password = "short" }, port.CodeInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a, repo := newApp()
			_, admin := setUp(t, a)
			inv := invite(t, a, admin, tc.bound)
			before := len(storedEvents(t, repo))
			good := acceptanceOf(inv, cmp.Or(tc.bound, inviteeEmail))

			bad := good
			tc.edit(&bad)

			_, err := a.AcceptInvite(t.Context(), bad)
			wantCode(t, "AcceptInvite", err, tc.code)

			if after := len(storedEvents(t, repo)); after != before {
				t.Errorf("the refusal logged %d events", after-before)
			}

			if _, err := a.AcceptInvite(t.Context(), good); err != nil {
				t.Errorf("AcceptInvite after the refusal: %v", err)
			}
		})
	}
}

// TestApp_AcceptInvite_used: an invite makes one account.
func TestApp_AcceptInvite_used(t *testing.T) {
	t.Parallel()

	a, _ := newApp()
	_, admin := setUp(t, a)
	inv := invite(t, a, admin, "")

	if _, err := a.AcceptInvite(t.Context(), acceptanceOf(inv, inviteeEmail)); err != nil {
		t.Fatalf("first AcceptInvite: %v", err)
	}

	_, err := a.AcceptInvite(t.Context(), acceptanceOf(inv, "carol@example.com"))
	wantCode(t, "second AcceptInvite", err, port.CodeConflict)
}

// TestApp_AcceptInvite_expired: an invite lives 7 days.
func TestApp_AcceptInvite_expired(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		a, _ := newApp()
		_, admin := setUp(t, a)
		late, inTime := invite(t, a, admin, ""), invite(t, a, admin, "")

		time.Sleep(7*24*time.Hour - time.Nanosecond)

		if _, err := a.AcceptInvite(t.Context(), acceptanceOf(inTime, inviteeEmail)); err != nil {
			t.Errorf("AcceptInvite just before 7 days: %v", err)
		}

		time.Sleep(time.Nanosecond)

		_, err := a.AcceptInvite(t.Context(), acceptanceOf(late, "carol@example.com"))
		wantCode(t, "AcceptInvite at 7 days", err, port.CodeExpired)
	})
}
