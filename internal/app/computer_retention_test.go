package app_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

const day = 24 * time.Hour

// storeTask stores rec, a task of bot "bot-ada" started from its chat.
func storeTask(t *testing.T, repo port.Repo, rec port.TaskRecord) {
	t.Helper()

	rec.Bot, rec.Origin = "bot-ada", port.OriginChat

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateTask(ctx, rec)
	})
	if err != nil {
		t.Fatalf("CreateTask %s: %v", rec.ID, err)
	}
}

func endTask(t *testing.T, repo port.Repo, id port.TaskID) {
	t.Helper()

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.SetTaskStatus(ctx, id, port.TaskStatus{State: port.TaskDone})
	})
	if err != nil {
		t.Fatalf("SetTaskStatus %s: %v", id, err)
	}
}

func storeBot(t *testing.T, repo port.Repo, id port.BotID, owner port.AccountID) {
	t.Helper()

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateBot(ctx, port.Bot{ID: id, Owner: owner, Name: "Dal", Model: testModel, Status: port.BotActive, CreatedAt: time.Now()})
	})
	if err != nil {
		t.Fatalf("CreateBot %s: %v", id, err)
	}
}

// TestComputerRetention_destroysOnlyAfterThePeriodWithNoOpenTask:
// Invariant 6 of the lane. A team's ComputersDays destroys a member's
// computer, its volumes and its checkpoint once that many days have passed
// with no task started and no change of the computer, and never while a
// task is open; the team's audit log names it. A computer of an account in
// no team, or in a team that keeps computers, stays. A wake afterwards
// provisions a new computer.
func TestComputerRetention_destroysOnlyAfterThePeriodWithNoOpenTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada, bo, cy := r.person("ada"), r.person("bo"), r.person("cy")

		swept := port.DefaultTeamPolicy
		swept.Retention.ComputersDays = 30
		joinTeam(t, r.repo, ada.Account.ID, swept)
		keepTeam(t, r.repo, cy.Account.ID)

		storeBot(t, r.repo, "bot-ada", ada.Account.ID)
		storeTask(t, r.repo, port.TaskRecord{ID: "task-done", Status: port.TaskStatus{State: port.TaskDone}, CreatedAt: time.Now()})

		for _, p := range []port.Principal{ada, bo, cy} {
			r.wake(p)
			r.hibernate(p)
		}

		checkpoint := r.record(ada.Account.ID).Checkpoint

		r.app.StartComputerRetention(t.Context())

		// A task left open from the start: the last task start is old, but
		// the task still runs.
		time.Sleep(10 * day)
		storeTask(t, r.repo, port.TaskRecord{ID: "task-open", Status: port.TaskStatus{State: port.TaskWorking}, CreatedAt: time.Now().Add(-10 * day)})

		time.Sleep(21*day + time.Hour)
		synctest.Wait()
		r.wantStatus(ada, port.StateHibernated, "31 days on, with a task open")

		endTask(t, r.repo, "task-open")
		time.Sleep(day)
		synctest.Wait()

		r.wantStatus(bo, port.StateHibernated, "outside a team")
		r.wantStatus(cy, port.StateHibernated, "in a team that keeps computers")
		r.wantDestroyedByRetention(ada, checkpoint)

		if !r.host.HasVolumes(bo.Account.ID) {
			t.Error("the destroy deleted the volumes of a computer outside the team")
		}

		if got := r.wake(ada); got.State != port.StateReady || r.running(ada).RestoredFrom() != "" {
			t.Errorf("a wake of the destroyed computer = %+v, want a new computer, booted cold", got)
		}
	})
}

// wantDestroyedByRetention fails the test unless p's computer is
// destroyed, with its volumes and its checkpoint, and the team's audit log
// and the computer's stream name the retention.
func (r *rig) wantDestroyedByRetention(p port.Principal, checkpoint port.CheckpointRef) {
	r.t.Helper()

	r.wantStatus(p, port.StateDestroyed, "a day after the open task ended")

	if r.host.HasVolumes(p.Account.ID) {
		r.t.Error("the destroyed computer's volumes are still there")
	}

	if slices.Contains(r.host.Checkpoints(), checkpoint) {
		r.t.Error("the destroyed computer's checkpoint is still stored")
	}

	sweeps := payloads[port.RetentionSwept](r, port.KindRetentionSwept)
	if len(sweeps) != 1 || !slices.Equal(sweeps[0].Computers, []port.AccountID{p.Account.ID}) {
		r.t.Errorf("retention.swept = %+v, want one naming the computer", sweeps)
	}

	changes := r.changes(p.Account.ID)
	if last := changes[len(changes)-1]; last.To != port.StateDestroyed || last.Cause != port.CauseRetention {
		r.t.Errorf("the last change of the computer is %+v, want destroyed by retention", last)
	}
}

// keepTeam stores team "team-2", which keeps computers, owned by owner.
func keepTeam(t *testing.T, repo port.Repo, owner port.AccountID) {
	t.Helper()

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateTeam(ctx, port.Team{ID: "team-2", Name: "Keepers", Policy: port.DefaultTeamPolicy, CreatedAt: time.Now()}, owner)
	})
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
}

// TestComputerRetention_countsFromTheLatestUse: a task started within the
// period, or a change of the computer, such as a wake through the live view,
// keeps the computer for another full period.
func TestComputerRetention_countsFromTheLatestUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada := r.person("ada")

		swept := port.DefaultTeamPolicy
		swept.Retention.ComputersDays = 30
		joinTeam(t, r.repo, ada.Account.ID, swept)
		storeBot(t, r.repo, "bot-ada", ada.Account.ID)

		r.wake(ada)
		r.hibernate(ada)
		r.app.StartComputerRetention(t.Context())

		time.Sleep(20 * day)
		storeTask(t, r.repo, port.TaskRecord{ID: "task-1", Status: port.TaskStatus{State: port.TaskDone}, CreatedAt: time.Now()})

		time.Sleep(29 * day)
		synctest.Wait()
		r.wantStatus(ada, port.StateHibernated, "29 days after the last task")

		r.wake(ada)
		r.hibernate(ada)

		time.Sleep(29 * day)
		synctest.Wait()
		r.wantStatus(ada, port.StateHibernated, "29 days after the last wake")

		time.Sleep(2 * day)
		synctest.Wait()
		r.wantStatus(ada, port.StateDestroyed, "31 days after the last wake")
	})
}

// TestComputerRetention_keepsAComputerInUse: a Ready computer is in use,
// as one a person watches for good is, however old its last task: the pass
// never destroys it under them.
func TestComputerRetention_keepsAComputerInUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &rig{t: t, repo: memrepo.New(), host: computer.NewHost(picture(64, 48, 1), nil), screens: &freezingScreens{frozen: make(chan struct{})}}
		r.store = &flakyRepo{Repo: r.repo}
		// An idle timeout past the period stands for a person who keeps
		// the computer in use all along.
		r.app = appWith(t, r.store, app.Computers{
			Host:    r.host,
			Screens: r.screens,
			Options: port.ComputerOptions{IdleTimeout: 60 * day, LeaseTimeout: leaseTimeout},
		}, app.Agent{})
		t.Cleanup(func() { _ = r.app.Shutdown(context.Background()) })

		ada := r.person("ada")

		swept := port.DefaultTeamPolicy
		swept.Retention.ComputersDays = 30
		joinTeam(t, r.repo, ada.Account.ID, swept)

		r.wake(ada)
		r.app.StartComputerRetention(t.Context())

		time.Sleep(31 * day)
		synctest.Wait()

		r.wantStatus(ada, port.StateReady, "in use for 31 days")
	})
}
