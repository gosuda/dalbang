package app_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sync/errgroup"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/port"
)

var errInjected = errors.New("injected fault")

// TestComputer_runsWhenTheVaultKeyIsLocked: a server whose vault identity
// no longer opens an account's key, as after vault.key was replaced, still
// runs that account's computer: it boots cold from its volumes, since its
// checkpoint cannot open, rather than failing for good.
func TestComputer_runsWhenTheVaultKeyIsLocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)
		r.hibernate(ada)

		replaced := appWith(t, r.store, app.Computers{
			Host: r.host, Screens: r.screens, Options: port.ComputerOptions{IdleTimeout: idleTimeout, LeaseTimeout: leaseTimeout},
		}, app.Agent{})
		t.Cleanup(func() { _ = replaced.Shutdown(context.Background()) })

		s, err := replaced.WakeComputer(t.Context(), ada)
		if err != nil || s.State != port.StateReady || s.Detail != port.DetailColdBootFallback {
			t.Fatalf("WakeComputer with a replaced vault identity = %+v, %v; want Ready by a cold boot", s, err)
		}

		if s, err := replaced.HibernateComputer(t.Context(), ada); err != nil || s.State != port.StateHibernated {
			t.Errorf("HibernateComputer with a replaced vault identity = %+v, %v; want it stopped", s, err)
		}

		if s, err := replaced.WakeComputer(t.Context(), ada); err != nil || s.State != port.StateReady {
			t.Errorf("the next WakeComputer = %+v, %v; want Ready", s, err)
		}
	})
}

// TestWakeComputer_firstWakeProvisionsAndBoots: an account's first wake
// passes through provisioning and boots cold, and a wake of a Ready
// computer changes nothing.
func TestWakeComputer_firstWakeProvisionsAndBoots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")

		if s, err := r.app.ComputerStatus(t.Context(), ada); err != nil || s.State != port.StateAbsent {
			t.Errorf("status before the first wake: %+v, %v; want absent", s, err)
		}

		woken := r.wake(ada)
		wantState(t, "first wake", woken, to(port.StateReady))

		first := r.running(ada)
		if again := r.wake(ada); again != woken || r.running(ada) != first {
			t.Errorf("a second wake gave %+v on another computer, want %+v on the same", again, woken)
		}

		changes := r.changes(ada.Account.ID)
		wantMoves(t, changes, "absent>provisioning", "provisioning>booting", "booting>ready")

		causes := []port.StateChangeCause{changes[0].Cause, changes[1].Cause, changes[2].Cause}
		if !slices.Equal(causes, []port.StateChangeCause{port.CauseRequested, port.CauseFinished, port.CauseFinished}) {
			t.Errorf("causes %v, want requested, finished, finished", causes)
		}

		if rec := r.record(ada.Account.ID); rec.Status.State != woken.State || !rec.Status.Since.Equal(woken.Since) {
			t.Errorf("stored %+v, want the status the wake returned, %+v", rec.Status, woken)
		}
	})
}

// TestHibernateComputer_wakeRestoresCheckpoint: hibernating saves the
// computer, its screen connection closed first since an open one fails the
// save, and the next wake restores that save and uses it up.
func TestHibernateComputer_wakeRestoresCheckpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)
		r.input(ada, r.acquire(ada), port.KeyInput{Keysym: 'a', Down: true})

		wantState(t, "hibernate", r.hibernate(ada), to(port.StateHibernated))
		saved := r.record(ada.Account.ID).Checkpoint
		if _, runs := r.host.Running(ada.Account.ID); runs || saved == "" || !slices.Equal(r.host.Checkpoints(), []port.CheckpointRef{saved}) {
			t.Fatalf("after hibernate: running %t, stored checkpoint %q, host checkpoints %v; want stopped with one checkpoint stored", runs, saved, r.host.Checkpoints())
		}

		wantState(t, "hibernate again", r.hibernate(ada), to(port.StateHibernated))
		wantState(t, "wake", r.wake(ada), to(port.StateReady))

		if from := r.running(ada).RestoredFrom(); from != saved {
			t.Errorf("the woken computer was restored from %q, want %q", from, saved)
		}
		if rec := r.record(ada.Account.ID); rec.Checkpoint != "" || len(r.host.Checkpoints()) != 0 {
			t.Errorf("after the restore: stored checkpoint %q, host checkpoints %v; want none", rec.Checkpoint, r.host.Checkpoints())
		}

		wantMoves(t, r.changes(ada.Account.ID)[3:], "ready>hibernated", "hibernated>booting", "booting>ready")
	})
}

// TestWakeComputer_recordNamesCheckpointWhileRestoring: while a restore
// runs, the Booting record still names the checkpoint, so a server that
// stops then leaves it on the Failed record for the recovery to delete.
func TestWakeComputer_recordNamesCheckpointWhileRestoring(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)
		r.hibernate(ada)
		saved := r.record(ada.Account.ID).Checkpoint
		r.host.DelayNext(computer.OpRestore, time.Minute)

		var wake errgroup.Group
		wake.Go(func() error { _, err := r.app.WakeComputer(t.Context(), ada); return err })
		time.Sleep(time.Second)
		synctest.Wait()

		if rec := r.record(ada.Account.ID); rec.Status.State != port.StateBooting || rec.Checkpoint != saved {
			t.Errorf("while restoring: %s naming checkpoint %q, want booting naming %q", rec.Status.State, rec.Checkpoint, saved)
		}
		if err := wake.Wait(); err != nil {
			t.Fatalf("WakeComputer: %v", err)
		}
		if rec := r.record(ada.Account.ID); rec.Status.State != port.StateReady || rec.Checkpoint != "" {
			t.Errorf("after the restore: %s naming checkpoint %q, want ready naming none", rec.Status.State, rec.Checkpoint)
		}
	})
}

// TestWakeComputer_bootsColdWithoutCheckpoint: a wake whose checkpoint is
// missing or does not restore boots cold from the volumes and says so.
func TestWakeComputer_bootsColdWithoutCheckpoint(t *testing.T) {
	for _, fault := range []computer.Op{computer.OpCheckpoint, computer.OpRestore} {
		t.Run(string(fault), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				ada := r.person("ada")
				r.wake(ada)
				r.host.FailNext(fault, errInjected)

				wantState(t, "hibernate", r.hibernate(ada), to(port.StateHibernated))
				wantState(t, "wake", r.wake(ada), port.ComputerStatus{State: port.StateReady, Detail: port.DetailColdBootFallback})

				if from := r.running(ada).RestoredFrom(); from != "" || len(r.host.Checkpoints()) != 0 {
					t.Errorf("woke restored from %q with host checkpoints %v, want a cold boot and none left", from, r.host.Checkpoints())
				}
			})
		})
	}
}

// TestWakeComputer_bootFailureNeedsRecovery: a computer that does not start
// is Failed with the operator's fix, a wake refuses it, and a recovery
// boots it.
func TestWakeComputer_bootFailureNeedsRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.host.FailNext(computer.OpBoot, errInjected)

		wantFailure(t, "wake whose boot fails", r.wake(ada), port.FailedBooting)

		for name, call := range map[string]func() error{
			"WakeComputer":      func() error { _, err := r.app.WakeComputer(t.Context(), ada); return err },
			"HibernateComputer": func() error { _, err := r.app.HibernateComputer(t.Context(), ada); return err },
			"ResetComputer":     func() error { _, err := r.app.ResetComputer(t.Context(), ada); return err },
		} {
			wantCode(t, name+" of a failed computer", call(), port.CodeConflict)
		}

		recovered, err := r.app.RecoverComputer(t.Context(), ada)
		if err != nil {
			t.Fatalf("RecoverComputer: %v", err)
		}
		wantState(t, "recover", recovered, to(port.StateReady))

		_, err = r.app.RecoverComputer(t.Context(), ada)
		wantCode(t, "RecoverComputer of a ready computer", err, port.CodeConflict)

		wantMoves(t, r.changes(ada.Account.ID), "absent>provisioning", "provisioning>booting", "booting>failed", "failed>booting", "booting>ready")
	})
}

// TestComputer_endsByItself: a Ready computer that ends by itself becomes
// Failed with the cause running, ending the lease of the person who held
// its screen.
func TestComputer_endsByItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)
		lease := r.acquire(ada)

		r.running(ada).Crash(errInjected)
		synctest.Wait()

		status, err := r.app.ComputerStatus(t.Context(), ada)
		if err != nil {
			t.Fatal(err)
		}
		wantFailure(t, "status after the crash", status, port.FailedRunning)

		events := storedEvents(t, r.repo)
		wantKinds(t, events[len(events)-2:], port.KindComputerStateChanged, port.KindScreenHumanChanged)

		_, err = r.app.RenewScreen(t.Context(), ada, lease.ID)
		wantCode(t, "RenewScreen once the computer failed", err, port.CodeConflict)
		if err := r.app.ReleaseScreen(t.Context(), ada, lease.ID); err != nil {
			t.Errorf("ReleaseScreen of the lease the failure ended: %v", err)
		}
	})
}

// TestResetComputer_bootsCold: a reset stops a Ready computer, or drops a
// Hibernated one's checkpoint, and boots it cold.
func TestResetComputer_bootsCold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)
		before := r.running(ada)

		reset, err := r.app.ResetComputer(t.Context(), ada)
		if err != nil {
			t.Fatal(err)
		}
		wantState(t, "reset of a ready computer", reset, to(port.StateReady))
		if after := r.running(ada); after == before || after.RestoredFrom() != "" {
			t.Errorf("the reset kept the computer or restored it")
		}

		r.hibernate(ada)
		if _, err := r.app.ResetComputer(t.Context(), ada); err != nil {
			t.Fatal(err)
		}
		if r.running(ada).RestoredFrom() != "" || len(r.host.Checkpoints()) != 0 {
			t.Errorf("reset of a hibernated computer restored it or left checkpoints %v", r.host.Checkpoints())
		}

		wantMoves(t, r.changes(ada.Account.ID)[3:],
			"ready>resetting", "resetting>booting", "booting>ready",
			"ready>hibernated", "hibernated>resetting", "resetting>booting", "booting>ready")
	})
}

// TestResetComputer_failureKeepsCheckpointForRecovery: a reset that cannot
// drop the checkpoint fails with the cause resetting, and the recovery
// drops it before it boots.
func TestResetComputer_failureKeepsCheckpointForRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)
		r.hibernate(ada)
		r.host.FailNext(computer.OpDiscard, errInjected)

		reset, err := r.app.ResetComputer(t.Context(), ada)
		if err != nil {
			t.Fatal(err)
		}
		wantFailure(t, "reset whose discard fails", reset, port.FailedResetting)

		if _, err := r.app.RecoverComputer(t.Context(), ada); err != nil {
			t.Fatal(err)
		}
		if r.running(ada).RestoredFrom() != "" || len(r.host.Checkpoints()) != 0 {
			t.Errorf("the recovery restored the computer or left checkpoints %v", r.host.Checkpoints())
		}
	})
}

// TestComputer_idleHibernates: a Ready computer hibernates once it has gone
// the idle timeout without a watcher, a lease or a use.
func TestComputer_idleHibernates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)

		time.Sleep(idleTimeout - time.Second)
		r.wake(ada)
		time.Sleep(idleTimeout - time.Second)
		synctest.Wait()
		r.wantStatus(ada, port.StateReady, "used a moment ago")

		time.Sleep(2 * time.Second)
		synctest.Wait()
		r.wantStatus(ada, port.StateHibernated, "idle for the timeout")
		if last := r.changes(ada.Account.ID); last[len(last)-1].Cause != port.CauseIdle {
			t.Errorf("cause of the idle hibernation = %s, want %s", last[len(last)-1].Cause, port.CauseIdle)
		}
	})
}

// TestComputer_idleOutYieldsToALateUse: a lease taken after the idle timer
// fired, while the idle-out still reads the record, keeps the computer Ready.
func TestComputer_idleOutYieldsToALateUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)

		time.Sleep(idleTimeout - time.Second)
		r.store.stallNext(2 * time.Second) // the idle-out's read of the record
		time.Sleep(1500 * time.Millisecond)

		lease := r.acquire(ada)

		time.Sleep(2 * time.Second)
		synctest.Wait()
		r.wantStatus(ada, port.StateReady, "leased while the idle-out ran")

		if _, err := r.app.RenewScreen(t.Context(), ada, lease.ID); err != nil {
			t.Errorf("RenewScreen of the lease the idle-out met: %v", err)
		}
	})
}

// TestComputer_idleOutThatFailsTriesAgain: an idle-out whose read of the
// record fails starts the idle timer again, so a computer nobody touches
// still hibernates.
func TestComputer_idleOutThatFailsTriesAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)

		time.Sleep(idleTimeout - time.Second)
		r.store.failNextRead(errInjected)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		r.wantStatus(ada, port.StateReady, "after an idle-out that failed")

		time.Sleep(idleTimeout)
		synctest.Wait()
		r.wantStatus(ada, port.StateHibernated, "idle for the timeout once more")
	})
}

// TestHibernateComputer_failedWriteKeepsTheSave: a hibernation whose final
// write fails has stopped the computer; the next wake stores the
// hibernation and restores the save instead of failing the computer.
func TestHibernateComputer_failedWriteKeepsTheSave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)

		r.store.failNextWrite(errInjected)

		if _, err := r.app.HibernateComputer(t.Context(), ada); err == nil {
			t.Fatal("HibernateComputer succeeded though its write failed")
		}

		wantState(t, "the wake after", r.wake(ada), to(port.StateReady))

		if r.running(ada).RestoredFrom() == "" {
			t.Errorf("the wake booted cold; want it to restore the save the failed write held")
		}

		wantMoves(t, r.changes(ada.Account.ID), "absent>provisioning", "provisioning>booting", "booting>ready", "ready>hibernated", "hibernated>booting", "booting>ready")
	})
}

// TestResetComputer_failedWriteLeavesItRunning: a reset whose first write
// fails ends nothing: the computer stays Ready and runs on.
func TestResetComputer_failedWriteLeavesItRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)

		r.store.failNextWrite(errInjected)

		if _, err := r.app.ResetComputer(t.Context(), ada); err == nil {
			t.Fatal("ResetComputer succeeded though its write failed")
		}

		r.wantStatus(ada, port.StateReady, "after a reset that could not be stored")
		r.running(ada)
		r.acquire(ada)
	})
}

// TestComputer_watcherAndLeaseKeepAwake: nobody's computer sleeps under a
// watcher or a lease holder, however long they stay; the idle clock starts
// when the last of them leaves.
func TestComputer_watcherAndLeaseKeepAwake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.wake(ada)

		ctx, stopWatching := context.WithCancel(t.Context())
		watching := r.watch(ctx, ada, discard)
		time.Sleep(3 * idleTimeout)
		synctest.Wait()
		r.wantStatus(ada, port.StateReady, "watched")
		stopWatching()
		<-watching

		lease := r.acquire(ada)
		for range 3 * idleTimeout / (leaseTimeout / 2) {
			time.Sleep(leaseTimeout / 2)
			if _, err := r.app.RenewScreen(t.Context(), ada, lease.ID); err != nil {
				t.Fatalf("RenewScreen: %v", err)
			}
		}
		synctest.Wait()
		r.wantStatus(ada, port.StateReady, "leased")

		if err := r.app.ReleaseScreen(t.Context(), ada, lease.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(idleTimeout + time.Second)
		synctest.Wait()
		r.wantStatus(ada, port.StateHibernated, "idle since the release")
	})
}

func (r *rig) wantStatus(p port.Principal, state port.ComputerState, when string) {
	r.t.Helper()

	s, err := r.app.ComputerStatus(r.t.Context(), p)
	if err != nil || s.State != state {
		r.t.Errorf("status when %s: %+v, %v; want %s", when, s, err, state)
	}
}

// TestShutdown_hibernatesReadyComputers: a graceful stop saves every Ready
// computer, leaves the others as they are, and refuses changes after it.
func TestShutdown_hibernatesReadyComputers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada, bob, cy := r.person("ada"), r.person("bob"), r.person("cy")
		r.wake(ada)
		r.wake(bob)
		r.wake(cy)
		r.hibernate(cy)

		if err := r.app.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}

		for _, p := range []port.Principal{ada, bob} {
			changes := r.changes(p.Account.ID)
			if last := changes[len(changes)-1]; last.To != port.StateHibernated || last.Cause != port.CauseShutdown {
				t.Errorf("last change of %s: %+v, want hibernated by shutdown", p.Account.ID, last)
			}
		}
		if n := len(r.changes(cy.Account.ID)); n != 4 {
			t.Errorf("the hibernated computer has %d state changes after shutdown, want 4", n)
		}

		_, err := r.app.WakeComputer(t.Context(), ada)
		wantCode(t, "WakeComputer after Shutdown", err, port.CodeUnavailable)
	})
}

// TestShutdown_racingWakes: wakes that race a shutdown either finish before
// it, and their computers hibernate, or are refused as unavailable; none
// leaves a computer running.
func TestShutdown_racingWakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)

		people := make([]port.Principal, 16)
		for i := range people {
			people[i] = r.person(fmt.Sprintf("p%d", i))
		}

		var calls errgroup.Group
		calls.SetLimit(len(people) + 1)

		calls.Go(func() error { return r.app.Shutdown(t.Context()) })
		for _, p := range people {
			calls.Go(func() error {
				s, err := r.app.WakeComputer(t.Context(), p)
				if code, _ := port.Classify(err); err != nil && code != port.CodeUnavailable || err == nil && s.State != port.StateReady {
					return fmt.Errorf("wake racing the shutdown: %+v, %w", s, err)
				}

				return nil
			})
		}

		if err := calls.Wait(); err != nil {
			t.Fatal(err)
		}

		for _, p := range people {
			if _, runs := r.host.Running(p.Account.ID); runs {
				t.Errorf("the computer of %s runs after the shutdown", p.Account.ID)
			}
		}
	})
}

// TestReconcileComputers_settlesWhatTheServerLeft: a starting server knows
// no computer of the last one still runs: a record left Ready or in a step
// becomes Failed, or Hibernated when it is Ready and names a checkpoint,
// and the others stay as they are.
func TestReconcileComputers_settlesWhatTheServerLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)

		type left struct {
			stored     port.ComputerStatus
			checkpoint port.CheckpointRef
			want       port.ComputerState
			cause      port.FailureCause
		}

		failed := port.ComputerStatus{State: port.StateFailed, Failure: &port.ComputerFailure{Cause: port.FailedBooting, Fix: "recover"}}
		cases := map[string]left{
			"provisioning": {stored: to(port.StateProvisioning), want: port.StateFailed, cause: port.FailedProvisioning},
			"booting":      {stored: to(port.StateBooting), want: port.StateFailed, cause: port.FailedBooting},
			"resetting":    {stored: to(port.StateResetting), checkpoint: "saved", want: port.StateFailed, cause: port.FailedResetting},
			"ready":        {stored: to(port.StateReady), want: port.StateFailed, cause: port.FailedRunning},
			"readysaved":   {stored: to(port.StateReady), checkpoint: "saved", want: port.StateHibernated},
			"hibernated":   {stored: to(port.StateHibernated), checkpoint: "saved", want: port.StateHibernated},
			"failed":       {stored: failed, want: port.StateFailed, cause: port.FailedBooting},
		}

		for name, c := range cases {
			p := r.person(name)
			c.stored.Since = time.Now()
			err := r.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
				return tx.PutComputer(ctx, port.ComputerRecord{Owner: p.Account.ID, Status: c.stored, Checkpoint: c.checkpoint})
			})
			if err != nil {
				t.Fatal(err)
			}
		}

		if err := r.app.ReconcileComputers(t.Context()); err != nil {
			t.Fatalf("ReconcileComputers: %v", err)
		}

		for name, c := range cases {
			rec := r.record(port.AccountID(name))
			if c.want == port.StateFailed {
				wantFailure(t, name, rec.Status, c.cause)
			} else {
				wantState(t, name, rec.Status, to(c.want))
			}
			if rec.Checkpoint != c.checkpoint {
				t.Errorf("%s: checkpoint %q after reconciling, want %q", name, rec.Checkpoint, c.checkpoint)
			}
		}

		recovered, err := r.app.RecoverComputer(t.Context(), r.principalOf("provisioning"))
		if err != nil {
			t.Fatal(err)
		}
		wantState(t, "recovery of a failed provisioning", recovered, to(port.StateReady))
		wantMoves(t, r.changes("provisioning"), "provisioning>failed", "failed>provisioning", "provisioning>booting", "booting>ready")
	})
}

func (r *rig) principalOf(id string) port.Principal {
	r.t.Helper()

	var acc port.Account

	err := r.repo.Tx(r.t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		acc, err = tx.Account(ctx, port.AccountID(id))

		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}

	return port.Principal{Account: acc, SessionID: port.SessionID("ses-" + id)}
}

// TestWakeComputer_concurrentWakesStartOneComputer: wakes that race end as
// if run one at a time: one computer starts, and every wake sees it Ready.
func TestWakeComputer_concurrentWakesStartOneComputer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.host.DelayNext(computer.OpBoot, time.Minute)

		statuses := make([]port.ComputerStatus, 8)
		sessions := make([]port.Principal, len(statuses))
		for i := range sessions {
			sessions[i] = r.otherSession(ada, fmt.Sprintf("ses-%d", i))
		}

		var wakes errgroup.Group
		wakes.SetLimit(len(statuses))

		for i := range statuses {
			wakes.Go(func() error {
				var err error

				statuses[i], err = r.app.WakeComputer(t.Context(), sessions[i])

				return err
			})
		}

		if err := wakes.Wait(); err != nil {
			t.Fatalf("WakeComputer: %v", err)
		}

		for i, s := range statuses {
			wantState(t, "racing wake", s, to(port.StateReady))
			if s != statuses[0] {
				t.Errorf("wake %d returned %+v, wake 0 %+v", i, s, statuses[0])
			}
		}
		if n := r.host.Refused(); n != 0 {
			t.Errorf("the host refused %d second computers", n)
		}
		wantMoves(t, r.changes(ada.Account.ID), "absent>provisioning", "provisioning>booting", "booting>ready")
	})
}

// TestWakeComputer_runsOnPastItsContext: a caller that stops waiting does
// not stop the boot, which would strand the computer halfway.
func TestWakeComputer_runsOnPastItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")
		r.host.DelayNext(computer.OpBoot, time.Minute)

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		if _, err := r.app.WakeComputer(ctx, ada); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("WakeComputer past its deadline: %v, want %v", err, context.DeadlineExceeded)
		}

		time.Sleep(time.Minute)
		synctest.Wait()
		r.wantStatus(ada, port.StateReady, "the boot finished after its caller left")
	})
}

// TestApp_withoutComputers: on a server without a computer backend every
// computer use case fails with ErrNoComputerBackend, whose message tells the
// client why and what the operator does about it, where a status of Absent or
// a conflict would send the client to wake a computer that cannot exist.
func TestApp_withoutComputers(t *testing.T) {
	a, _ := newApp(t)
	p := port.Principal{Account: port.Account{ID: "ada"}, SessionID: "ses-ada"}
	ctx := t.Context()

	status := func(use func(context.Context, port.Principal) (port.ComputerStatus, error)) func() error {
		return func() error {
			_, err := use(ctx, p)

			return err
		}
	}
	useCases := map[string]func() error{
		"ComputerStatus":    status(a.ComputerStatus),
		"WakeComputer":      status(a.WakeComputer),
		"HibernateComputer": status(a.HibernateComputer),
		"ResetComputer":     status(a.ResetComputer),
		"RecoverComputer":   status(a.RecoverComputer),
		"AcquireScreen": func() error {
			_, err := a.AcquireScreen(ctx, p)

			return err
		},
		"RenewScreen": func() error {
			_, err := a.RenewScreen(ctx, p, "lease")

			return err
		},
		"ReleaseScreen": func() error { return a.ReleaseScreen(ctx, p, "lease") },
		"SendScreenInput": func() error {
			return a.SendScreenInput(ctx, p, "lease", port.KeyInput{Keysym: 'a', Down: true})
		},
		"WatchScreen": func() error {
			return a.WatchScreen(ctx, p, func(port.ScreenView) error { return nil })
		},
	}

	for name, call := range useCases {
		err := call()
		code, message := port.Classify(err)

		if !errors.Is(err, port.ErrNoComputerBackend) || code != port.CodeUnavailable || message != port.ErrNoComputerBackend.Error() {
			t.Errorf("%s: error %v (code %q, message %q), want %v", name, err, code, message, port.ErrNoComputerBackend)
		}
	}
}

// TestComputer_screenPasswordFreshAndUnlogged: each boot and restore gets
// its own screen password, which no event or stored record holds.
func TestComputer_screenPasswordFreshAndUnlogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")

		var passwords []string
		next := func() { passwords = append(passwords, r.running(ada).Spec().ScreenPassword) }

		r.wake(ada)
		next()
		r.hibernate(ada)
		r.wake(ada)
		next()
		if _, err := r.app.ResetComputer(t.Context(), ada); err != nil {
			t.Fatal(err)
		}
		next()

		if distinct := slices.Compact(slices.Sorted(slices.Values(passwords))); len(distinct) != len(passwords) {
			t.Errorf("screen passwords %q repeat", passwords)
		}

		wantNoSecrets(t, storedEvents(t, r.repo), passwords)

		stored := fmt.Sprintf("%+v", r.record(ada.Account.ID))
		for _, password := range passwords {
			if strings.Contains(stored, password) {
				t.Errorf("the stored record %s holds a screen password", stored)
			}
		}
	})
}
