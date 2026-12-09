package porttest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// routineChecks are the contracts of the stores routines, their triggers
// and their runs live in.
var routineChecks = []check{
	{"RoutineRoundTrip", checkRoutineRoundTrip},
	{"RoutineRefusesInvalid", checkRoutineRefusesInvalid},
	{"RoutineConflictStoresNothing", checkRoutineConflictStoresNothing},
	{"RoutinesInOrder", checkRoutinesInOrder},
	{"RoutineUpdateReplacesTriggers", checkRoutineUpdateReplacesTriggers},
	{"TriggerCursorKept", checkTriggerCursorKept},
	{"RoutineRunFirstEndWins", checkRoutineRunFirstEndWins},
	{"RoutineRunRefusesInvalid", checkRoutineRunRefusesInvalid},
	{"RoutineRunsNewestFirst", checkRoutineRunsNewestFirst},
	{"RunLedgerCountsWindow", checkRunLedgerCountsWindow},
	{"RaceToStartRoutineRun", checkRaceToStartRoutineRun},
	{"RaceToTakeLastRunOfHour", checkRaceToTakeLastRunOfHour},
}

// keyHash returns a fresh webhook key hash.
func keyHash() port.TokenHash { return newHash() }

func scheduleTrigger(id port.TriggerID) port.Trigger {
	return port.Trigger{ID: id, Spec: port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: "0 9 * * 1-5", TimeZone: "Asia/Seoul"}}
}

func webhookTrigger(id port.TriggerID, h port.TokenHash) port.Trigger {
	return port.Trigger{ID: id, Spec: port.WebhookTrigger{KeyHash: h}}
}

// newRoutine returns a routine of bot with one trigger of every kind, the
// webhook's key hash fresh.
func newRoutine(id port.RoutineID, bot port.BotID, at time.Time) port.Routine {
	return port.Routine{
		ID:           id,
		Bot:          bot,
		Name:         "Morning brief " + string(id),
		Instructions: "Summarize what changed overnight.",
		Triggers: []port.Trigger{
			scheduleTrigger(port.TriggerID(id + "-schedule")),
			webhookTrigger(port.TriggerID(id+"-webhook"), keyHash()),
			{ID: port.TriggerID(id + "-page"), Spec: port.PageWatchTrigger{
				URL: "https://status.example.com/", Every: time.Hour, Change: port.ChangeAppears, Text: "outage",
			}, Cursor: port.TriggerCursor{Value: "sha256-0", CheckedAt: at}},
			{ID: port.TriggerID(id + "-email"), Spec: port.EmailTrigger{
				Mailbox: "item-mail", Host: "imap.example.com", Port: 993, Folder: "INBOX", From: "@example.com",
			}},
		},
		CreatedAt: at,
		UpdatedAt: at,
	}
}

func createRoutine(r port.Routine) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateRoutine(ctx, r) }
}

func updateRoutine(r port.Routine) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateRoutine(ctx, r) }
}

func routineOf(id port.RoutineID) func(ctx context.Context, tx port.RepoTx) (port.Routine, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.Routine, error) { return tx.Routine(ctx, id) }
}

func routinesOf(bot port.BotID) func(ctx context.Context, tx port.RepoTx) ([]port.Routine, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.Routine, error) { return tx.Routines(ctx, bot) }
}

// webhookMatch is what a webhook key hash finds.
type webhookMatch struct {
	routine port.RoutineID
	trigger port.TriggerID
}

func webhookOf(h port.TokenHash) func(ctx context.Context, tx port.RepoTx) (webhookMatch, error) {
	return func(ctx context.Context, tx port.RepoTx) (webhookMatch, error) {
		r, trig, err := tx.RoutineByWebhookKey(ctx, h)

		return webhookMatch{r.ID, trig}, err
	}
}

func webhookHash(r port.Routine) port.TokenHash {
	for _, trig := range r.Triggers {
		if w, ok := trig.Spec.(port.WebhookTrigger); ok {
			return w.KeyHash
		}
	}

	return port.TokenHash{}
}

// addRoutine stores a routine of a new bot and returns it.
func addRoutine(t *testing.T, repo port.Repo) port.Routine {
	t.Helper()

	r := newRoutine("rtn-1", addBot(t, repo).ID, created)
	commit(t, repo, createRoutine(r))

	return r
}

// checkRoutineRoundTrip: a routine comes back with every trigger, spec,
// key hash and cursor in order; a taken ID conflicts and a missing one is
// not found; its webhook key finds it until it is deleted, with its
// triggers.
func checkRoutineRoundTrip(t *testing.T, repo port.Repo) {
	r := addRoutine(t, repo)

	deepEqual(t, "routine", read(t, repo, routineOf(r.ID)), r)
	failsWith(t, repo, port.ErrConflict, createRoutine(r))
	failsWith(t, repo, port.ErrNotFound, onlyErr(routineOf("rtn-missing")))

	found := read(t, repo, webhookOf(webhookHash(r)))
	equal(t, "routine of the webhook key", found.routine, r.ID)
	equal(t, "trigger of the webhook key", found.trigger, r.Triggers[1].ID)
	failsWith(t, repo, port.ErrNotFound, onlyErr(webhookOf(keyHash())))

	deleteRoutine := func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteRoutine(ctx, r.ID) }
	commit(t, repo, deleteRoutine)
	failsWith(t, repo, port.ErrNotFound, onlyErr(routineOf(r.ID)))
	failsWith(t, repo, port.ErrNotFound, onlyErr(webhookOf(webhookHash(r))))
	failsWith(t, repo, port.ErrNotFound, deleteRoutine)
	failsWith(t, repo, port.ErrNotFound, updateRoutine(r))

	commit(t, repo, createRoutine(newRoutine("rtn-2", r.Bot, created)))
	reused := newRoutine("rtn-3", r.Bot, created)
	reused.Triggers[0].ID = r.Triggers[0].ID
	commit(t, repo, createRoutine(reused))
}

// checkRoutineRefusesInvalid: storage refuses a routine of a missing bot,
// with no triggers or too many, with an invalid spec, a trigger without an
// ID or with another's, a zero or repeated key hash, or an unknown pause.
func checkRoutineRefusesInvalid(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo).ID

	cases := map[string]func(r *port.Routine){
		"a missing bot": func(r *port.Routine) { r.Bot = "bot-missing" },
		"no triggers":   func(r *port.Routine) { r.Triggers = nil },
		"nine triggers": func(r *port.Routine) { r.Triggers = nineTriggers() },
		"an invalid spec": func(r *port.Routine) {
			r.Triggers[0].Spec = port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: "daily"}
		},
		"a trigger no ID":  func(r *port.Routine) { r.Triggers[0].ID = "" },
		"a repeated ID":    func(r *port.Routine) { r.Triggers[1].ID = r.Triggers[0].ID },
		"a zero key hash":  func(r *port.Routine) { r.Triggers[1] = webhookTrigger(r.Triggers[1].ID, port.TokenHash{}) },
		"a repeated key":   func(r *port.Routine) { r.Triggers[0] = webhookTrigger(r.Triggers[0].ID, webhookHash(*r)) },
		"an unknown pause": func(r *port.Routine) { r.Paused = "vacation" },
	}

	for what, mutate := range cases {
		r := newRoutine("rtn-1", bot, created)
		mutate(&r)
		refused(t, repo, "CreateRoutine with "+what, createRoutine(r))
	}

	failsWith(t, repo, port.ErrNotFound, onlyErr(routineOf("rtn-1")))
}

func nineTriggers() []port.Trigger {
	triggers := make([]port.Trigger, port.MaxTriggersPerRoutine+1)
	for i := range triggers {
		triggers[i] = scheduleTrigger(port.TriggerID(fmt.Sprintf("trg-%d", i)))
	}

	return triggers
}

// checkRoutineConflictStoresNothing: a create or update that conflicts on a
// trigger ID or webhook key hash another routine holds changes nothing, and
// the transaction goes on.
func checkRoutineConflictStoresNothing(t *testing.T, repo port.Repo) {
	first := addRoutine(t, repo)

	sameTrigger := newRoutine("rtn-2", first.Bot, created)
	sameTrigger.Triggers[3].ID = first.Triggers[0].ID
	sameKey := newRoutine("rtn-3", first.Bot, created)
	sameKey.Triggers[1] = webhookTrigger(sameKey.Triggers[1].ID, webhookHash(first))

	changed := newRoutine("rtn-4", first.Bot, created)
	commit(t, repo, createRoutine(changed))
	stealing := changed
	stealing.Name, stealing.Triggers = "Renamed", append(slices.Clone(changed.Triggers[:1]), first.Triggers[1])

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		for _, err := range []error{
			tx.CreateRoutine(ctx, sameTrigger), tx.CreateRoutine(ctx, sameKey), tx.UpdateRoutine(ctx, stealing),
		} {
			if !errors.Is(err, port.ErrConflict) {
				return fmt.Errorf("want a conflict, got %w", err)
			}
		}

		return nil
	})

	failsWith(t, repo, port.ErrNotFound, onlyErr(routineOf(sameTrigger.ID)))
	failsWith(t, repo, port.ErrNotFound, onlyErr(routineOf(sameKey.ID)))
	deepEqual(t, "routine after a conflicting update", read(t, repo, routineOf(changed.ID)), changed)
	deepEqual(t, "first routine", read(t, repo, routineOf(first.ID)), first)
}

// checkRoutinesInOrder: a bot's routines come oldest first, ties by ID's
// byte order, and every routine comes in ID order.
func checkRoutinesInOrder(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	other := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(other))

	late := newRoutine("rtn-a", bot.ID, created.Add(time.Nanosecond).In(time.FixedZone("KST", 9*60*60)))
	tieB := newRoutine("rtn-c", bot.ID, created)
	tieA := newRoutine("rtn-b", bot.ID, created)
	elsewhere := newRoutine("rtn-0", other.ID, created.Add(-time.Hour))

	for _, r := range []port.Routine{late, tieB, elsewhere, tieA} {
		commit(t, repo, createRoutine(r))
	}

	deepEqual(t, "routines of bot-1", read(t, repo, routinesOf(bot.ID)), []port.Routine{tieA, tieB, late})
	deepEqual(t, "every routine", read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Routine, error) {
		return tx.AllRoutines(ctx)
	}), []port.Routine{elsewhere, late, tieA, tieB})
}

// checkRoutineUpdateReplacesTriggers: an update replaces name,
// instructions, pause, UpdatedAt and triggers, keeps bot and CreatedAt, and
// a webhook key it drops finds nothing.
func checkRoutineUpdateReplacesTriggers(t *testing.T, repo port.Repo) {
	r := addRoutine(t, repo)

	next := r
	next.Bot, next.CreatedAt = "bot-x", created.Add(time.Hour)
	next.Name, next.Instructions, next.Paused, next.UpdatedAt = "Evening brief", "Summarize the day.", port.PausedByBudget, created.Add(time.Minute)
	next.Triggers = []port.Trigger{r.Triggers[2], webhookTrigger("rtn-1-webhook-2", keyHash()), r.Triggers[0]}
	commit(t, repo, updateRoutine(next))

	want := next
	want.Bot, want.CreatedAt = r.Bot, r.CreatedAt
	deepEqual(t, "updated routine", read(t, repo, routineOf(r.ID)), want)
	failsWith(t, repo, port.ErrNotFound, onlyErr(webhookOf(webhookHash(r))))
	equal(t, "trigger of the new key", read(t, repo, webhookOf(webhookHash(next))).trigger, "rtn-1-webhook-2")
}

// checkTriggerCursorKept: a cursor set on a trigger comes back with it; a
// trigger the routine lacks is not found.
func checkTriggerCursorKept(t *testing.T, repo port.Repo) {
	r := addRoutine(t, repo)
	c := port.TriggerCursor{Value: "uidvalidity=7;uid=1042", CheckedAt: created.Add(15 * time.Minute)}

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.SetTriggerCursor(ctx, r.ID, r.Triggers[3].ID, c)
	})

	want := r
	want.Triggers = slices.Clone(r.Triggers)
	want.Triggers[3].Cursor = c
	deepEqual(t, "routine with the cursor", read(t, repo, routineOf(r.ID)), want)
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error {
		return tx.SetTriggerCursor(ctx, r.ID, "trg-missing", c)
	})
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error {
		return tx.SetTriggerCursor(ctx, "rtn-missing", r.Triggers[3].ID, c)
	})
}

// addRunTask stores an ended background task of bot, as a run's task.
func addRunTask(t *testing.T, repo port.Repo, id port.TaskID, bot port.BotID) port.TaskID {
	t.Helper()

	rec := newTask(id, bot, port.TaskDone)
	rec.Origin = port.OriginBackground
	commit(t, repo, createTask(rec))

	return id
}

func runningRun(id port.RoutineRunID, r port.Routine, task port.TaskID, at time.Time) port.RoutineRun {
	return port.RoutineRun{ID: id, Routine: r.ID, Trigger: r.Triggers[0].ID, Task: task, StartedAt: at, Outcome: port.RunRunning}
}

func skippedRun(id port.RoutineRunID, r port.Routine, at time.Time) port.RoutineRun {
	return port.RoutineRun{
		ID: id, Routine: r.ID, Trigger: r.Triggers[1].ID, StartedAt: at, EndedAt: at, Outcome: port.RunSkipped, Skip: port.SkippedForBusyBot,
	}
}

func createRun(r port.RoutineRun) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateRoutineRun(ctx, r) }
}

func finishRun(id port.RoutineRunID, e port.RunEnd) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.FinishRoutineRun(ctx, id, e) }
}

func runsOf(routine port.RoutineID, limit int) func(ctx context.Context, tx port.RepoTx) ([]port.RoutineRun, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.RoutineRun, error) {
		return tx.RoutineRuns(ctx, routine, limit)
	}
}

func runOfTask(task port.TaskID) func(ctx context.Context, tx port.RepoTx) (port.RoutineRun, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.RoutineRun, error) {
		return tx.RoutineRunByTask(ctx, task)
	}
}

// checkRoutineRunFirstEndWins: a running run ends once; a second end
// conflicts and keeps the first; the run is found by its task, which no
// other run may name, and outlives its routine.
func checkRoutineRunFirstEndWins(t *testing.T, repo port.Repo) {
	r := addRoutine(t, repo)
	task := addRunTask(t, repo, "task-run", r.Bot)
	run := runningRun("run-1", r, task, created)
	commit(t, repo, createRun(run))

	failsWith(t, repo, port.ErrConflict, createRun(run))
	failsWith(t, repo, port.ErrConflict, createRun(runningRun("run-2", r, task, created)))
	deepEqual(t, "run by task", read(t, repo, runOfTask(task)), run)
	failsWith(t, repo, port.ErrNotFound, onlyErr(runOfTask("task-missing")))

	failure := &port.RunFailure{Cause: port.RunFailedModel, Fix: "choose another model in the bot's settings"}
	commit(t, repo, finishRun(run.ID, port.RunEnd{At: created.Add(time.Minute), Outcome: port.RunFailed, Failure: failure}))
	failsWith(t, repo, port.ErrConflict, finishRun(run.ID, port.RunEnd{At: created.Add(time.Hour), Outcome: port.RunSucceeded}))
	failsWith(t, repo, port.ErrNotFound, finishRun("run-missing", port.RunEnd{At: created, Outcome: port.RunSucceeded}))

	want := run
	want.EndedAt, want.Outcome, want.Failure = created.Add(time.Minute), port.RunFailed, failure
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteRoutine(ctx, r.ID) })
	deepEqual(t, "run after its routine was deleted", read(t, repo, runsOf(r.ID, 10)), []port.RoutineRun{want})
}

// checkRoutineRunRefusesInvalid: storage refuses a run that fails Check, of
// a missing routine or task, and an end that would make one fail Check.
func checkRoutineRunRefusesInvalid(t *testing.T, repo port.Repo) {
	r := addRoutine(t, repo)
	task := addRunTask(t, repo, "task-run", r.Bot)

	cases := map[string]port.RoutineRun{
		"a skipped run with a task": {ID: "run-1", Routine: r.ID, Trigger: "trg-1", Task: task, StartedAt: created, EndedAt: created, Outcome: port.RunSkipped, Skip: port.SkippedForGap},
		"a running run without one": {ID: "run-2", Routine: r.ID, Trigger: "trg-1", StartedAt: created, Outcome: port.RunRunning},
		"a test naming a trigger":   {ID: "run-3", Routine: r.ID, Trigger: "trg-1", Test: true, Task: task, StartedAt: created, Outcome: port.RunRunning},
		"an end before the start":   {ID: "run-4", Routine: r.ID, Trigger: "trg-1", Task: task, StartedAt: created, EndedAt: created.Add(-time.Second), Outcome: port.RunSucceeded},
		"a failure without a fix":   {ID: "run-5", Routine: r.ID, Trigger: "trg-1", StartedAt: created, EndedAt: created, Outcome: port.RunFailed, Failure: &port.RunFailure{Cause: port.RunFailedSource}},
		"a missing routine":         runningRun("run-6", port.Routine{ID: "rtn-missing", Triggers: r.Triggers}, task, created),
		"a missing task":            runningRun("run-7", r, "task-missing", created),
	}

	for what, run := range cases {
		refused(t, repo, "CreateRoutineRun with "+what, createRun(run))
	}

	run := runningRun("run-8", r, task, created)
	commit(t, repo, createRun(run))
	refused(t, repo, "FinishRoutineRun failing without a failure", finishRun(run.ID, port.RunEnd{At: created, Outcome: port.RunFailed}))
	refused(t, repo, "FinishRoutineRun still running", finishRun(run.ID, port.RunEnd{At: created, Outcome: port.RunRunning}))
	deepEqual(t, "run after refused ends", read(t, repo, runOfTask(task)), run)
}

// checkRoutineRunsNewestFirst: a routine's runs come newest first, ties by
// ID's byte order descending, cut at limit, and none for a limit that is
// not positive; another routine's do not.
func checkRoutineRunsNewestFirst(t *testing.T, repo port.Repo) {
	r := addRoutine(t, repo)
	other := newRoutine("rtn-2", r.Bot, created)
	commit(t, repo, createRoutine(other))

	old := skippedRun("run-a", r, created)
	tieA := skippedRun("run-b", r, created.Add(time.Hour))
	tieB := skippedRun("run-c", r, created.Add(time.Hour).In(time.FixedZone("KST", 9*60*60)))
	elsewhere := skippedRun("run-d", other, created.Add(2*time.Hour))

	for _, run := range []port.RoutineRun{tieA, old, elsewhere, tieB} {
		commit(t, repo, createRun(run))
	}

	deepEqual(t, "runs", read(t, repo, runsOf(r.ID, 10)), []port.RoutineRun{tieB, tieA, old})
	deepEqual(t, "two runs", read(t, repo, runsOf(r.ID, 2)), []port.RoutineRun{tieB, tieA})
	deepEqual(t, "no runs", len(read(t, repo, runsOf(r.ID, 0))), 0)
}

func ledgerOf(routine port.RoutineID, now time.Time) func(ctx context.Context, tx port.RepoTx) (port.RunLedger, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.RunLedger, error) {
		return tx.RunLedger(ctx, routine, now)
	}
}

// checkRunLedgerCountsWindow: the ledger's last start is the routine's
// latest run that started a task; its count is the runs that started a task
// at or after now-RunWindow, later than now included, of every routine of
// the owner's, a deleted one's too, and of no other account's.
func checkRunLedgerCountsWindow(t *testing.T, repo port.Repo) {
	r := addRoutine(t, repo)
	sibling := newRoutine("rtn-2", r.Bot, created)
	stranger := newBot("bot-3", addAccount(t, repo, "acc-grace", "grace@example.com").ID, created)
	commit(t, repo, createRoutine(sibling))
	commit(t, repo, createBot(stranger))

	foreign := newRoutine("rtn-3", stranger.ID, created)
	commit(t, repo, createRoutine(foreign))

	now := created.Add(3 * time.Hour)
	runs := []struct {
		routine port.Routine
		at      time.Time
		task    bool
	}{
		{r, now.Add(-port.RunWindow), true},                   // the window's start: counted
		{r, now.Add(-port.RunWindow - time.Nanosecond), true}, // before it: not counted
		{r, now.Add(-time.Minute), true},                      // counted, and the last start
		{r, now.Add(-time.Second), false},                     // skipped: neither
		{sibling, now.Add(-30 * time.Minute), true},           // the owner's other routine: counted
		{sibling, now.Add(time.Hour), true},                   // after now, by a clock set back since: counted
		{foreign, now.Add(-30 * time.Minute), true},           // another account's: not counted
		{r, now, true}, // at now: counted, and the last start
	}

	for i, run := range runs {
		id := port.RoutineRunID(fmt.Sprintf("run-%d", i))
		if !run.task {
			commit(t, repo, createRun(skippedRun(id, run.routine, run.at)))

			continue
		}

		task := addRunTask(t, repo, port.TaskID(fmt.Sprintf("task-%d", i)), run.routine.Bot)
		commit(t, repo, createRun(runningRun(id, run.routine, task, run.at)))
	}

	before := read(t, repo, ledgerOf(r.ID, now))
	deepEqual(t, "ledger", before, port.RunLedger{LastStart: now, RunsInHour: 5})

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteRoutine(ctx, sibling.ID) })
	equal(t, "runs after the sibling routine was deleted", read(t, repo, ledgerOf(r.ID, now)).RunsInHour, 5)
	equal(t, "runs of the other account's routine", read(t, repo, ledgerOf(foreign.ID, now)).RunsInHour, 1)
	failsWith(t, repo, port.ErrNotFound, onlyErr(ledgerOf("rtn-missing", now)))
}

// checkRaceToStartRoutineRun: of runs racing to start one routine, each
// reading the ledger and creating its run in one transaction, exactly one
// passes AdmitRun, and the others meet the gap it leaves.
func checkRaceToStartRoutineRun(t *testing.T, repo port.Repo) {
	r := addRoutine(t, repo)
	now := created.Add(time.Hour)

	tasks := make([]port.TaskID, racers)
	for i := range tasks {
		tasks[i] = addRunTask(t, repo, port.TaskID(fmt.Sprintf("task-%d", i)), r.Bot)
	}

	errs := race(t, repo, func(i int) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error {
			l, err := tx.RunLedger(ctx, r.ID, now)
			if err != nil {
				return err
			}

			if err := port.AdmitRun(l, now); err != nil {
				return err
			}

			return tx.CreateRoutineRun(ctx, runningRun(port.RoutineRunID(fmt.Sprintf("run-%d", i)), r, tasks[i], now))
		}
	})

	winner := oneWins(t, errs, port.ErrRateLimited)
	deepEqual(t, "runs", read(t, repo, runsOf(r.ID, racers)), []port.RoutineRun{runningRun(port.RoutineRunID(fmt.Sprintf("run-%d", winner)), r, tasks[winner], now)})
}

// checkRaceToTakeLastRunOfHour: when an account's routines have one run
// left in the hour, of different routines racing at one instant to start
// one, exactly one passes AdmitRun, so the account never passes
// MaxRunsPerHour.
func checkRaceToTakeLastRunOfHour(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	now := created.Add(time.Hour)
	spent := newRoutine("rtn-spent", bot.ID, created)

	racing := make([]port.Routine, racers)
	for i := range racing {
		racing[i] = newRoutine(port.RoutineID(fmt.Sprintf("rtn-%d", i)), bot.ID, created)
	}

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		for _, r := range append([]port.Routine{spent}, racing...) {
			if err := tx.CreateRoutine(ctx, r); err != nil {
				return err
			}
		}

		for i := range port.MaxRunsPerHour - 1 {
			task := newTask(port.TaskID(fmt.Sprintf("task-spent-%d", i)), bot.ID, port.TaskDone)
			task.Origin = port.OriginBackground
			run := runningRun(port.RoutineRunID(fmt.Sprintf("run-spent-%d", i)), spent, task.ID, now.Add(-time.Duration(i)*time.Second))

			if err := errors.Join(tx.CreateTask(ctx, task), tx.CreateRoutineRun(ctx, run)); err != nil {
				return err
			}
		}

		for i := range racing {
			task := newTask(port.TaskID(fmt.Sprintf("task-%d", i)), bot.ID, port.TaskDone)
			task.Origin = port.OriginBackground

			if err := tx.CreateTask(ctx, task); err != nil {
				return err
			}
		}

		return nil
	})

	errs := race(t, repo, func(i int) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error {
			l, err := tx.RunLedger(ctx, racing[i].ID, now)
			if err != nil {
				return err
			}

			if err := port.AdmitRun(l, now); err != nil {
				return err
			}

			return tx.CreateRoutineRun(ctx, runningRun(port.RoutineRunID(fmt.Sprintf("run-%d", i)), racing[i], port.TaskID(fmt.Sprintf("task-%d", i)), now))
		}
	})

	oneWins(t, errs, port.ErrRateLimited)
	equal(t, "runs in the hour", read(t, repo, ledgerOf(spent.ID, now)).RunsInHour, port.MaxRunsPerHour)
}
