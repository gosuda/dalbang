package app_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

const (
	ssoIssuer  = "https://idp.example.com"
	ssoTeam    = port.TeamID("team-1")
	webReturn  = "https://dalbang.example/"
	redirectTo = "https://dalbang.example/v1/sso/callback"
)

// fakeIdP is a provider as port.OIDC reaches it: a code it issues is
// redeemed once, by the client it was issued to, with the verifier of the
// challenge and the nonce of the authorization request, as a provider
// checks them, and the claims the person's sign-in set come back.
type fakeIdP struct {
	clientID, secret string

	mu sync.Mutex
	// +checklocks:mu
	pending map[string]idpRequest
	// +checklocks:mu
	codes map[string]idpRequest
	// +checklocks:mu
	verifiers []string
}

// idpRequest is an authorization request and, once the person signed in,
// what the token says.
type idpRequest struct {
	nonce, challenge string
	claims           port.OIDCClaims
}

func newFakeIdP() *fakeIdP {
	return &fakeIdP{clientID: "dalbang", secret: rand.Text(), pending: map[string]idpRequest{}, codes: map[string]idpRequest{}}
}

func (f *fakeIdP) AuthURL(_ context.Context, a port.OIDCAuthorization) (string, error) {
	if a.Client.Issuer != ssoIssuer || a.Client.RedirectURI != redirectTo {
		return "", errors.New("unknown issuer or redirect URI")
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.pending[a.State] = idpRequest{nonce: a.Nonce, challenge: s256(a.Verifier)}
	f.verifiers = append(f.verifiers, a.Verifier)

	return ssoIssuer + "/authorize?state=" + url.QueryEscape(a.State), nil
}

func (f *fakeIdP) Exchange(_ context.Context, a port.OIDCAuthorization, code string) (port.OIDCClaims, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	req, ok := f.codes[code]
	delete(f.codes, code)

	c := a.Client
	if !ok || c.ClientID != f.clientID || c.ClientSecret != f.secret || s256(a.Verifier) != req.challenge || a.Nonce != req.nonce {
		return port.OIDCClaims{}, port.ErrUnauthenticated
	}

	return req.claims, nil
}

// signIn is the person signing in at authURL as claims say: it returns the
// state and the code the provider's redirect carries back.
func (f *fakeIdP) signIn(t *testing.T, authURL string, claims port.OIDCClaims) (state, code string) {
	t.Helper()

	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}

	state = u.Query().Get("state")

	f.mu.Lock()
	defer f.mu.Unlock()

	req, ok := f.pending[state]
	if !ok {
		t.Fatalf("the provider got no authorization request for %s", authURL)
	}

	if claims.Issuer == "" {
		claims.Issuer = ssoIssuer
	}

	req.claims = claims
	code = rand.Text()
	f.codes[code] = req

	return state, code
}

func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))

	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ssoWorld is an app whose admin owns team ssoTeam, whose provider is idp
// for example.com.
type ssoWorld struct {
	a     *app.App
	repo  *memrepo.Repo
	idp   *fakeIdP
	admin port.Principal
	// password is the admin's.
	password string
}

func newSSOWorld(t *testing.T) ssoWorld {
	t.Helper()

	idp := newFakeIdP()
	repo := memrepo.New()
	a := appWith(t, repo, app.Computers{}, app.Agent{SSO: app.SSO{OIDC: idp, RedirectURI: redirectTo, WebReturn: webReturn}})
	claim, sess := setUp(t, a)
	admin := authenticate(t, a, sess.AccessToken)

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateTeam(ctx, port.Team{ID: ssoTeam, Name: "Research", Policy: port.DefaultTeamPolicy, CreatedAt: time.Now()}, admin.Account.ID)
	})
	if err != nil {
		t.Fatal(err)
	}

	in := port.SSOProviderInput{Issuer: ssoIssuer, ClientID: idp.clientID, ClientSecret: idp.secret, EmailDomain: "example.com"}
	if _, err := a.SetSSOProvider(t.Context(), admin, ssoTeam, in); err != nil {
		t.Fatalf("SetSSOProvider: %v", err)
	}

	return ssoWorld{a: a, repo: repo, idp: idp, admin: admin, password: claim.Password}
}

// client is a client's side of one sign-in: its verifier and challenge.
type client struct {
	verifier string
	start    port.SSOStart
}

func newClient(email string, to port.SSOReturn) client {
	v := rand.Text() + rand.Text()

	return client{verifier: v, start: port.SSOStart{Email: email, ClientChallenge: s256(v), ReturnTo: to}}
}

// finish runs a sign-in started at authURL through the provider as claims
// say, and returns where the browser goes.
func (w ssoWorld) finish(t *testing.T, authURL string, claims port.OIDCClaims) (string, error) {
	t.Helper()

	state, code := w.idp.signIn(t, authURL, claims)

	return w.a.FinishSSO(t.Context(), state, code)
}

// signIn starts a sign-in for email, finishes it as claims say, and
// exchanges the grant.
func (w ssoWorld) signIn(t *testing.T, email string, claims port.OIDCClaims) (port.Session, error) {
	t.Helper()

	c := newClient(email, port.SSOReturnWeb)

	authURL, err := w.a.StartSSO(t.Context(), c.start)
	if err != nil {
		t.Fatalf("StartSSO: %v", err)
	}

	to, err := w.finish(t, authURL, claims)
	if err != nil {
		return port.Session{}, err
	}

	return w.a.ExchangeSSO(t.Context(), grantCode(t, to), c.verifier)
}

// grantCode reads the grant code of a web return.
// TestFinishSSO_returnNamesTheChallengeOfItsFlow: a return carries the
// challenge of the client that started its flow, so that client alone
// takes it up among the clients that see it; a return of no flow carries
// none.
func TestFinishSSO_returnNamesTheChallengeOfItsFlow(t *testing.T) {
	w := newSSOWorld(t)

	for _, email := range []string{"cy@example.com", "dy@example.com"} {
		c := newClient(email, port.SSOReturnWeb)

		authURL, err := w.a.StartSSO(t.Context(), c.start)
		if err != nil {
			t.Fatal(err)
		}

		to, err := w.finish(t, authURL, port.OIDCClaims{Subject: email, Email: email, EmailVerified: true})
		if err != nil {
			t.Fatalf("%s: %v", email, err)
		}

		fields := returnFields(t, to)
		if got := fields.Get("sso_challenge"); got != c.start.ClientChallenge {
			t.Errorf("%s: the return names challenge %q, want its own %q", email, got, c.start.ClientChallenge)
		}
	}

	to, err := w.a.FinishSSO(t.Context(), rand.Text(), "c0de")
	wantCode(t, "an unknown state", err, port.CodeUnauthenticated)

	if to != webReturn+"#sso_error=unauthenticated" {
		t.Errorf("an unknown state returns to %q, want the web client with sso_error=unauthenticated alone", to)
	}
}

// returnFields reads the fragment of a return to the web client.
func returnFields(t *testing.T, to string) url.Values {
	t.Helper()

	fragment, ok := strings.CutPrefix(to, webReturn+"#")
	if !ok {
		t.Fatalf("the sign-in returned to %q, want the web client", to)
	}

	fields, err := url.ParseQuery(fragment)
	if err != nil {
		t.Fatalf("the return %q: %v", to, err)
	}

	return fields
}

func grantCode(t *testing.T, to string) string {
	t.Helper()

	code := returnFields(t, to).Get("sso_code")
	if code == "" {
		t.Fatalf("the sign-in returned to %q, want the web client with a grant code", to)
	}

	return code
}

func (w ssoWorld) accountCount(t *testing.T) int {
	t.Helper()

	n := 0
	for _, e := range storedEvents(t, w.repo) {
		if e.Kind == port.KindAccountCreated {
			n++
		}
	}

	return n
}

func TestSSO_createsAMemberJustInTimeAndFindsItBySubject(t *testing.T) {
	w := newSSOWorld(t)

	sess, err := w.signIn(t, "bo@example.com", port.OIDCClaims{Subject: "bo-1", Email: "bo@example.com", EmailVerified: true})
	if err != nil {
		t.Fatalf("the first sign-in: %v", err)
	}

	bo := authenticate(t, w.a, sess.AccessToken)
	w.wantNewMember(t, bo.Account)

	again, err := w.signIn(t, "bo@example.com", port.OIDCClaims{Subject: "bo-1", Email: "robert@example.com", EmailVerified: false})
	if err != nil {
		t.Fatalf("a second sign-in with a changed, unverified email: %v", err)
	}

	if got := authenticate(t, w.a, again.AccessToken); got.Account.ID != bo.Account.ID {
		t.Errorf("the second sign-in found %s, want %s by issuer and subject", got.Account.ID, bo.Account.ID)
	}

	if n := w.accountCount(t); n != 2 {
		t.Errorf("%d accounts created, want the admin and bo", n)
	}
}

// wantNewMember checks that single sign-on made account a member of the
// team, with an argon2id hash stored and team.member_added logged.
func (w ssoWorld) wantNewMember(t *testing.T, account port.Account) {
	t.Helper()

	if account.Email != "bo@example.com" || account.Role != port.RoleMember {
		t.Errorf("the sign-in created %+v, want a member bo@example.com", account)
	}

	err := w.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		m, err := tx.Membership(ctx, account.ID)
		if err == nil && (m.Team != ssoTeam || m.Role != port.TeamMember) {
			t.Errorf("membership %+v, want a member of %s", m, ssoTeam)
		}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	if h := storedPasswordHash(t, w.repo, "bo@example.com"); !strings.HasPrefix(string(h), "$argon2id$") {
		t.Errorf("the account stores password hash %q, want an argon2id hash", h)
	}

	added := decode[port.TeamMemberAdded](t, storedEvents(t, w.repo), port.KindTeamMemberAdded)
	if added.Account != account.ID || added.Role != port.TeamMember || added.Invite != "" {
		t.Errorf("team.member_added %+v, want bo as a member with no invite", added)
	}
}

// TestSSO_noAccountTakesAnAddressOfTheProvidersDomain: an account may not
// change its address to one in the domain of a team's single sign-on, in
// any letter case, so the holder of that address still gets an account at
// their first sign-in there; an address of another domain changes as ever.
func TestSSO_noAccountTakesAnAddressOfTheProvidersDomain(t *testing.T) {
	w := newSSOWorld(t)

	for _, email := range []string{"bo@example.com", "Bo@EXAMPLE.com"} {
		_, err := w.a.ChangeEmail(t.Context(), w.admin, port.EmailChange{Email: email, Password: w.password})
		wantCode(t, "ChangeEmail to "+email, err, port.CodeSSODomain)
	}

	sess, err := w.signIn(t, "bo@example.com", port.OIDCClaims{Subject: "bo-1", Email: "bo@example.com", EmailVerified: true})
	if err != nil {
		t.Fatalf("bo's first sign-in after the refused changes: %v", err)
	}

	w.wantNewMember(t, authenticate(t, w.a, sess.AccessToken).Account)

	if moved, err := w.a.ChangeEmail(t.Context(), w.admin, port.EmailChange{Email: "ada@lovelace.example", Password: w.password}); err != nil || moved.Email != "ada@lovelace.example" {
		t.Errorf("ChangeEmail to an address of another domain = %+v, %v; want it changed", moved, err)
	}
}

// signedUp signs in the person whose subject at the provider is subject, with
// the verified email email, and returns the principal of the account that
// single sign-on created for them.
func (w ssoWorld) signedUp(t *testing.T, subject, email string) port.Principal {
	t.Helper()

	sess, err := w.signIn(t, email, port.OIDCClaims{Subject: subject, Email: email, EmailVerified: true})
	if err != nil {
		t.Fatalf("the first sign-in of %s: %v", email, err)
	}

	return authenticate(t, w.a, sess.AccessToken)
}

// TestSSO_anAccountItCreatedTakesTheAddressTheProviderVerifies: the account a
// sign-in created follows its provider. A later sign-in whose token verifies
// another address in the provider's domain, that no account holds, moves the
// account there in the provider's spelling, keeps its confirmation and logs
// the change as ChangeEmail does.
func TestSSO_anAccountItCreatedTakesTheAddressTheProviderVerifies(t *testing.T) {
	w := newSSOWorld(t)
	bo := w.signedUp(t, "bo-1", "bo@example.com")

	err := w.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.ConfirmAccountEmail(ctx, bo.Account.ID)
	})
	if err != nil {
		t.Fatalf("confirm bo's address: %v", err)
	}

	sess, err := w.signIn(t, "bo@example.com", port.OIDCClaims{Subject: "bo-1", Email: "Robert@Example.com", EmailVerified: true})
	if err != nil {
		t.Fatalf("a sign-in whose token verifies another address: %v", err)
	}

	want := bo.Account
	want.Email, want.EmailConfirmed = "Robert@Example.com", true

	if got := authenticate(t, w.a, sess.AccessToken).Account; got != want {
		t.Errorf("after the sign-in the account is %+v, want %+v", got, want)
	}

	changed := decode[port.AccountEmailChanged](t, storedEvents(t, w.repo), port.KindAccountEmailChanged)
	if changed != (port.AccountEmailChanged{AccountID: bo.Account.ID, Email: "Robert@Example.com"}) {
		t.Errorf("account.email_changed payload %+v, want bo and Robert@Example.com", changed)
	}
}

// TestSSO_theAddressStaysWhenTheProviderCannotGiveIt: a sign-in whose token
// verifies no address of the provider's domain that differs from the
// account's and that no account holds leaves the account as it is and signs
// it in all the same.
func TestSSO_theAddressStaysWhenTheProviderCannotGiveIt(t *testing.T) {
	w := newSSOWorld(t)
	bo := w.signedUp(t, "bo-1", "bo@example.com")
	w.signedUp(t, "cy-1", "cy@example.com")

	for i, tc := range []struct {
		name   string
		claims port.OIDCClaims
	}{
		{"an address of another account single sign-on created", port.OIDCClaims{Email: "cy@example.com", EmailVerified: true}},
		{"that address in other letter case", port.OIDCClaims{Email: "CY@Example.com", EmailVerified: true}},
		{"the address of an account with a password", port.OIDCClaims{Email: adminEmail, EmailVerified: true}},
		{"an unverified address", port.OIDCClaims{Email: "robert@example.com"}},
		{"an address of another domain", port.OIDCClaims{Email: "robert@evil.example", EmailVerified: true}},
		{"its own address in other letter case", port.OIDCClaims{Email: "BO@Example.com", EmailVerified: true}},
	} {
		tc.claims.Subject = "bo-1"

		// Each start names the provider by its domain, and one address may
		// start only so many in a window.
		sess, err := w.signIn(t, fmt.Sprintf("try-%d@example.com", i), tc.claims)
		if err != nil {
			t.Errorf("%s: the sign-in failed: %v", tc.name, err)

			continue
		}

		if got := authenticate(t, w.a, sess.AccessToken).Account; got != bo.Account {
			t.Errorf("%s: the account is %+v, want it kept as %+v", tc.name, got, bo.Account)
		}
	}

	if slices.Contains(kinds(storedEvents(t, w.repo)), port.KindAccountEmailChanged) {
		t.Errorf("an address that stayed logged account.email_changed")
	}
}

// TestSSO_anAccountItCreatedCannotChangeItsAddress: ChangeEmail refuses it
// before the password, which no one knows, is checked, so no try counts as a
// failed sign-in however many it makes, and the answer says its address
// follows the provider.
func TestSSO_anAccountItCreatedCannotChangeItsAddress(t *testing.T) {
	w := newSSOWorld(t)
	bo := w.signedUp(t, "bo-1", "bo@example.com")

	// The blank password is the one the form sends for a password no one
	// knows; the refusal comes before the request's own checks too.
	for i := range 7 {
		password := rand.Text()
		if i == 0 {
			password = ""
		}

		_, err := w.a.ChangeEmail(t.Context(), bo, port.EmailChange{Email: "robert@lovelace.example", Password: password})
		wantCode(t, "ChangeEmail of an account single sign-on created", err, port.CodeSSODomain)

		if !errors.Is(err, port.ErrSSOAddress) {
			t.Fatalf("ChangeEmail of an account single sign-on created: %v, want the refusal that says its address follows the provider", err)
		}
	}
}

// TestSSO_anAccountThatLinkedLaterHasAPasswordOfItsOwn: linking single
// sign-on from a session does not make an account one that single sign-on
// created. Its address stays when the provider verifies another, and it still
// changes the address with its password.
func TestSSO_anAccountThatLinkedLaterHasAPasswordOfItsOwn(t *testing.T) {
	w := newSSOWorld(t)

	c := newClient("", port.SSOReturnApp)

	authURL, err := w.a.StartSSOLink(t.Context(), w.admin, c.start)
	if err != nil {
		t.Fatalf("StartSSOLink: %v", err)
	}

	if _, err := w.finish(t, authURL, port.OIDCClaims{Subject: "ada-1", Email: adminEmail, EmailVerified: true}); err != nil {
		t.Fatalf("the link: %v", err)
	}

	sess, err := w.signIn(t, adminEmail, port.OIDCClaims{Subject: "ada-1", Email: "ada.lovelace@example.com", EmailVerified: true})
	if err != nil {
		t.Fatalf("a sign-in after the link: %v", err)
	}

	if got := authenticate(t, w.a, sess.AccessToken).Account; got != w.admin.Account {
		t.Errorf("after a sign-in that verifies another address the account is %+v, want it kept as %+v", got, w.admin.Account)
	}

	moved, err := w.a.ChangeEmail(t.Context(), w.admin, port.EmailChange{Email: "ada@lovelace.example", Password: w.password})
	if err != nil || moved.Email != "ada@lovelace.example" {
		t.Errorf("ChangeEmail with the password of an account that linked later = %+v, %v; want it changed", moved, err)
	}
}

// TestSSO_refusesEveryOtherNewIdentity: a subject linked to no account
// creates one only with a verified email of the provider's own domain that
// no account holds; every other answer is the same unauthenticated, so it
// does not tell which emails have accounts, and creates nothing.
func TestSSO_refusesEveryOtherNewIdentity(t *testing.T) {
	w := newSSOWorld(t)

	for _, tc := range []struct {
		name   string
		claims port.OIDCClaims
	}{
		{"an unverified email", port.OIDCClaims{Subject: "s1", Email: "cy@example.com"}},
		{"another domain", port.OIDCClaims{Subject: "s2", Email: "cy@evil.com", EmailVerified: true}},
		{"a subdomain", port.OIDCClaims{Subject: "s3", Email: "cy@sub.example.com", EmailVerified: true}},
		{"a domain that ends like it", port.OIDCClaims{Subject: "s4", Email: "cy@badexample.com", EmailVerified: true}},
		{"the email of an account", port.OIDCClaims{Subject: "s5", Email: adminEmail, EmailVerified: true}},
		{"the email of an account in other letter case", port.OIDCClaims{Subject: "s6", Email: "ADA@example.com", EmailVerified: true}},
		{"no email", port.OIDCClaims{Subject: "s7", EmailVerified: true}},
		{"another issuer", port.OIDCClaims{Issuer: "https://evil.example", Subject: "s8", Email: "cy@example.com", EmailVerified: true}},
	} {
		c := newClient(tc.claims.Subject+"@example.com", port.SSOReturnWeb)

		authURL, err := w.a.StartSSO(t.Context(), c.start)
		if err != nil {
			t.Fatal(err)
		}

		to, err := w.finish(t, authURL, tc.claims)
		wantCode(t, tc.name, err, port.CodeUnauthenticated)

		if to != webReturn+"#sso_error=unauthenticated&sso_challenge="+c.start.ClientChallenge {
			t.Errorf("%s: the browser goes to %q, want the web client with sso_error=unauthenticated and its challenge", tc.name, to)
		}
	}

	if n := w.accountCount(t); n != 1 {
		t.Errorf("%d accounts, want the admin's alone", n)
	}
}

// TestSSO_linksOnlyTheLinkingAccountsOwnEmail: a link binds the subject to
// the signed-in account only when the provider says that account's own
// email, verified; then a sign-in finds the account by the subject.
func TestSSO_linksOnlyTheLinkingAccountsOwnEmail(t *testing.T) {
	w := newSSOWorld(t)

	link := func(claims port.OIDCClaims) error {
		c := newClient("", port.SSOReturnApp)

		authURL, err := w.a.StartSSOLink(t.Context(), w.admin, c.start)
		if err != nil {
			t.Fatalf("StartSSOLink: %v", err)
		}

		to, err := w.finish(t, authURL, claims)
		if err == nil && !strings.HasPrefix(to, "dalbang://sso#code=") {
			t.Errorf("the link returned to %q, want the app's link with a grant code", to)
		}

		if err != nil && to != "dalbang://sso#sso_error=unauthenticated&sso_challenge="+c.start.ClientChallenge {
			t.Errorf("the refused link returned to %q, want the app's link with sso_error=unauthenticated", to)
		}

		return err
	}

	for name, claims := range map[string]port.OIDCClaims{
		"another person's email": {Subject: "ada-1", Email: "bo@example.com", EmailVerified: true},
		"its email, unverified":  {Subject: "ada-1", Email: adminEmail},
	} {
		wantCode(t, name, link(claims), port.CodeUnauthenticated)
	}

	if _, err := w.signIn(t, adminEmail, port.OIDCClaims{Subject: "ada-1", Email: adminEmail, EmailVerified: true}); !errors.Is(err, port.ErrUnauthenticated) {
		t.Fatalf("a sign-in before the link: %v, want ErrUnauthenticated", err)
	}

	if err := link(port.OIDCClaims{Subject: "ada-1", Email: "ADA@Example.com", EmailVerified: true}); err != nil {
		t.Fatalf("a link with the account's own verified email: %v", err)
	}

	sess, err := w.signIn(t, adminEmail, port.OIDCClaims{Subject: "ada-1", EmailVerified: false})
	if err != nil {
		t.Fatalf("a sign-in after the link: %v", err)
	}

	if got := authenticate(t, w.a, sess.AccessToken); got.Account.ID != w.admin.Account.ID {
		t.Errorf("the sign-in found %s, want the linked admin %s", got.Account.ID, w.admin.Account.ID)
	}
}

// TestSSO_flowsAndGrantsAreUsedOnceAndLapse holds the lifetimes on the
// fake clock: a flow lasts 10 minutes, a grant 2, each works once, and a
// wrong verifier uses a grant up.
func TestSSO_flowsAndGrantsAreUsedOnceAndLapse(t *testing.T) {
	claims := port.OIDCClaims{Subject: "bo-1", Email: "bo@example.com", EmailVerified: true}

	synctest.Test(t, func(t *testing.T) {
		w := newSSOWorld(t)

		started := func() (client, string) {
			c := newClient("bo@example.com", port.SSOReturnWeb)

			authURL, err := w.a.StartSSO(t.Context(), c.start)
			if err != nil {
				t.Fatal(err)
			}

			return c, authURL
		}

		lapsed, authURL := started()
		state, code := w.idp.signIn(t, authURL, claims)
		time.Sleep(10 * time.Minute)

		to, err := w.a.FinishSSO(t.Context(), state, code)
		wantCode(t, "a flow 10 minutes old", err, port.CodeExpired)

		if to != webReturn+"#sso_error=expired&sso_challenge="+lapsed.start.ClientChallenge {
			t.Errorf("a lapsed flow returns to %q, want sso_error=expired", to)
		}

		_, err = w.a.FinishSSO(t.Context(), state, code)
		wantCode(t, "a lapsed flow again", err, port.CodeUnauthenticated)

		app := newClient("bo@example.com", port.SSOReturnApp)

		appURL, err := w.a.StartSSO(t.Context(), app.start)
		if err != nil {
			t.Fatal(err)
		}

		state, code = w.idp.signIn(t, appURL, claims)
		time.Sleep(10 * time.Minute)

		if to, _ := w.a.FinishSSO(t.Context(), state, code); to != "dalbang://sso#sso_error=expired&sso_challenge="+app.start.ClientChallenge {
			t.Errorf("a lapsed app flow returns to %q, want the app's link with sso_error=expired", to)
		}

		c, authURL := started()
		state, code = w.idp.signIn(t, authURL, claims)
		time.Sleep(10*time.Minute - time.Nanosecond)

		to, err = w.a.FinishSSO(t.Context(), state, code)
		if err != nil {
			t.Fatalf("a flow just under 10 minutes old: %v", err)
		}

		_, err = w.a.FinishSSO(t.Context(), state, code)
		wantCode(t, "a flow used twice", err, port.CodeUnauthenticated)

		grant := grantCode(t, to)

		_, err = w.a.ExchangeSSO(t.Context(), grant, rand.Text()+rand.Text())
		wantCode(t, "a wrong verifier", err, port.CodeUnauthenticated)

		_, err = w.a.ExchangeSSO(t.Context(), grant, c.verifier)
		wantCode(t, "the right verifier after a wrong one", err, port.CodeUnauthenticated)

		exchangeAfter := func(wait time.Duration) error {
			c, authURL := started()

			to, err := w.finish(t, authURL, claims)
			if err != nil {
				t.Fatal(err)
			}

			time.Sleep(wait)

			_, err = w.a.ExchangeSSO(t.Context(), grantCode(t, to), c.verifier)

			return err
		}

		wantCode(t, "a grant 2 minutes old", exchangeAfter(2*time.Minute), port.CodeUnauthenticated)

		if err := exchangeAfter(2*time.Minute - time.Nanosecond); err != nil {
			t.Errorf("a grant just under 2 minutes old: %v", err)
		}
	})
}

// TestSSO_keepsSecretsSealed: the client secret and the server's verifier
// are stored only sealed, and no event holds either.
func TestSSO_keepsSecretsSealed(t *testing.T) {
	w := newSSOWorld(t)

	c := newClient("bo@example.com", port.SSOReturnWeb)

	authURL, err := w.a.StartSSO(t.Context(), c.start)
	if err != nil {
		t.Fatal(err)
	}

	state, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}

	err = w.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		prov, err := tx.SSOProvider(ctx, ssoTeam)
		if err != nil {
			return err
		}

		flow, err := tx.TakeSSOFlow(ctx, sha256.Sum256([]byte(state.Query().Get("state"))))
		if err != nil {
			return err
		}

		for name, sealed := range map[string]port.Sealed{"client secret": prov.ClientSecret, "verifier": flow.Verifier} {
			if sealed.Validate() != nil {
				t.Errorf("the %s is stored unsealed", name)
			}
		}

		w.idp.mu.Lock()
		defer w.idp.mu.Unlock()

		for _, secret := range append([]string{w.idp.secret}, w.idp.verifiers...) {
			for _, form := range leakForms(secret) {
				if strings.Contains(string(prov.ClientSecret)+string(flow.Verifier), form) {
					t.Errorf("storage holds a secret as %q", form)
				}
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	w.idp.mu.Lock()
	secrets := append([]string{w.idp.secret}, w.idp.verifiers...)
	w.idp.mu.Unlock()

	wantNoSecrets(t, storedEvents(t, w.repo), secrets)
}

func TestSSO_providersAreTheAdminsToSet(t *testing.T) {
	w := newSSOWorld(t)

	_, err := w.signIn(t, "bo@example.com", port.OIDCClaims{Subject: "bo-1", Email: "bo@example.com", EmailVerified: true})
	if err != nil {
		t.Fatal(err)
	}

	var bo port.Account

	err = w.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		bo, _, err = tx.AccountByEmail(ctx, "bo@example.com")

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	in := port.SSOProviderInput{Issuer: ssoIssuer, ClientID: w.idp.clientID, EmailDomain: "example.com"}

	_, err = w.a.SetSSOProvider(t.Context(), port.Principal{Account: bo}, ssoTeam, in)
	wantCode(t, "a member sets the provider", err, port.CodeForbidden)
	wantCode(t, "a member removes the provider", w.a.RemoveSSOProvider(t.Context(), port.Principal{Account: bo}, ssoTeam), port.CodeForbidden)

	if _, err := w.a.SetSSOProvider(t.Context(), w.admin, ssoTeam, in); err != nil {
		t.Fatalf("a change that keeps the secret: %v", err)
	}

	if _, err := w.signIn(t, "bo@example.com", port.OIDCClaims{Subject: "bo-1"}); err != nil {
		t.Errorf("a sign-in with the kept secret: %v", err)
	}

	_, err = w.a.SetSSOProvider(t.Context(), w.admin, "team-2", in)
	wantCode(t, "a provider for an unknown team", err, port.CodeNotFound)

	if err := w.a.RemoveSSOProvider(t.Context(), w.admin, ssoTeam); err != nil {
		t.Fatal(err)
	}

	_, err = w.a.SetSSOProvider(t.Context(), w.admin, ssoTeam, in)
	wantCode(t, "a provider without a secret", err, port.CodeInvalid)

	_, err = w.a.StartSSO(t.Context(), newClient("bo@example.com", port.SSOReturnWeb).start)
	wantCode(t, "a start after the removal", err, port.CodeNotFound)
}

func TestSSO_limitsStartsForAnEmail(t *testing.T) {
	w := newSSOWorld(t)

	var err error
	for range 6 {
		_, err = w.a.StartSSO(t.Context(), newClient("bo@example.com", port.SSOReturnWeb).start)
	}

	wantCode(t, "the sixth start in a window", err, port.CodeRateLimited)

	if _, err := w.a.StartSSO(t.Context(), newClient("cy@example.com", port.SSOReturnWeb).start); err != nil {
		t.Errorf("another email's start: %v", err)
	}
}

// TestSSO_limitsStartsForAClientAddress: a client address may start 60
// sign-ins in a window, and the 61st fails with rate_limited before it spends
// anything of its email's five.
func TestSSO_limitsStartsForAClientAddress(t *testing.T) {
	w := newSSOWorld(t)

	start := func(email, client string) error {
		s := newClient(email, port.SSOReturnWeb).start
		s.Client = netip.MustParseAddr(client)
		_, err := w.a.StartSSO(t.Context(), s)

		return err
	}

	for i := range 60 {
		if err := start(fmt.Sprintf("u%d@example.com", i), "198.51.100.7"); err != nil {
			t.Fatalf("start %d of one address: %v", i+1, err)
		}
	}

	wantCode(t, "the 61st start of one address", start("bo@example.com", "198.51.100.7"), port.CodeRateLimited)

	for i := range 5 {
		if err := start("bo@example.com", fmt.Sprintf("203.0.113.%d", i+1)); err != nil {
			t.Fatalf("start %d for bo from other addresses, after the refused one: %v", i+1, err)
		}
	}
}

// TestSSO_countsAClientByItsNetwork: an IPv4 address and its mapped form are
// one client, and so are the addresses of one IPv6 /64, which a spray changes
// at will; two IPv4 addresses, two /64s and the address of a request no one
// could tell are not.
func TestSSO_countsAClientByItsNetwork(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second netip.Addr
		one           bool
	}{
		{"an IPv4 address and its mapped form", netip.MustParseAddr("203.0.113.9"), netip.MustParseAddr("::ffff:203.0.113.9"), true},
		{"two addresses of one IPv6 /64", netip.MustParseAddr("2001:db8:1:2::1"), netip.MustParseAddr("2001:db8:1:2:ffff::7"), true},
		{"addresses of two IPv6 /64s", netip.MustParseAddr("2001:db8:1:2::1"), netip.MustParseAddr("2001:db8:1:3::1"), false},
		{"two IPv4 addresses", netip.MustParseAddr("203.0.113.9"), netip.MustParseAddr("203.0.113.10"), false},
		{"an address and none", netip.MustParseAddr("203.0.113.9"), netip.Addr{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newSSOWorld(t)

			start := func(i int, client netip.Addr) error {
				s := newClient(fmt.Sprintf("u%d@example.com", i), port.SSOReturnWeb).start
				s.Client = client
				_, err := w.a.StartSSO(t.Context(), s)

				return err
			}

			for i := range 60 {
				if err := start(i, tc.first); err != nil {
					t.Fatalf("start %d of %s: %v", i+1, tc.first, err)
				}
			}

			err := start(60, tc.second)
			if tc.one != errors.Is(err, port.ErrRateLimited) || !tc.one && err != nil {
				t.Errorf("the 61st start, from %s after 60 from %s: %v, want refused %v", tc.second, tc.first, err, tc.one)
			}
		})
	}
}

// TestSSO_aLinkStartIsNotCountedByClientAddress: linking is the signed-in
// account's own act, so an address whose starts a spray has used up can
// still link.
func TestSSO_aLinkStartIsNotCountedByClientAddress(t *testing.T) {
	w := newSSOWorld(t)
	spray := netip.MustParseAddr("198.51.100.7")

	for i := range 60 {
		s := newClient(fmt.Sprintf("u%d@example.com", i), port.SSOReturnWeb).start
		s.Client = spray

		if _, err := w.a.StartSSO(t.Context(), s); err != nil {
			t.Fatalf("start %d: %v", i+1, err)
		}
	}

	link := newClient("", port.SSOReturnWeb).start
	link.Client = spray

	if _, err := w.a.StartSSOLink(t.Context(), w.admin, link); err != nil {
		t.Errorf("a link start from an address whose sign-in starts are used up: %v", err)
	}
}

func TestSSO_withoutAPublicOriginHasNoReturn(t *testing.T) {
	a, _ := newApp(t)

	to, err := a.FinishSSO(t.Context(), rand.Text(), rand.Text())
	wantCode(t, "a callback on a server without single sign-on", err, port.CodeUnavailable)

	if to != "" {
		t.Errorf("a server without single sign-on returns to %q, want none", to)
	}

	_, err = a.StartSSO(t.Context(), newClient("bo@example.com", port.SSOReturnWeb).start)
	wantCode(t, "a start on a server without single sign-on", err, port.CodeNotFound)
}

// TestSSO_dailySweepDropsLapsedSignIns: a sign-in abandoned at the provider
// or before its exchange stays stored only until the daily sweep after it
// lapses: past it, its state and its grant code answer as unknown ones,
// not as lapsed ones, while a sign-in still under way completes.
func TestSSO_dailySweepDropsLapsedSignIns(t *testing.T) {
	claims := port.OIDCClaims{Subject: "bo-1", Email: "bo@example.com", EmailVerified: true}

	synctest.Test(t, func(t *testing.T) {
		w := newSSOWorld(t)

		abandoned := newClient("bo@example.com", port.SSOReturnWeb)
		authURL, err := w.a.StartSSO(t.Context(), abandoned.start)
		mustDo(t, "StartSSO", err)
		state, code := w.idp.signIn(t, authURL, claims)

		unexchanged := newClient("bo@example.com", port.SSOReturnWeb)
		authURL, err = w.a.StartSSO(t.Context(), unexchanged.start)
		mustDo(t, "StartSSO", err)
		to, err := w.finish(t, authURL, claims)
		mustDo(t, "FinishSSO", err)

		time.Sleep(11 * time.Minute)

		fresh := newClient("bo@example.com", port.SSOReturnWeb)
		freshURL, err := w.a.StartSSO(t.Context(), fresh.start)
		mustDo(t, "StartSSO", err)

		mustDo(t, "Sweep", app.NewRetention(w.repo, false).Sweep(t.Context(), time.Now()))

		_, err = w.a.FinishSSO(t.Context(), state, code)
		wantCode(t, "a lapsed flow after the sweep", err, port.CodeUnauthenticated)
		_, err = w.a.ExchangeSSO(t.Context(), grantCode(t, to), unexchanged.verifier)
		wantCode(t, "a lapsed grant after the sweep", err, port.CodeUnauthenticated)

		freshTo, err := w.finish(t, freshURL, claims)
		mustDo(t, "FinishSSO of the fresh flow", err)
		must(w.a.ExchangeSSO(t.Context(), grantCode(t, freshTo), fresh.verifier))(t, "ExchangeSSO of the fresh flow")
	})
}
