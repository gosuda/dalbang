package app_test

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sync/errgroup"

	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/port"
)

const runs = 40

// seeds runs check once per seed, each in its own bubble, and names the
// seed of a failing run so it can be run again alone.
func seeds(t *testing.T, check func(t *testing.T, rng *rand.Rand)) {
	for seed := range uint64(runs) {
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				check(t, rand.New(rand.NewPCG(seed, 0xda1ba)))
			})
		})
	}
}

// TestComputerLifecycle_randomRuns: Invariant 4 under random use cases and
// faults, two accounts at once. The oracle is port.CheckTransition and the
// log: every logged move is one CheckTransition allows, each account's moves
// chain from Absent to its stored status, a computer runs exactly while its
// account's status is Ready, the host never sees a second computer for an
// account, and a checkpoint stored for a wake is one the host holds. A
// Failed record may name one a restore used up, which its recovery deletes.
func TestComputerLifecycle_randomRuns(t *testing.T) {
	seeds(t, func(t *testing.T, rng *rand.Rand) {
		r := newRig(t)
		owners := []port.Principal{r.person("ada"), r.person("bob")}

		for range 40 {
			p := owners[rng.IntN(len(owners))]
			for _, err := range r.randomLifecycleStep(rng, p) {
				if code, _ := port.Classify(err); err != nil && code != port.CodeConflict {
					t.Fatalf("a use case failed with %v (code %s), want success or a conflict", err, code)
				}
			}

			synctest.Wait()
			for _, o := range owners {
				r.checkLifecycle(o.Account.ID)
			}
		}
	})
}

var faults = []computer.Op{computer.OpBoot, computer.OpRestore, computer.OpCheckpoint, computer.OpStop, computer.OpDiscard}

type useCase = func(context.Context, port.Principal) (port.ComputerStatus, error)

// randomLifecycleStep does one random thing to p's computer and returns the
// errors of the use cases it called.
func (r *rig) randomLifecycleStep(rng *rand.Rand, p port.Principal) []error {
	uses := []useCase{r.app.WakeComputer, r.app.WakeComputer, r.app.HibernateComputer, r.app.ResetComputer, r.app.RecoverComputer}
	n := rng.IntN(len(uses) + 4)

	switch {
	case n < len(uses):
		return r.concurrently(p, uses[n])
	case n == len(uses):
		r.host.FailNext(faults[rng.IntN(len(faults))], errInjected)
	case n == len(uses)+1:
		if c, ok := r.host.Running(p.Account.ID); ok {
			c.Crash(errInjected)
		}
	case n == len(uses)+2:
		time.Sleep(idleTimeout + time.Second)
	default:
		return r.concurrently(p, r.app.WakeComputer, r.app.HibernateComputer, r.app.ResetComputer)
	}

	return nil
}

// concurrently calls each use case for p at once and returns their errors.
func (r *rig) concurrently(p port.Principal, uses ...useCase) []error {
	errs := make([]error, len(uses))

	var calls errgroup.Group
	calls.SetLimit(len(uses))

	for i, uc := range uses {
		calls.Go(func() error {
			_, errs[i] = uc(r.t.Context(), p)

			return nil
		})
	}

	_ = calls.Wait()

	return errs
}

func (r *rig) checkLifecycle(owner port.AccountID) {
	r.t.Helper()

	from := r.checkChain(owner)

	status, err := r.app.ComputerStatus(r.t.Context(), port.Principal{Account: port.Account{ID: owner}})
	if err != nil || status.State != from {
		r.t.Fatalf("%s: status %+v (%v), want the last logged state %s", owner, status, err, from)
	}

	_, runs := r.host.Running(owner)
	if runs != (from == port.StateReady) || r.host.Refused() != 0 {
		r.t.Fatalf("%s: a computer runs %t while %s; the host refused %d second computers", owner, runs, from, r.host.Refused())
	}

	if from != port.StateAbsent && from != port.StateFailed {
		if ref := r.record(owner).Checkpoint; ref != "" && !slices.Contains(r.host.Checkpoints(), ref) {
			r.t.Fatalf("%s: the stored checkpoint %s is not on the host, which holds %v", owner, ref, r.host.Checkpoints())
		}
	}
}

// checkChain checks that every logged move of owner's computer is one
// CheckTransition allows and starts where the one before ended, from
// Absent, and returns where the last one ended.
func (r *rig) checkChain(owner port.AccountID) port.ComputerState {
	r.t.Helper()

	from := port.StateAbsent

	for i, c := range r.changes(owner) {
		status := port.ComputerStatus{State: c.To, Detail: c.Detail, Failure: c.Failure}
		if c.From != from || port.CheckTransition(c.From, status) != nil {
			r.t.Fatalf("%s: change %d, %s>%s, does not follow %s or is refused: %v", owner, i, c.From, c.To, from, port.CheckTransition(c.From, status))
		}

		from = c.To
	}

	return from
}

// leaseModel is the screen lease as port.LiveView describes it, written
// apart from the app: the current lease, and how each ended one ended.
type leaseModel struct {
	current port.LeaseID
	holder  port.SessionID
	expires time.Time
	ended   map[port.LeaseID]endedAs
}

type endedAs struct {
	holder  port.SessionID
	expired bool
}

// end ends the current lease and reports whether there was one.
func (m *leaseModel) end(expired bool) bool {
	if m.current == "" {
		return false
	}

	m.ended[m.current] = endedAs{m.holder, expired}
	m.current = ""

	return true
}

func (m *leaseModel) expireDue() bool {
	return m.current != "" && !time.Now().Before(m.expires) && m.end(true)
}

// code is what a use of lease id by session should fail with, "" for none.
func (m *leaseModel) code(session port.SessionID, id port.LeaseID) port.Code {
	if m.current != "" && id == m.current {
		if m.holder != session {
			return port.CodeForbidden
		}

		return ""
	}

	e, ok := m.ended[id]

	switch {
	case !ok || e.holder != session:
		return port.CodeForbidden
	case e.expired:
		return port.CodeExpired
	default:
		return port.CodeForbidden
	}
}

// release is what a release of lease id by session should fail with, and
// whether it ends the current lease. A session's own ended lease releases
// again without failing.
func (m *leaseModel) release(session port.SessionID, id port.LeaseID) (port.Code, bool) {
	if m.current != "" && id == m.current && m.holder == session {
		return "", m.end(false)
	}

	if e, ok := m.ended[id]; ok && e.holder == session {
		return "", false
	}

	return port.CodeForbidden, false
}

// TestScreenLease_nothingHeldAfterAnyHandoff: Invariant 4's lease under
// random handoffs among three sessions, with random keys, buttons, text,
// heartbeats, silences and hibernations. Each use fails exactly as the lease
// model says, and whenever a lease ends, by takeover, release, expiry or the
// computer leaving Ready, replaying the RFB messages the screen received
// leaves no key and no button down.
func TestScreenLease_nothingHeldAfterAnyHandoff(t *testing.T) {
	seeds(t, func(t *testing.T, rng *rand.Rand) {
		r := newRig(t)
		owner := r.person("ada")
		sessions := []port.Principal{owner, r.otherSession(owner, "ses-b"), r.otherSession(owner, "ses-c")}
		r.wake(owner)

		model := &leaseModel{ended: map[port.LeaseID]endedAs{}}
		latest := map[port.SessionID]port.LeaseID{}

		for range 60 {
			p := sessions[rng.IntN(len(sessions))]
			if r.randomLeaseStep(rng, p, model, latest) {
				synctest.Wait()
				r.wantNothingHeld(r.running(owner), "after a lease ended")
			}
		}

		comp := r.running(owner)
		r.hibernate(owner)
		r.wantNothingHeld(comp, "after the computer hibernated")
	})
}

// randomLeaseStep does one random thing with p's latest lease, checks the
// app's answer against the model, and reports whether a lease ended.
func (r *rig) randomLeaseStep(rng *rand.Rand, p port.Principal, model *leaseModel, latest map[port.SessionID]port.LeaseID) bool {
	ctx := r.t.Context()
	id := latest[p.SessionID]

	switch rng.IntN(9) {
	case 0:
		ended := model.expireDue()
		l := r.acquire(p)
		ended = model.end(false) || ended
		model.current, model.holder, model.expires = l.ID, p.SessionID, l.ExpiresAt
		latest[p.SessionID] = l.ID

		return ended
	case 1:
		ended := model.expireDue()
		want := model.code(p.SessionID, id)
		l, err := r.app.RenewScreen(ctx, p, id)
		r.wantLeaseCode("RenewScreen", err, want)
		if want == "" {
			model.expires = l.ExpiresAt
		}

		return ended
	case 2:
		expired := model.expireDue()
		want, released := model.release(p.SessionID, id)
		r.wantLeaseCode("ReleaseScreen", r.app.ReleaseScreen(ctx, p, id), want)

		return expired || released
	case 3:
		time.Sleep(time.Duration(rng.IntN(int(2*leaseTimeout/time.Second))) * time.Second)

		return model.expireDue()
	case 4:
		comp := r.running(p)
		r.hibernate(p)
		model.expireDue()
		model.end(false)
		r.wantNothingHeld(comp, "after the computer hibernated")
		r.wake(p)

		return false
	default:
		ended := model.expireDue()
		r.wantLeaseCode("SendScreenInput", r.app.SendScreenInput(ctx, p, id, randomInput(rng)), model.code(p.SessionID, id))

		return ended
	}
}

func (r *rig) wantLeaseCode(what string, err error, want port.Code) {
	r.t.Helper()

	if code, _ := port.Classify(err); (err == nil) != (want == "") || (err != nil && code != want) {
		r.t.Fatalf("%s: error %v, want code %q", what, err, want)
	}
}

var keysyms = []uint32{0xffe1, 0xffe3, 'a', 'z'}

func randomInput(rng *rand.Rand) port.ScreenInput {
	switch rng.IntN(3) {
	case 0:
		return port.KeyInput{Keysym: keysyms[rng.IntN(len(keysyms))], Down: rng.IntN(2) == 0}
	case 1:
		return port.PointerInput{Buttons: uint8(rng.IntN(32)), X: rng.IntN(64), Y: rng.IntN(48)}
	default:
		return port.TextInput{Text: "a한"}
	}
}

// wantNothingHeld replays every input message comp's screen received, as
// the X server applies them, and fails the test when a key or button is
// left down.
func (r *rig) wantNothingHeld(comp *computer.Computer, when string) {
	r.t.Helper()

	keys := map[uint32]bool{}
	var buttons uint8

	for _, msg := range comp.Inputs() {
		switch msg[0] {
		case 4:
			keys[binary.BigEndian.Uint32(msg[4:8])] = msg[1] == 1
		case 5:
			buttons = msg[1]
		}
	}

	var down []uint32
	for keysym, isDown := range keys {
		if isDown {
			down = append(down, keysym)
		}
	}

	if len(down) > 0 || buttons != 0 {
		r.t.Fatalf("%s: keys %#x and buttons %05b are still down", when, down, buttons)
	}
}

// keyEvent is one RFB KeyEvent (RFC 6143 section 7.5.4).
type keyEvent struct {
	keysym uint32
	down   bool
}

func keyEvents(msgs [][]byte) []keyEvent {
	var out []keyEvent

	for _, msg := range msgs {
		if msg[0] == 4 {
			out = append(out, keyEvent{binary.BigEndian.Uint32(msg[4:8]), msg[1] == 1})
		}
	}

	return out
}
