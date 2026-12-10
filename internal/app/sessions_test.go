package app_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/argon2"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/port"
)

func signIn(t *testing.T, a *app.App, email, password string) port.Session {
	t.Helper()

	sess, err := a.SignIn(t.Context(), port.Credentials{Email: email, Password: password})
	if err != nil {
		t.Fatalf("SignIn(%s): %v", email, err)
	}

	return sess
}

func refresh(t *testing.T, a *app.App, refreshToken string) port.Session {
	t.Helper()

	sess, err := a.Refresh(t.Context(), refreshToken)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	return sess
}

// TestApp_SignIn: the right password opens a new session whatever the ASCII
// case of the email; a wrong password and an unknown email look the same.
func TestApp_SignIn(t *testing.T) {
	t.Parallel()

	a, repo := newApp(t)
	claim, first := setUp(t, a)
	sess := signIn(t, a, strings.ToUpper(claim.Email), claim.Password)

	p := authenticate(t, a, sess.AccessToken)
	if p.Account.Email != claim.Email || p.SessionID == authenticate(t, a, first.AccessToken).SessionID {
		t.Errorf("SignIn gave principal %+v, want a new session of %s", p, claim.Email)
	}

	if got := decode[port.SessionStarted](t, storedEvents(t, repo)[3:], port.KindSessionStarted); got.SessionID != p.SessionID {
		t.Errorf("session.started names session %s, want %s", got.SessionID, p.SessionID)
	}

	_, err := a.SignIn(t.Context(), port.Credentials{Email: claim.Email, Password: rand.Text()})
	wantCode(t, "SignIn with a wrong password", err, port.CodeUnauthenticated)

	_, err = a.SignIn(t.Context(), port.Credentials{Email: "nobody@example.com", Password: claim.Password})
	wantCode(t, "SignIn with an unknown email", err, port.CodeUnauthenticated)

	_, err = a.SignIn(t.Context(), port.Credentials{Email: "ada", Password: claim.Password})
	wantCode(t, "SignIn with a malformed email", err, port.CodeInvalid)
}

// TestApp_SignIn_unknownEmail: an unknown email must cost a full argon2id
// verification, or response time would tell which emails have accounts.
// argon2id allocates its whole memory cost, so the process's allocation
// counter shows whether one ran. Not parallel: the counter is process-wide.
func TestApp_SignIn_unknownEmail(t *testing.T) {
	a, _ := newApp(t)
	claim, _ := setUp(t, a)

	var before, after runtime.MemStats

	runtime.ReadMemStats(&before)

	_, err := a.SignIn(t.Context(), port.Credentials{Email: "nobody@example.com", Password: claim.Password})

	runtime.ReadMemStats(&after)
	wantCode(t, "SignIn with an unknown email", err, port.CodeUnauthenticated)

	if allocated, want := after.TotalAlloc-before.TotalAlloc, uint64(19456*1024); allocated < want {
		t.Errorf("SignIn with an unknown email allocated %d bytes, want at least the %d of one argon2id run", allocated, want)
	}
}

// TestApp_SignIn_storedCost: a hash made under another cost must still
// verify, so verification has to read the cost from the stored hash.
func TestApp_SignIn_storedCost(t *testing.T) {
	t.Parallel()

	a, repo := newApp(t)
	password, salt := rand.Text(), []byte(rand.Text())
	key := argon2.IDKey([]byte(password), salt, 3, 64, 2, 32)
	stored := port.PasswordHash(fmt.Sprintf("$argon2id$v=19$m=64,t=3,p=2$%s$%s",
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)))

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateAccount(ctx, port.Account{ID: "older", Email: inviteeEmail, Name: "Bob", Role: port.RoleMember}, stored)
	})
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	signIn(t, a, inviteeEmail, password)

	_, err = a.SignIn(t.Context(), port.Credentials{Email: inviteeEmail, Password: rand.Text()})
	wantCode(t, "SignIn with a wrong password", err, port.CodeUnauthenticated)
}

// TestApp_SignIn_malformedStoredHash: a stored hash outside the canonical
// argon2id PHC form or RFC 9106's bounds is a server fault. It must not
// panic, allocate gigabytes or count as a wrong password.
func TestApp_SignIn_malformedStoredHash(t *testing.T) {
	t.Parallel()

	b64 := func(n int) string { return base64.RawStdEncoding.EncodeToString(make([]byte, n)) }
	salt, key := b64(16), b64(32)
	cases := []struct{ name, stored string }{
		{"zero passes", "$argon2id$v=19$m=64,t=0,p=1$" + salt + "$" + key},
		{"zero lanes", "$argon2id$v=19$m=64,t=1,p=0$" + salt + "$" + key},
		{"under 8 KiB per lane", "$argon2id$v=19$m=15,t=1,p=2$" + salt + "$" + key},
		{"over 2 GiB", "$argon2id$v=19$m=2097153,t=1,p=1$" + salt + "$" + key},
		{"argon2i", "$argon2i$v=19$m=64,t=1,p=1$" + salt + "$" + key},
		{"version 16", "$argon2id$v=16$m=64,t=1,p=1$" + salt + "$" + key},
		{"cost not canonical", "$argon2id$v=19$m=064,t=1,p=1$" + salt + "$" + key},
		{"salt of 4 bytes", "$argon2id$v=19$m=64,t=1,p=1$" + b64(4) + "$" + key},
		{"key of 31 bytes", "$argon2id$v=19$m=64,t=1,p=1$" + salt + "$" + b64(31)},
	}

	a, repo := newApp(t)

	for _, tc := range cases {
		email := strings.ToLower(rand.Text()) + "@example.com"

		err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			return tx.CreateAccount(ctx, port.Account{ID: port.AccountID(email), Email: email, Name: "Bob", Role: port.RoleMember}, port.PasswordHash(tc.stored))
		})
		if err != nil {
			t.Fatalf("CreateAccount: %v", err)
		}

		_, err = a.SignIn(t.Context(), port.Credentials{Email: email, Password: rand.Text()})
		wantCode(t, "SignIn against a stored hash with "+tc.name, err, port.CodeInternal)
	}
}

// TestApp_SignIn_rateLimited: five failures for one email within 15 minutes
// lock out that email in any ASCII case, the right password included, until
// the window passes. An unknown email is limited the same way, so the limit
// does not reveal which emails exist, and other emails stay open.
func TestApp_SignIn_rateLimited(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		a, _ := newApp(t)
		claim, _ := setUp(t, a)

		for _, email := range []string{claim.Email, "Ada@example.com", "ADA@example.com", "aDa@example.com", "adA@EXAMPLE.com"} {
			_, err := a.SignIn(t.Context(), port.Credentials{Email: email, Password: rand.Text()})
			wantCode(t, "SignIn with a wrong password", err, port.CodeUnauthenticated)
		}

		for range 5 {
			_, err := a.SignIn(t.Context(), port.Credentials{Email: "nobody@example.com", Password: rand.Text()})
			wantCode(t, "SignIn for an unknown email", err, port.CodeUnauthenticated)
		}

		_, err := a.SignIn(t.Context(), port.Credentials{Email: strings.ToUpper(claim.Email), Password: claim.Password})
		wantCode(t, "SignIn with the right password after five failures", err, port.CodeRateLimited)

		_, err = a.SignIn(t.Context(), port.Credentials{Email: "nobody@example.com", Password: claim.Password})
		wantCode(t, "SignIn for an unknown email after five failures", err, port.CodeRateLimited)

		_, err = a.SignIn(t.Context(), port.Credentials{Email: "carol@example.com", Password: claim.Password})
		wantCode(t, "SignIn for another email", err, port.CodeUnauthenticated)

		time.Sleep(15*time.Minute - time.Nanosecond)

		_, err = a.SignIn(t.Context(), port.Credentials{Email: claim.Email, Password: claim.Password})
		wantCode(t, "SignIn just before the window passes", err, port.CodeRateLimited)

		time.Sleep(time.Nanosecond)
		signIn(t, a, claim.Email, claim.Password)
	})
}

// TestApp_SignIn_successForgives: someone who mistypes four times and then
// signs in must not be one typo from a lockout.
func TestApp_SignIn_successForgives(t *testing.T) {
	t.Parallel()

	a, _ := newApp(t)
	claim, _ := setUp(t, a)
	wrong := port.Credentials{Email: claim.Email, Password: rand.Text()}

	for range 4 {
		_, _ = a.SignIn(t.Context(), wrong)
	}

	signIn(t, a, claim.Email, claim.Password)

	_, err := a.SignIn(t.Context(), wrong)
	wantCode(t, "SignIn with a wrong password after a success", err, port.CodeUnauthenticated)
}

// TestApp_Refresh: refreshing rotates both tokens; the old access token stops
// working at once.
func TestApp_Refresh(t *testing.T) {
	t.Parallel()

	a, _ := newApp(t)
	_, sess := setUp(t, a)
	p := authenticate(t, a, sess.AccessToken)
	next := refresh(t, a, sess.RefreshToken)

	if next.AccessToken == sess.AccessToken || next.RefreshToken == sess.RefreshToken {
		t.Fatalf("Refresh did not rotate both tokens")
	}

	if got := authenticate(t, a, next.AccessToken); got.SessionID != p.SessionID || got.Account.ID != p.Account.ID {
		t.Errorf("rotated access token acts for %+v, want %+v", got, p)
	}

	_, err := a.Authenticate(t.Context(), sess.AccessToken)
	wantCode(t, "Authenticate with the replaced access token", err, port.CodeUnauthenticated)

	_, err = a.Refresh(t.Context(), rand.Text())
	wantCode(t, "Refresh with an unknown token", err, port.CodeUnauthenticated)
}

// TestApp_Refresh_reuse: only a replay or a thief holds a rotated-away
// refresh token, so using one revokes the whole session for good, logs why
// once, and fails although the revocation stands.
func TestApp_Refresh_reuse(t *testing.T) {
	t.Parallel()

	a, repo := newApp(t)
	_, stolen := setUp(t, a)
	p := authenticate(t, a, stolen.AccessToken)
	current := refresh(t, a, stolen.RefreshToken)

	for range 2 {
		_, err := a.Refresh(t.Context(), stolen.RefreshToken)
		wantCode(t, "Refresh with a rotated-away token", err, port.CodeUnauthenticated)
	}

	_, err := a.Authenticate(t.Context(), current.AccessToken)
	wantCode(t, "Authenticate after the reuse", err, port.CodeUnauthenticated)

	_, err = a.Refresh(t.Context(), current.RefreshToken)
	wantCode(t, "Refresh with the current token after the reuse", err, port.CodeUnauthenticated)

	events := storedEvents(t, repo)
	wantKinds(t, events, port.KindSetupClaimed, port.KindAccountCreated, port.KindSessionStarted, port.KindSessionRevoked)

	want := port.SessionRevoked{SessionID: p.SessionID, Reason: port.RevokedByRefreshReuse}
	if got := decode[port.SessionRevoked](t, events, port.KindSessionRevoked); got != want {
		t.Errorf("session.revoked payload %+v, want %+v", got, want)
	}
}

// TestApp_Refresh_concurrent: two refreshes with one token must not both get
// a live session: the loser counts as a reuse and ends the session.
func TestApp_Refresh_concurrent(t *testing.T) {
	t.Parallel()

	a, _ := newApp(t)
	_, sess := setUp(t, a)

	var (
		wg      sync.WaitGroup
		results [2]port.Session
		errs    [2]error
	)

	wg.Go(func() { results[0], errs[0] = a.Refresh(t.Context(), sess.RefreshToken) })
	wg.Go(func() { results[1], errs[1] = a.Refresh(t.Context(), sess.RefreshToken) })
	wg.Wait()

	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("Refresh errors %v and %v, want exactly one failure", errs[0], errs[1])
	}

	for i, r := range results {
		if errs[i] == nil {
			_, err := a.Authenticate(t.Context(), r.AccessToken)
			wantCode(t, "Authenticate with the winner's token", err, port.CodeUnauthenticated)
		}
	}
}

// TestApp_sessionLifetimes: an access token lives one hour and a refresh
// token 30 days; past that they fail as expired, which tells the client to
// refresh or sign in again.
func TestApp_sessionLifetimes(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		a, _ := newApp(t)
		start := time.Now()
		claim, early := setUp(t, a)
		late := signIn(t, a, claim.Email, claim.Password)

		if !early.AccessExpiresAt.Equal(start.Add(time.Hour)) || !early.RefreshExpiresAt.Equal(start.Add(30*24*time.Hour)) {
			t.Errorf("session expires at %v and %v, want 1 hour and 30 days after %v", early.AccessExpiresAt, early.RefreshExpiresAt, start)
		}

		time.Sleep(time.Hour - time.Nanosecond)
		authenticate(t, a, early.AccessToken)
		time.Sleep(time.Nanosecond)

		_, err := a.Authenticate(t.Context(), early.AccessToken)
		wantCode(t, "Authenticate at one hour", err, port.CodeExpired)

		time.Sleep(30*24*time.Hour - time.Hour - time.Nanosecond)
		authenticate(t, a, refresh(t, a, early.RefreshToken).AccessToken)
		time.Sleep(time.Nanosecond)

		_, err = a.Refresh(t.Context(), late.RefreshToken)
		wantCode(t, "Refresh at 30 days", err, port.CodeExpired)
	})
}

// TestApp_SignOut: both tokens of the session stop working, the log says
// why, and the account's other sessions go on.
func TestApp_SignOut(t *testing.T) {
	t.Parallel()

	a, repo := newApp(t)
	claim, sess := setUp(t, a)
	other := signIn(t, a, claim.Email, claim.Password)
	p := authenticate(t, a, sess.AccessToken)

	if err := a.SignOut(t.Context(), p); err != nil {
		t.Fatalf("SignOut: %v", err)
	}

	_, err := a.Authenticate(t.Context(), sess.AccessToken)
	wantCode(t, "Authenticate after SignOut", err, port.CodeUnauthenticated)

	_, err = a.Refresh(t.Context(), sess.RefreshToken)
	wantCode(t, "Refresh after SignOut", err, port.CodeUnauthenticated)

	authenticate(t, a, other.AccessToken)

	want := port.SessionRevoked{SessionID: p.SessionID, Reason: port.RevokedBySignOut}
	if got := decode[port.SessionRevoked](t, storedEvents(t, repo), port.KindSessionRevoked); got != want {
		t.Errorf("session.revoked payload %+v, want %+v", got, want)
	}
}

// TestApp_SignOut_revokedBefore: a sign-out that comes after another
// revocation of its session is unauthenticated and logs no second
// revocation, so the log holds one reason per session.
func TestApp_SignOut_revokedBefore(t *testing.T) {
	t.Parallel()

	a, repo := newApp(t)
	_, sess := setUp(t, a)
	p := authenticate(t, a, sess.AccessToken)

	if err := a.SignOut(t.Context(), p); err != nil {
		t.Fatalf("SignOut: %v", err)
	}

	err := a.SignOut(t.Context(), p)
	wantCode(t, "SignOut of a revoked session", err, port.CodeUnauthenticated)

	revocations := 0
	for _, e := range storedEvents(t, repo) {
		if e.Kind == port.KindSessionRevoked {
			revocations++
		}
	}
	if revocations != 1 {
		t.Errorf("%d session.revoked events, want 1", revocations)
	}
}

// TestApp_SignOut_unknownSession: a principal whose session storage lacks
// is a server fault; not_found would tell the client something false.
func TestApp_SignOut_unknownSession(t *testing.T) {
	t.Parallel()

	a, _ := newApp(t)
	err := a.SignOut(t.Context(), port.Principal{Account: port.Account{ID: "ghost"}, SessionID: "ghost"})
	wantCode(t, "SignOut of a session storage lacks", err, port.CodeInternal)
}

// TestApp_Authenticate_orphanSession: a session whose account storage lacks
// is a server fault; passing on not_found would tell the client its own
// account does not exist. Storage refuses to store such a session, so
// accountlessRepo stands in for storage that lost the account.
func TestApp_Authenticate_orphanSession(t *testing.T) {
	t.Parallel()

	a, repo := newApp(t)
	_, admin := setUp(t, a)
	orphaned := appOn(t, accountlessRepo{repo}, app.Computers{})

	_, err := orphaned.Authenticate(t.Context(), admin.AccessToken)
	wantCode(t, "Authenticate for an account storage lacks", err, port.CodeInternal)

	_, err = orphaned.Authenticate(t.Context(), rand.Text())
	wantCode(t, "Authenticate with an unknown token", err, port.CodeUnauthenticated)
}

// accountlessRepo is storage that still finds sessions but lost every
// account.
type accountlessRepo struct{ port.Repo }

func (r accountlessRepo) Tx(ctx context.Context, fn func(context.Context, port.RepoTx) error) error {
	return r.Repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return fn(ctx, accountlessTx{tx})
	})
}

type accountlessTx struct{ port.RepoTx }

func (accountlessTx) Account(context.Context, port.AccountID) (port.Account, error) {
	return port.Account{}, port.ErrNotFound
}

// downRepo is storage that cannot serve.
type downRepo struct{}

func (downRepo) Tx(context.Context, func(context.Context, port.RepoTx) error) error {
	return fmt.Errorf("begin: %w", port.ErrUnavailable)
}

func (downRepo) Ready(context.Context) error {
	return fmt.Errorf("ping: %w", port.ErrUnavailable)
}

func (downRepo) PutBlob(context.Context, []byte) (port.BlobRef, error) {
	return "", fmt.Errorf("put blob: %w", port.ErrUnavailable)
}

func (downRepo) Blob(context.Context, port.BlobRef) ([]byte, error) {
	return nil, fmt.Errorf("blob: %w", port.ErrUnavailable)
}

func (downRepo) BlobSize(context.Context, port.BlobRef) (int64, error) {
	return 0, fmt.Errorf("blob size: %w", port.ErrUnavailable)
}

func (downRepo) SweepBlobs(context.Context, time.Time) (int, error) {
	return 0, fmt.Errorf("sweep blobs: %w", port.ErrUnavailable)
}

// TestApp_Ready: an App on storage that serves is ready.
func TestApp_Ready(t *testing.T) {
	t.Parallel()

	a, _ := newApp(t)
	if err := a.Ready(t.Context()); err != nil {
		t.Errorf("Ready on a ready repo: %v", err)
	}
}

// TestApp_storageDown: when storage cannot serve, every use case says so,
// which tells the client to retry, and none mistakes it for a verdict on
// the credentials it was given.
func TestApp_storageDown(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	a := appOn(t, downRepo{}, app.Computers{})
	admin := port.Principal{Account: port.Account{ID: "ada", Role: port.RoleAdmin}, SessionID: "session"}
	calls := map[string]func() error{
		"Ready": func() error { return a.Ready(ctx) },
		"IssueSetupToken": func() error {
			_, err := a.IssueSetupToken(ctx)

			return err
		},
		"Setup": func() error {
			_, err := a.Setup(ctx, claimWith(rand.Text()))

			return err
		},
		"CreateInvite": func() error {
			_, err := a.CreateInvite(ctx, admin, port.InviteRequest{Role: port.RoleMember})

			return err
		},
		"AcceptInvite": func() error {
			_, err := a.AcceptInvite(ctx, port.InviteAcceptance{Code: rand.Text(), Email: inviteeEmail, Name: "Bob", Password: rand.Text()})

			return err
		},
		"SignIn": func() error {
			_, err := a.SignIn(ctx, port.Credentials{Email: adminEmail, Password: rand.Text()})

			return err
		},
		"Refresh": func() error {
			_, err := a.Refresh(ctx, rand.Text())

			return err
		},
		"SignOut": func() error { return a.SignOut(ctx, admin) },
		"Authenticate": func() error {
			_, err := a.Authenticate(ctx, rand.Text())

			return err
		},
	}

	for name, call := range calls {
		wantCode(t, name, call(), port.CodeUnavailable)
	}
}

// TestApp_eventsHoldNoSecrets: every use case that logs runs once, and then
// no event may hold any token, password or stored password hash it handled,
// raw, hashed or encoded.
func TestApp_eventsHoldNoSecrets(t *testing.T) {
	t.Parallel()

	a, repo := newApp(t)
	setupToken := issue(t, a)
	claim := claimWith(setupToken)

	admin, err := a.Setup(t.Context(), claim)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	inv := invite(t, a, admin, inviteeEmail)
	acceptance := acceptanceOf(inv, inviteeEmail)

	member, err := a.AcceptInvite(t.Context(), acceptance)
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}

	signedIn := signIn(t, a, acceptance.Email, acceptance.Password)
	rotated := refresh(t, a, signedIn.RefreshToken)

	if _, err := a.Refresh(t.Context(), signedIn.RefreshToken); err == nil {
		t.Fatalf("Refresh with a rotated-away token succeeded")
	}

	if err := a.SignOut(t.Context(), authenticate(t, a, admin.AccessToken)); err != nil {
		t.Fatalf("SignOut: %v", err)
	}

	secrets := []string{setupToken, claim.Password, inv.Code, acceptance.Password}
	for _, s := range []port.Session{admin, member, signedIn, rotated} {
		secrets = append(secrets, s.AccessToken, s.RefreshToken)
	}

	for _, email := range []string{claim.Email, acceptance.Email} {
		stored := string(storedPasswordHash(t, repo, email))
		secrets = append(secrets, stored)
		secrets = append(secrets, strings.Split(stored, "$")[4:]...)
	}

	events := storedEvents(t, repo)
	wantKinds(t, events,
		port.KindSetupClaimed, port.KindAccountCreated, port.KindSessionStarted,
		port.KindInviteCreated,
		port.KindInviteAccepted, port.KindAccountCreated, port.KindSessionStarted,
		port.KindSessionStarted,
		port.KindSessionRevoked,
		port.KindSessionRevoked)
	wantNoSecrets(t, events, secrets)
}
