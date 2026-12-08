package app_test

import (
	"context"
	"encoding/json"
	"image"
	"slices"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

const (
	idleTimeout  = 10 * time.Minute
	leaseTimeout = 15 * time.Second
)

// rig is an App on memrepo and the fake computer host. Make it inside a
// synctest bubble: the timers, pipes and locks of all three must belong to
// it.
type rig struct {
	t    *testing.T
	app  *app.App
	repo *memrepo.Repo
	host *computer.Host
	// watchers runs the test's WatchScreen calls, which the shutdown at the
	// end of the test ends.
	watchers sync.WaitGroup
}

// newRig returns a rig whose app shuts down when the test ends, so that no
// computer, timer or connection outlives the bubble.
func newRig(t *testing.T) *rig {
	t.Helper()

	r := &rig{t: t, repo: memrepo.New(), host: computer.NewHost(picture(64, 48, 1), nil)}
	r.app = appOn(t, r.repo, app.Computers{
		Host:    r.host,
		Screens: rfbScreens{},
		Options: port.ComputerOptions{IdleTimeout: idleTimeout, LeaseTimeout: leaseTimeout},
	})
	t.Cleanup(func() {
		if err := r.app.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
		r.watchers.Wait()
	})

	return r
}

// person stores an account named id and returns a principal for one of its
// sessions.
func (r *rig) person(id string) port.Principal {
	r.t.Helper()

	acc := port.Account{ID: port.AccountID(id), Email: id + "@example.com", Name: id, Role: port.RoleMember, CreatedAt: time.Now()}
	err := r.repo.Tx(r.t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateAccount(ctx, acc, "$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHQ$c29tZWhhc2g")
	})
	if err != nil {
		r.t.Fatalf("CreateAccount %s: %v", id, err)
	}

	return port.Principal{Account: acc, SessionID: port.SessionID("ses-" + id)}
}

// otherSession is a second session of p's account.
func otherSession(p port.Principal, id string) port.Principal {
	p.SessionID = port.SessionID(id)

	return p
}

func (r *rig) wake(p port.Principal) port.ComputerStatus {
	r.t.Helper()

	s, err := r.app.WakeComputer(r.t.Context(), p)
	if err != nil {
		r.t.Fatalf("WakeComputer: %v", err)
	}

	return s
}

func (r *rig) hibernate(p port.Principal) port.ComputerStatus {
	r.t.Helper()

	s, err := r.app.HibernateComputer(r.t.Context(), p)
	if err != nil {
		r.t.Fatalf("HibernateComputer: %v", err)
	}

	return s
}

func (r *rig) running(p port.Principal) *computer.Computer {
	r.t.Helper()

	c, ok := r.host.Running(p.Account.ID)
	if !ok {
		r.t.Fatalf("no computer runs for %s", p.Account.ID)
	}

	return c
}

func (r *rig) record(owner port.AccountID) port.ComputerRecord {
	r.t.Helper()

	var rec port.ComputerRecord

	err := r.repo.Tx(r.t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, err = tx.Computer(ctx, owner)

		return err
	})
	if err != nil {
		r.t.Fatalf("Computer %s: %v", owner, err)
	}

	return rec
}

// changes returns the computer.state_changed payloads of owner's computer,
// in log order.
func (r *rig) changes(owner port.AccountID) []port.ComputerStateChanged {
	r.t.Helper()

	var out []port.ComputerStateChanged

	for _, e := range storedEvents(r.t, r.repo) {
		if e.Kind != port.KindComputerStateChanged || e.Stream != "computer/"+string(owner) {
			continue
		}

		var c port.ComputerStateChanged
		if err := json.Unmarshal(e.Payload, &c); err != nil {
			r.t.Fatalf("decode %s: %v", e.Payload, err)
		}

		out = append(out, c)
	}

	return out
}

// moves returns the from and to of each change, as "from>to".
func moves(changes []port.ComputerStateChanged) []string {
	out := make([]string, len(changes))
	for i, c := range changes {
		out[i] = string(c.From) + ">" + string(c.To)
	}

	return out
}

func wantMoves(t *testing.T, changes []port.ComputerStateChanged, want ...string) {
	t.Helper()

	if got := moves(changes); !slices.Equal(got, want) {
		t.Errorf("state changes %v, want %v", got, want)
	}
}

// wantState compares the state and detail of got with want's.
func wantState(t *testing.T, what string, got, want port.ComputerStatus) {
	t.Helper()

	if got.State != want.State || got.Detail != want.Detail {
		t.Errorf("%s: status %+v, want %s with detail %q", what, got, want.State, want.Detail)
	}
}

func to(state port.ComputerState) port.ComputerStatus { return port.ComputerStatus{State: state} }

func wantFailure(t *testing.T, what string, s port.ComputerStatus, cause port.FailureCause) {
	t.Helper()

	if s.State != port.StateFailed || s.Failure == nil || s.Failure.Cause != cause || s.Failure.Fix == "" {
		t.Errorf("%s: status %+v, want failed with cause %s and a fix", what, s, cause)
	}
}

// picture is a w by h image whose pixels differ by position and seed, so
// a misplaced or stale tile shows.
func picture(w, h int, seed byte) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			copy(img.Pix[img.PixOffset(x, y):], []byte{byte(x*7) + seed, byte(y*13) ^ seed, byte(x+y) * seed, 0xff})
		}
	}

	return img
}

// rfbScreens reaches a computer's screen with the RFB client of
// internal/out/rfb over DialGuest.
type rfbScreens struct{}

func (rfbScreens) DialScreen(ctx context.Context, guest port.GuestDialer, password string, onChange func(port.ScreenChange)) (port.Screen, error) {
	conn, err := guest.DialGuest(ctx, port.GuestScreenPort)
	if err != nil {
		return nil, err
	}

	client, err := rfb.Connect(ctx, conn, rfb.Config{Password: password, OnEvent: func(ev rfb.Event) {
		switch ev := ev.(type) {
		case rfb.Update:
			onChange(port.ScreenDirty{Rects: ev.Rects})
		case rfb.Resize:
			onChange(port.ScreenResize{Width: ev.Width, Height: ev.Height})
		}
	}})
	if err != nil {
		return nil, err
	}

	return rfbScreen{client}, nil
}

type rfbScreen struct{ *rfb.Client }

func (s rfbScreen) SetClipboard(text string) error { return s.ClientCutText(text) }
