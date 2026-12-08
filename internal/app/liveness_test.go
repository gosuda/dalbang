package app_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// ended reports whether the watch that done belongs to has returned, and
// what it returned.
func ended(done <-chan error) (error, bool) {
	select {
	case err := <-done:
		return err, true
	default:
		return nil, false
	}
}

// wantShutOut fails the test unless every LiveView use case refuses p as
// unauthenticated.
func (r *rig) wantShutOut(p port.Principal, lease port.LeaseID) {
	r.t.Helper()

	ctx := r.t.Context()
	key := port.KeyInput{Keysym: 'b', Down: true}

	_, err := r.app.AcquireScreen(ctx, p)
	wantCode(r.t, "AcquireScreen", err, port.CodeUnauthenticated)
	_, err = r.app.RenewScreen(ctx, p, lease)
	wantCode(r.t, "RenewScreen", err, port.CodeUnauthenticated)
	wantCode(r.t, "SendScreenInput", r.app.SendScreenInput(ctx, p, lease, key), port.CodeUnauthenticated)
	wantCode(r.t, "ReleaseScreen", r.app.ReleaseScreen(ctx, p, lease), port.CodeUnauthenticated)
	wantCode(r.t, "WatchScreen", r.app.WatchScreen(ctx, p, discard), port.CodeUnauthenticated)
}

// TestLiveView_revocationEndsTheSessionsUses: a session revoked while it
// watches the screen and holds the lease with a key down loses all of it at
// once: its watch ends as unauthenticated, its lease ends as session_ended
// with the key let go, and every later use is refused. Another session of
// the same account keeps watching and takes the screen.
func TestLiveView_revocationEndsTheSessionsUses(t *testing.T) {
	revocations := map[string]func(r *rig, p port.Principal, sess port.Session) error{
		"sign-out": func(r *rig, p port.Principal, _ port.Session) error {
			return r.app.SignOut(r.t.Context(), p)
		},
		"refresh-token reuse": func(r *rig, _ port.Principal, sess port.Session) error {
			if _, err := r.app.Refresh(r.t.Context(), sess.RefreshToken); err != nil {
				return err
			}

			_, err := r.app.Refresh(r.t.Context(), sess.RefreshToken)
			wantCode(r.t, "Refresh with a rotated-away token", err, port.CodeUnauthenticated)

			return nil
		},
	}

	for name, revoke := range revocations {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				phone := r.person("ada")
				laptop, tokens := r.session(phone.Account.ID, "ses-laptop")
				r.wake(phone)

				onPhone := r.watch(t.Context(), phone, discard)
				onLaptop := r.watch(t.Context(), laptop, discard)
				lease := r.acquire(laptop)
				r.input(laptop, lease, port.KeyInput{Keysym: 'a', Down: true})
				synctest.Wait()
				logged := len(storedEvents(t, r.repo))

				if err := revoke(r, laptop, tokens); err != nil {
					t.Fatalf("revoke: %v", err)
				}
				synctest.Wait()

				if err, done := ended(onLaptop); !done {
					t.Error("the revoked session still watches the screen")
				} else {
					wantCode(t, "the revoked session's watch", err, port.CodeUnauthenticated)
				}
				r.wantNothingHeld(r.running(phone), "after the revocation")
				r.wantShutOut(laptop, lease.ID)

				var released []port.ScreenLeaseReleased
				for _, e := range storedEvents(t, r.repo)[logged:] {
					if e.Kind == port.KindScreenLeaseReleased {
						released = append(released, decode[port.ScreenLeaseReleased](t, []port.Event{e}, e.Kind))
					}
				}
				if want := (port.ScreenLeaseReleased{Holder: "session/ses-laptop", Reason: port.ReleasedOnSessionEnd}); len(released) != 1 || released[0] != want {
					t.Errorf("screen.lease_released %+v, want once %+v", released, want)
				}

				if err, done := ended(onPhone); done {
					t.Errorf("the account's other session stopped watching: %v", err)
				}
				r.acquire(phone)
			})
		})
	}
}

// TestLiveView_sessionOutlivesItsAccessToken: a watch is bound to its
// session, not to the hour of its access token. It runs until the session's
// refresh expiry, which each refresh moves on, and ends as unauthenticated
// once the latest one passes.
func TestLiveView_sessionOutlivesItsAccessToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const day = 24 * time.Hour

		r := newRig(t)
		start := time.Now()
		ada := r.person("ada")
		laptop, tokens := r.session(ada.Account.ID, "ses-laptop")
		r.wake(ada)

		ctx, stop := context.WithCancel(t.Context())
		defer stop()

		onLaptop := r.watch(ctx, laptop, discard)

		time.Sleep(29 * day)
		if _, err := r.app.Refresh(t.Context(), tokens.RefreshToken); err != nil {
			t.Fatalf("Refresh: %v", err)
		}

		time.Sleep(day + time.Hour)
		synctest.Wait()
		if err, done := ended(onLaptop); done {
			t.Fatalf("the watch ended past the first refresh expiry, which a refresh moved on: %v", err)
		}
		lease := r.acquire(laptop)

		time.Sleep(time.Until(start.Add(59*day + time.Minute)))
		synctest.Wait()
		if err, done := ended(onLaptop); !done {
			t.Error("the watch runs past the session's refresh expiry")
		} else {
			wantCode(t, "the expired session's watch", err, port.CodeUnauthenticated)
		}
		r.wantShutOut(laptop, lease.ID)
	})
}
