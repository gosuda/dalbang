package app_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// restartSeeds is how many random restart histories the property draws.
const restartSeeds = 24

// TestSchedule_restartsFireEachTimeOnce is a property over random server
// lifetimes: a routine on "*/10 * * * *" in UTC runs once at every
// ten-minute mark while a server runs, never twice for one mark, and never
// while no server runs, however the stops and starts fall, an instant
// restart on a mark included. The oracle counts the marks with Unix
// arithmetic, apart from the scheduler and its cron parser.
func TestSchedule_restartsFireEachTimeOnce(t *testing.T) {
	for seed := range restartSeeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { restartHistory(t, rand.New(rand.NewPCG(uint64(seed), 1))) })
		})
	}
}

const mark = 10 * time.Minute

func restartHistory(t *testing.T, rng *rand.Rand) {
	repo := memrepo.New()
	m := model.New(port.ModelCapabilities{}, testModel)
	ag := app.Agent{Model: m, VaultIdentity: newVaultIdentity(t)}
	p := storedPerson(t, repo, "ada")

	start := func() *app.App {
		ag.Scheduler = newScheduler(t)
		a := appWith(t, repo, app.Computers{}, ag)
		if err := a.ResumeTasks(t.Context()); err != nil {
			t.Fatalf("ResumeTasks: %v", err)
		}

		if err := a.StartRoutines(t.Context()); err != nil {
			t.Fatalf("StartRoutines: %v", err)
		}

		return a
	}

	a := start()

	bot, err := a.CreateBot(t.Context(), p, port.BotSettings{Name: "Dal", Model: testModel})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	r, _, err := a.CreateRoutine(t.Context(), p, bot.ID, port.RoutineInput{Name: "Tick", Instructions: "Tick.", Triggers: []port.TriggerInput{
		{Spec: port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: "*/10 * * * *", TimeZone: "UTC"}},
	}})
	if err != nil {
		t.Fatalf("CreateRoutine: %v", err)
	}

	var ups [][2]time.Time

	for i := range 5 {
		up := time.Now()
		time.Sleep(lifetime(rng, up))
		ups = append(ups, [2]time.Time{up, time.Now()})

		if err := a.Shutdown(context.Background()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}

		if i < 4 {
			time.Sleep(time.Duration(rng.IntN(3)) * time.Duration(rng.Int64N(int64(30*time.Minute))))
			a = start()
		}
	}

	wantMarksOnce(t, runStarts(t, repo, r.ID), ups)
}

// TestSchedule_overlappingServersFireEachMarkOnce: two servers that run at
// once on one storage, as an old one does while a new one starts, plan the
// same marks; the trigger's cursor lets one fire each mark and the other
// fire nothing, not even a skip.
func TestSchedule_overlappingServersFireEachMarkOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := memrepo.New()
		ag := app.Agent{Model: model.New(port.ModelCapabilities{}, testModel), VaultIdentity: newVaultIdentity(t)}
		p := storedPerson(t, repo, "ada")

		var servers []*app.App

		for range 2 {
			ag.Scheduler = newScheduler(t)
			servers = append(servers, appWith(t, repo, app.Computers{}, ag))
		}

		bot, err := servers[0].CreateBot(t.Context(), p, port.BotSettings{Name: "Dal", Model: testModel})
		if err != nil {
			t.Fatalf("CreateBot: %v", err)
		}

		r, _, err := servers[0].CreateRoutine(t.Context(), p, bot.ID, port.RoutineInput{Name: "Tick", Instructions: "Tick.", Triggers: []port.TriggerInput{
			{Spec: port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: "*/10 * * * *", TimeZone: "UTC"}},
		}})
		if err != nil {
			t.Fatalf("CreateRoutine: %v", err)
		}

		for _, s := range servers {
			if err := s.StartRoutines(t.Context()); err != nil {
				t.Fatalf("StartRoutines: %v", err)
			}
		}

		time.Sleep(45 * time.Minute)
		synctest.Wait()

		for _, s := range servers {
			if err := s.Shutdown(context.Background()); err != nil {
				t.Fatalf("Shutdown: %v", err)
			}
		}

		if starts := runStarts(t, repo, r.ID); len(starts) != 4 {
			t.Errorf("the two servers made %d runs in 45 minutes, want one for each of the 4 marks: %v", len(starts), starts)
		}
	})
}

// lifetime draws how long a server runs from up: a random span of up to 90
// minutes, or one that ends exactly on a mark.
func lifetime(rng *rand.Rand, up time.Time) time.Duration {
	if rng.IntN(3) == 0 {
		next := up.Truncate(mark).Add(mark * time.Duration(1+rng.IntN(5)))

		return next.Sub(up)
	}

	return time.Duration(rng.Int64N(int64(90 * time.Minute)))
}

// wantMarksOnce checks starts, the times runs started, against the
// lifetimes ups: every start is a mark inside a lifetime, ends included, no
// mark starts twice, and every mark strictly inside a lifetime starts.
func wantMarksOnce(t *testing.T, starts []time.Time, ups [][2]time.Time) {
	t.Helper()

	seen := map[int64]bool{}

	for _, s := range starts {
		if s.Nanosecond() != 0 || s.Unix()%int64(mark/time.Second) != 0 || !inLifetime(s, ups) {
			t.Errorf("a run started at %v, off every mark or while no server ran", s)
		}

		if seen[s.Unix()] {
			t.Errorf("the mark %v started two runs", s)
		}

		seen[s.Unix()] = true
	}

	for _, w := range ups {
		wantMarksStarted(t, seen, w)
	}
}

// wantMarksStarted checks that every mark strictly inside the lifetime w
// is in seen.
func wantMarksStarted(t *testing.T, seen map[int64]bool, w [2]time.Time) {
	t.Helper()

	for m := w[0].Truncate(mark).Add(mark); m.Before(w[1]); m = m.Add(mark) {
		if m.After(w[0]) && !seen[m.Unix()] {
			t.Errorf("the mark %v inside the lifetime %v to %v started no run", m, w[0], w[1])
		}
	}
}

func inLifetime(s time.Time, ups [][2]time.Time) bool {
	for _, w := range ups {
		if !s.Before(w[0]) && !s.After(w[1]) {
			return true
		}
	}

	return false
}

func runStarts(t *testing.T, repo port.Repo, routine port.RoutineID) []time.Time {
	t.Helper()

	var runs []port.RoutineRun

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		runs, err = tx.RoutineRuns(ctx, routine, 1<<16)

		return err
	})
	if err != nil {
		t.Fatalf("RoutineRuns: %v", err)
	}

	starts := make([]time.Time, len(runs))
	for i, run := range runs {
		starts[i] = run.StartedAt
	}

	return starts
}

// storedPerson stores an account named id and returns its principal.
func storedPerson(t *testing.T, repo port.Repo, id string) port.Principal {
	t.Helper()

	acc := port.Account{ID: port.AccountID(id), Email: id + "@example.com", Name: id, Role: port.RoleMember, CreatedAt: time.Now()}

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateAccount(ctx, acc, "$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHQ$c29tZWhhc2g")
	})
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	return port.Principal{Account: acc, SessionID: port.SessionID("ses-" + id)}
}
