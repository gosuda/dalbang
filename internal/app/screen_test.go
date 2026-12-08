package app_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func (r *rig) acquire(p port.Principal) port.ScreenLease {
	r.t.Helper()

	l, err := r.app.AcquireScreen(r.t.Context(), p)
	if err != nil {
		r.t.Fatalf("AcquireScreen: %v", err)
	}

	return l
}

func (r *rig) input(p port.Principal, l port.ScreenLease, in port.ScreenInput) {
	r.t.Helper()

	if err := r.app.SendScreenInput(r.t.Context(), p, l.ID, in); err != nil {
		r.t.Fatalf("SendScreenInput %+v: %v", in, err)
	}
}

// watch runs WatchScreen for p with send until ctx ends and returns what
// it returned.
func (r *rig) watch(ctx context.Context, p port.Principal, send func(port.ScreenView) error) <-chan error {
	done := make(chan error, 1)

	r.watchers.Go(func() { done <- r.app.WatchScreen(ctx, p, send) })

	return done
}

func discard(port.ScreenView) error { return nil }

// viewer paints what WatchScreen sends, as a client would. A tile it cannot
// paint fails its send, which ends the watch with that failure.
type viewer struct {
	mu sync.Mutex
	// +checklocks:mu
	img *image.RGBA
	// +checklocks:mu
	resizes int
}

func (v *viewer) take(view port.ScreenView) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	switch view := view.(type) {
	case port.ScreenResize:
		v.img = image.NewRGBA(image.Rect(0, 0, view.Width, view.Height))
		v.resizes++
	case port.Tile:
		if v.img == nil {
			return fmt.Errorf("tile at %v before the first resize", view.Rect)
		}

		decoded, err := png.Decode(bytes.NewReader(view.Data))
		if err != nil {
			return fmt.Errorf("decode the tile at %v: %w", view.Rect, err)
		}

		if view.Codec != port.TilePNG || decoded.Bounds().Size() != view.Rect.Size() || !view.Rect.In(v.img.Rect) {
			return fmt.Errorf("tile at %v in codec %s of size %v, want a PNG of its own size inside %v", view.Rect, view.Codec, decoded.Bounds().Size(), v.img.Rect)
		}

		draw.Draw(v.img, view.Rect, decoded, decoded.Bounds().Min, draw.Src)
	}

	return nil
}

func (v *viewer) wantShows(t *testing.T, what string, want *image.RGBA, resizes int) {
	t.Helper()

	v.mu.Lock()
	defer v.mu.Unlock()

	if v.img == nil || v.img.Rect != want.Rect || !bytes.Equal(v.img.Pix, want.Pix) || v.resizes != resizes {
		t.Errorf("%s: the viewer does not show the desktop after %d resizes (it had %d)", what, resizes, v.resizes)
	}
}

// TestWatchScreen_tilesFollowTheDesktop: a watcher gets the screen's size
// and tiles that paint it, then tiles for each change, and a new size and
// whole-screen tiles after a resize; it ends when the computer leaves Ready.
func TestWatchScreen_tilesFollowTheDesktop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)

		v := &viewer{}
		done := r.watch(t.Context(), ada, v.take)
		synctest.Wait()
		v.wantShows(t, "first frame", picture(64, 48, 1), 1)

		changed := picture(64, 48, 1)
		draw.Draw(changed, image.Rect(10, 5, 30, 20), picture(64, 48, 9), image.Point{}, draw.Src)
		if err := r.running(ada).SetDesktop(changed); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		v.wantShows(t, "after a change", changed, 1)

		resized := picture(80, 60, 3)
		if err := r.running(ada).SetDesktop(resized); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		v.wantShows(t, "after a resize", resized, 2)

		r.hibernate(ada)
		wantCode(t, "WatchScreen once the computer hibernated", <-done, port.CodeConflict)
	})
}

// TestWatchScreen_leavingReadyWhileSending: a watcher still sending when its
// computer hibernates finds both the computer's life and its screen
// connection over once it looks again. It must report the computer leaving
// Ready, the conflict a client acts on, not a screen that stopped answering.
// A select between the two picks either at random, so the test runs often
// enough that a coin toss fails it.
func TestWatchScreen_leavingReadyWhileSending(t *testing.T) {
	for i := range 20 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				ada := r.person("ada")
				r.wake(ada)

				sending, hibernated := make(chan struct{}), make(chan struct{})

				var first sync.Once

				done := r.watch(t.Context(), ada, func(port.ScreenView) error {
					first.Do(func() {
						close(sending)
						<-hibernated
					})

					return nil
				})

				<-sending
				r.hibernate(ada)
				close(hibernated)

				wantCode(t, "WatchScreen once the computer hibernated", <-done, port.CodeConflict)
			})
		})
	}
}

// TestShutdown_endsAScreenDialThatNeverAnswers: a watcher whose dial hangs
// on a screen server that never greets, under a client that stays
// connected, must not keep Shutdown from hibernating the computer.
func TestShutdown_endsAScreenDialThatNeverAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)

		r.screens.freeze()
		done := r.watch(t.Context(), ada, discard)
		synctest.Wait()

		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()

		if err := r.app.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown with a screen dial under way: %v", err)
		}

		wantState(t, "after Shutdown", r.record(ada.Account.ID).Status, to(port.StateHibernated))

		if _, runs := r.host.Running(ada.Account.ID); runs {
			t.Errorf("the computer still runs after Shutdown")
		}

		wantCode(t, "the watch whose dial Shutdown ended", <-done, port.CodeConflict)
	})
}

// TestSendScreenInput_screenThatNeverAnswers: input that must dial a screen
// server that never greets fails as unavailable within the dial's bound,
// though its caller would wait an hour.
func TestSendScreenInput_screenThatNeverAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)
		l := r.acquire(ada)

		r.screens.freeze()

		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()

		start := time.Now()
		err := r.app.SendScreenInput(ctx, ada, l.ID, port.KeyInput{Keysym: 'a', Down: true})

		wantCode(t, "SendScreenInput to a screen that never answers", err, port.CodeUnavailable)

		if waited := time.Since(start); waited > time.Minute {
			t.Errorf("SendScreenInput waited %v for the screen", waited)
		}
	})
}

// TestSendScreenInput_screenThatStopsReading: input stuck in a write to a
// screen that stopped reading, as a hung Xvnc that keeps its connection open
// does, fails once the screen's write timeout passes, and holds up neither a
// takeover of the lease nor a hibernate beyond that.
func TestSendScreenInput_screenThatStopsReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)
		l := r.acquire(ada)
		r.input(ada, l, port.KeyInput{Keysym: 'a', Down: true})

		r.screens.freeze()

		stuck := make(chan error, 1)
		r.watchers.Go(func() { stuck <- r.app.SendScreenInput(t.Context(), ada, l.ID, port.TextInput{Text: "hello"}) })
		synctest.Wait()

		start := time.Now()

		if _, err := r.app.AcquireScreen(t.Context(), r.otherSession(ada, "ses-ada-2")); err != nil {
			t.Fatalf("AcquireScreen while input is stuck: %v", err)
		}

		if waited := time.Since(start); waited > time.Minute {
			t.Errorf("the takeover waited %v", waited)
		}

		wantCode(t, "the input stuck in its write", <-stuck, port.CodeUnavailable)
		wantState(t, "HibernateComputer after the stuck input", r.hibernate(ada), to(port.StateHibernated))
	})
}

// TestWatchScreen_returnsSendError: a watcher whose client is gone stops
// with the error of its send, whether a size or a tile failed to go out.
func TestWatchScreen_returnsSendError(t *testing.T) {
	for name, fails := range map[string]func(port.ScreenView) bool{
		"resize": func(v port.ScreenView) bool { _, ok := v.(port.ScreenResize); return ok },
		"tile":   func(v port.ScreenView) bool { _, ok := v.(port.Tile); return ok },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				ada := r.person("ada")
				r.wake(ada)

				gone := errors.New("client gone")
				err := r.app.WatchScreen(t.Context(), ada, func(v port.ScreenView) error {
					if fails(v) {
						return gone
					}

					return nil
				})
				if !errors.Is(err, gone) {
					t.Errorf("WatchScreen whose send of a %s fails: %v, want %v", name, err, gone)
				}
			})
		})
	}
}

// TestWatchScreen_backlogStaysBounded: a watcher that falls behind keeps a
// bounded backlog, merging what waits, and still ends up showing the
// desktop.
func TestWatchScreen_backlogStaysBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)

		v := &viewer{}
		resume := make(chan struct{})
		var stalled atomic.Bool
		var tiles atomic.Int64
		r.watch(t.Context(), ada, func(view port.ScreenView) error {
			if stalled.Load() {
				<-resume
			}
			tiles.Add(1)

			return v.take(view)
		})
		synctest.Wait()

		stalled.Store(true)
		desktop := picture(64, 48, 1)
		for i := range 3 * 64 {
			desktop.Pix[desktop.PixOffset(i%64, i/64)] ^= 0xff
			if err := r.running(ada).SetDesktop(desktop); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}

		before := tiles.Load()
		close(resume)
		synctest.Wait()

		if sent := tiles.Load() - before; sent > 64+1 {
			t.Errorf("the stalled watcher sent %d tiles once it resumed, want at most %d", sent, 64+1)
		}
		v.wantShows(t, "after the backlog", desktop, 1)
		r.hibernate(ada)
	})
}

// TestScreenLease_holderRules: Invariant 4's lease. One session holds the
// screen at a time; another session's acquisition takes it over; a lease
// past its heartbeat expires; and every failure says which of these
// happened.
func TestScreenLease_holderRules(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		phone := r.person("ada")
		laptop := r.otherSession(phone, "ses-laptop")
		r.wake(phone)
		key := port.KeyInput{Keysym: 'a', Down: true}

		first := r.acquire(phone)
		time.Sleep(leaseTimeout / 2)
		renewed, err := r.app.RenewScreen(t.Context(), phone, first.ID)
		if err != nil || !renewed.ExpiresAt.After(first.ExpiresAt) {
			t.Errorf("RenewScreen: %+v, %v; want a later expiry than %v", renewed, err, first.ExpiresAt)
		}

		wantCode(t, "input under another session's lease", r.app.SendScreenInput(t.Context(), laptop, first.ID, key), port.CodeForbidden)

		second := r.acquire(laptop)
		wantCode(t, "input under a lease taken over", r.app.SendScreenInput(t.Context(), phone, first.ID, key), port.CodeForbidden)
		if err := r.app.ReleaseScreen(t.Context(), phone, first.ID); err != nil {
			t.Errorf("ReleaseScreen of the holder's own ended lease: %v", err)
		}

		time.Sleep(leaseTimeout + time.Second)
		_, err = r.app.RenewScreen(t.Context(), laptop, second.ID)
		wantCode(t, "RenewScreen of an expired lease", err, port.CodeExpired)

		third := r.acquire(phone)
		wantCode(t, "input under a lease that expired, then was taken over", r.app.SendScreenInput(t.Context(), laptop, second.ID, key), port.CodeExpired)
		wantCode(t, "release of another session's lease", r.app.ReleaseScreen(t.Context(), laptop, third.ID), port.CodeForbidden)
		wantCode(t, "input under a lease never granted", r.app.SendScreenInput(t.Context(), phone, "made-up", key), port.CodeForbidden)

		r.hibernate(phone)
		_, err = r.app.AcquireScreen(t.Context(), phone)
		wantCode(t, "AcquireScreen of a hibernated computer", err, port.CodeConflict)
		if err := r.app.ReleaseScreen(t.Context(), phone, third.ID); err != nil {
			t.Errorf("ReleaseScreen of a lease the hibernation ended: %v", err)
		}
	})
}

// TestScreenLease_logsHandoffs: each lease's start and end is logged, and
// the end of a person's lease that no other person takes over tells the
// agent to look again.
func TestScreenLease_logsHandoffs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		phone := r.person("ada")
		laptop := r.otherSession(phone, "ses-laptop")
		r.wake(phone)
		logged := len(storedEvents(t, r.repo))

		r.acquire(phone)
		second := r.acquire(laptop)
		if err := r.app.ReleaseScreen(t.Context(), laptop, second.ID); err != nil {
			t.Fatal(err)
		}
		r.acquire(phone)
		time.Sleep(leaseTimeout + time.Second)
		synctest.Wait()

		events := storedEvents(t, r.repo)[logged:]
		wantKinds(t, events,
			port.KindScreenLeaseAcquired,
			port.KindScreenLeaseReleased, port.KindScreenLeaseAcquired,
			port.KindScreenLeaseReleased, port.KindScreenHumanChanged,
			port.KindScreenLeaseAcquired,
			port.KindScreenLeaseReleased, port.KindScreenHumanChanged)

		reasons := []port.LeaseReleaseReason{port.ReleasedByTakeover, port.ReleasedByHolder, port.ReleasedOnExpiry}
		holders := []string{"session/ses-ada", "session/ses-laptop", "session/ses-ada"}
		i := 0
		for _, e := range events {
			if e.Kind != port.KindScreenLeaseReleased {
				continue
			}

			got := decode[port.ScreenLeaseReleased](t, []port.Event{e}, port.KindScreenLeaseReleased)
			if got.Reason != reasons[i] || got.Holder != holders[i] {
				t.Errorf("release %d: %+v, want %s of %s", i, got, reasons[i], holders[i])
			}
			i++
		}
	})
}

// TestSendScreenInput_typesText: text reaches the screen as key presses,
// each released, with Latin-1 characters as their own keysyms and others,
// Korean included, as Unicode keysyms.
func TestSendScreenInput_typesText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)
		lease := r.acquire(ada)

		r.input(ada, lease, port.TextInput{Text: "a\tÅ한\n"})
		synctest.Wait()

		var want []keyEvent
		for _, keysym := range []uint32{'a', 0xff09, 0xc5, 0x0100d55c, 0xff0d} {
			want = append(want, keyEvent{keysym, true}, keyEvent{keysym, false})
		}

		if got := keyEvents(r.running(ada).Inputs()); !slices.Equal(got, want) {
			t.Errorf("key events %v, want %v", got, want)
		}
	})
}

// TestWatchDialPreservesSessionEndCode: a watcher whose dial hangs on a
// screen server that never greets, while its session ends, stops as
// unauthenticated, the code that tells the client its session is over, not
// as unavailable.
func TestWatchDialPreservesSessionEndCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)

		r.screens.freeze()
		done := r.watch(t.Context(), ada, discard)
		synctest.Wait()

		if err := r.app.SignOut(r.t.Context(), ada); err != nil {
			t.Fatalf("SignOut: %v", err)
		}

		wantCode(t, "the watch whose dial the session end cut off", <-done, port.CodeUnauthenticated)
	})
}
