package app

import (
	"context"
	"crypto/rand"
	"sync"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

// takeEverySlot takes every argon2id slot of a, as a burst of password
// checks in flight would.
func takeEverySlot(a *App) {
	for a.passwords.slots.TryAcquire(1) {
	}
}

// TestApp_passwordWorkWaitsForASlot: SignIn, Setup and AcceptInvite run
// argon2id only in a free slot, so a burst of them cannot hold more than
// GOMAXPROCS times its memory cost at once. A caller whose ctx ends while it
// waits gets unavailable, the code that tells a client to retry.
func TestApp_passwordWorkWaitsForASlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		claimed, admin, invite := claimedApp(t)
		unclaimed := New(memrepo.New())

		token, err := unclaimed.IssueSetupToken(t.Context())
		if err != nil {
			t.Fatalf("IssueSetupToken: %v", err)
		}

		takeEverySlot(claimed)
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

// claimedApp returns an App claimed by an admin, the admin's credentials and
// the code of an open invite.
func claimedApp(t *testing.T) (*App, port.Credentials, string) {
	t.Helper()

	a := New(memrepo.New())
	admin := port.Credentials{Email: "ada@example.com", Password: rand.Text()}

	token, err := a.IssueSetupToken(t.Context())
	if err != nil {
		t.Fatalf("IssueSetupToken: %v", err)
	}

	sess, err := a.Setup(t.Context(), port.SetupClaim{Token: token, Email: admin.Email, Name: "Ada", Password: admin.Password})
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
