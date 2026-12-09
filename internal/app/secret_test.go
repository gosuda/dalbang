package app

import (
	"context"
	"crypto/rand"
	"errors"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/disk"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

// takeEverySlot takes every argon2id slot of a, as a burst of password
// checks in flight would, and returns how many it took.
func takeEverySlot(a *App) int {
	taken := 0
	for a.passwords.slots.TryAcquire(1) {
		taken++
	}

	return taken
}

// TestApp_passwordWorkWaitsForASlot: SignIn, Setup and AcceptInvite run
// argon2id only in one of GOMAXPROCS slots, so a burst of them cannot hold
// more than GOMAXPROCS times its memory cost at once. A caller whose ctx ends
// while it waits gets unavailable, the code that tells a client to retry.
func TestApp_passwordWorkWaitsForASlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		claimed, admin, invite := claimedApp(t)
		unclaimed := withoutComputers(t)
		token := issueSetupToken(t, unclaimed)

		if slots := takeEverySlot(claimed); slots != runtime.GOMAXPROCS(0) {
			t.Errorf("%d argon2id slots, want GOMAXPROCS, %d", slots, runtime.GOMAXPROCS(0))
		}

		takeEverySlot(unclaimed)

		calls := map[string]func(context.Context) error{
			"SignIn": func(ctx context.Context) error {
				_, err := claimed.SignIn(ctx, admin)

				return err
			},
			"Setup": func(ctx context.Context) error {
				_, err := unclaimed.Setup(ctx, port.SetupClaim{Token: token, Email: admin.Email, Name: "Ada", Password: admin.Password})

				return err
			},
			"AcceptInvite": func(ctx context.Context) error {
				_, err := claimed.AcceptInvite(ctx, port.InviteAcceptance{Code: invite, Email: "bob@example.com", Name: "Bob", Password: rand.Text()})

				return err
			},
		}

		for name, call := range calls {
			if code, waited := codeOnceCanceled(t, call); !waited || code != port.CodeUnavailable {
				t.Errorf("%s with every slot taken: waited %v, code %q; want it to wait and then fail as %q", name, waited, code, port.CodeUnavailable)
			}
		}

		claimed.passwords.slots.Release(1)

		if _, err := claimed.SignIn(t.Context(), admin); err != nil {
			t.Errorf("SignIn once a slot is free: %v", err)
		}
	})
}

// TestApp_Setup_tokenReplacedWhileHashing: the claim must stand on the
// setup token current when it commits, so a token replaced while the
// password waits to be hashed no longer claims.
func TestApp_Setup_tokenReplacedWhileHashing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := withoutComputers(t)
		older := issueSetupToken(t, a)
		takeEverySlot(a)

		claim := inBackground(func() error {
			_, err := a.Setup(t.Context(), port.SetupClaim{Token: older, Email: "ada@example.com", Name: "Ada", Password: rand.Text()})

			return err
		})
		synctest.Wait()

		newer := issueSetupToken(t, a)
		a.passwords.slots.Release(1)

		if err := claim(); !errors.Is(err, port.ErrUnauthenticated) {
			t.Errorf("Setup with a token replaced while it waited: %v, want %v", err, port.ErrUnauthenticated)
		}

		if _, err := a.Setup(t.Context(), port.SetupClaim{Token: newer, Email: "ada@example.com", Name: "Ada", Password: rand.Text()}); err != nil {
			t.Errorf("Setup with the newer token: %v", err)
		}
	})
}

// TestApp_AcceptInvite_expiresWhileHashing: an invite that expires while the
// password waits to be hashed must make no account.
func TestApp_AcceptInvite_expiresWhileHashing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, _, code := claimedApp(t)
		takeEverySlot(a)

		acceptance := inBackground(func() error {
			_, err := a.AcceptInvite(t.Context(), port.InviteAcceptance{Code: code, Email: "bob@example.com", Name: "Bob", Password: rand.Text()})

			return err
		})
		synctest.Wait()

		time.Sleep(inviteLifetime)
		a.passwords.slots.Release(1)

		if err := acceptance(); !errors.Is(err, port.ErrExpired) {
			t.Errorf("AcceptInvite of an invite that expired while it waited: %v, want %v", err, port.ErrExpired)
		}
	})
}

// inBackground starts call and returns a function that waits for its error.
func inBackground(call func() error) func() error {
	var (
		wg  sync.WaitGroup
		err error
	)

	wg.Go(func() { err = call() })

	return func() error {
		wg.Wait()

		return err
	}
}

// codeOnceCanceled starts call and reports whether it blocked. When it did,
// codeOnceCanceled cancels its ctx; either way it returns the code call
// failed with.
func codeOnceCanceled(t *testing.T, call func(context.Context) error) (port.Code, bool) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var (
		wg   sync.WaitGroup
		err  error
		done = make(chan struct{})
	)

	wg.Go(func() {
		defer close(done)

		err = call(ctx)
	})
	synctest.Wait()

	waited := true

	select {
	case <-done:
		waited = false
	default:
	}

	cancel()
	wg.Wait()
	code, _ := port.Classify(err)

	return code, waited
}

// withoutComputers returns an App with no computers on a fresh memrepo.
func withoutComputers(t *testing.T) *App {
	t.Helper()

	a, err := New(memrepo.New(), Computers{}, Agent{}, &disk.Meter{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return a
}

// claimedApp returns an App claimed by an admin, the admin's credentials and
// the code of an open invite.
func claimedApp(t *testing.T) (*App, port.Credentials, string) {
	t.Helper()

	a := withoutComputers(t)
	admin := port.Credentials{Email: "ada@example.com", Password: rand.Text()}

	sess, err := a.Setup(t.Context(), port.SetupClaim{Token: issueSetupToken(t, a), Email: admin.Email, Name: "Ada", Password: admin.Password})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	p, err := a.Authenticate(t.Context(), sess.AccessToken)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}

	inv, err := a.CreateInvite(t.Context(), p, port.InviteRequest{Role: port.RoleMember})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}

	return a, admin, inv.Code
}

func issueSetupToken(t *testing.T, a *App) string {
	t.Helper()

	token, err := a.IssueSetupToken(t.Context())
	if err != nil {
		t.Fatalf("IssueSetupToken: %v", err)
	}

	return token
}
