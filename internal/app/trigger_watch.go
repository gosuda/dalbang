package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/go-co-op/gocron/v2"
	"github.com/google/uuid"

	"gosuda.org/dalbang/internal/port"
)

// mailEvery is how often an email trigger reads its folder: MinRunGap, since
// reading more often could start no more runs.
const mailEvery = port.MinRunGap

// triggerScheduler runs the triggers of every routine on one gocron
// scheduler, each trigger as a one-time job at the time it is next due,
// which plans the next when it ends. A trigger's cursor, stored in the
// transaction that acts on what it saw, says what it handled last, so a job
// planned twice, or again after a restart, acts on each time or change once.
// A schedule fires at the times its rule names while the server runs, and
// not for the times it missed while the server was down. A page watch or a
// mailbox is due Every, or mailEvery, after its last check, so a restart
// never checks it sooner. Webhooks fire by request, and an owner's pause
// plans nothing.
type triggerScheduler struct {
	a *agent

	mu sync.Mutex
	// sched is Agent.Scheduler until stop; nil runs no trigger.
	// +checklocks:mu
	sched gocron.Scheduler
	// started is set from start to stop: jobs are planned only then.
	// +checklocks:mu
	started bool
	// jobs holds each planned trigger's job.
	// +checklocks:mu
	jobs map[port.TriggerID]uuid.UUID
}

func newTriggerScheduler(a *agent, sched gocron.Scheduler) *triggerScheduler {
	return &triggerScheduler{a: a, sched: sched, jobs: map[port.TriggerID]uuid.UUID{}}
}

// errNoScheduler refuses to start the routines without a scheduler.
var errNoScheduler = errors.New("the server has no scheduler for the routines' triggers")

// StartRoutines starts the routines' scheduler and plans every stored
// routine's triggers. A server calls it once its tasks are resumed.
func (a *App) StartRoutines(ctx context.Context) error {
	if err := a.watch.start(ctx); err != nil {
		return fmt.Errorf("start routines: %w", err)
	}

	return nil
}

func (w *triggerScheduler) start(ctx context.Context) error {
	w.mu.Lock()

	switch {
	case w.sched == nil:
		w.mu.Unlock()

		return errNoScheduler
	case w.started:
		w.mu.Unlock()

		return errors.New("the routines' scheduler runs already")
	}

	w.started = true
	w.sched.Start()
	w.mu.Unlock()

	var routines []port.Routine

	err := w.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		routines, err = tx.AllRoutines(ctx)

		return err
	})
	if err != nil {
		return err
	}

	for _, r := range routines {
		w.plan(ctx, nil, r)
	}

	return nil
}

// stop shuts the scheduler down, waiting for the jobs that run, so no
// trigger fires once it returns.
func (w *triggerScheduler) stop(ctx context.Context) error {
	w.mu.Lock()
	sched := w.sched
	w.sched, w.started = nil, false
	clear(w.jobs)
	w.mu.Unlock()

	if sched == nil {
		return nil
	}

	return sched.ShutdownWithContext(ctx)
}

// plan drops the jobs of old, the triggers r had, and plans r's triggers
// as they are now.
func (w *triggerScheduler) plan(ctx context.Context, old []port.Trigger, r port.Routine) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.dropLocked(ctx, old)
	w.dropLocked(ctx, r.Triggers)

	for _, t := range r.Triggers {
		w.planLocked(ctx, r, t)
	}
}

// drop drops the jobs of triggers, those of a deleted routine.
func (w *triggerScheduler) drop(ctx context.Context, triggers []port.Trigger) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.dropLocked(ctx, triggers)
}

// +checklocks:w.mu
func (w *triggerScheduler) dropLocked(ctx context.Context, triggers []port.Trigger) {
	for _, t := range triggers {
		id, ok := w.jobs[t.ID]
		if !ok {
			continue
		}

		delete(w.jobs, t.ID)

		if err := w.sched.RemoveJob(id); err != nil && !errors.Is(err, gocron.ErrJobNotFound) {
			slog.WarnContext(ctx, "a trigger's job could not be removed", "trigger", t.ID, "err", err)
		}
	}
}

// planLocked plans t's next job when the scheduler runs.
//
// +checklocks:w.mu
func (w *triggerScheduler) planLocked(ctx context.Context, r port.Routine, t port.Trigger) {
	if !w.started || r.Paused == port.PausedByOwner {
		return
	}

	now := time.Now()

	due, err := dueAt(r, t, now)
	if err != nil || due.IsZero() {
		if err != nil {
			slog.WarnContext(ctx, "a trigger cannot be planned", "routine", r.ID, "trigger", t.ID, "err", err)
		}

		return
	}

	w.planJobLocked(ctx, job{routine: r.ID, trigger: t.ID, due: due}, due)
}

// planJobLocked plans j to run at at, or at once when at has passed. Its
// task's context is gocron's own for the job, which Shutdown cancels.
//
// +checklocks:w.mu
func (w *triggerScheduler) planJobLocked(ctx context.Context, j job, at time.Time) {
	start := gocron.OneTimeJobStartImmediately()
	if at.After(time.Now()) {
		start = gocron.OneTimeJobStartDateTime(at)
	}

	j.id = uuid.New()
	task := gocron.NewTask(func(ctx context.Context) { w.run(ctx, j) })

	if _, err := w.sched.NewJob(gocron.OneTimeJob(start), task, gocron.WithIdentifier(j.id)); err != nil {
		slog.WarnContext(ctx, "a trigger's job could not be planned", "routine", j.routine, "trigger", j.trigger, "err", err)

		return
	}

	w.jobs[j.trigger] = j.id
}

// dueAt returns when t of r is next due after now, or now when it is due
// already; the zero time for a trigger that is never due by time.
func dueAt(r port.Routine, t port.Trigger, now time.Time) (time.Time, error) {
	switch s := t.Spec.(type) {
	case port.ScheduleTrigger:
		next, err := readSchedule(s, r.CreatedAt, now)
		if err != nil {
			return time.Time{}, err
		}

		return next(maxTime(now, checkedAt(t, now)))
	case port.PageWatchTrigger:
		return maxTime(now, checkedAt(t, now).Add(s.Every)), nil
	case port.EmailTrigger:
		return maxTime(now, checkedAt(t, now).Add(mailEvery)), nil
	default:
		return time.Time{}, nil
	}
}

// clockSkew is how far past now a trigger's cursor may lie and still be
// believed.
const clockSkew = time.Minute

// checkedAt is when t last fired or checked, as its cursor says, or the zero
// time for a cursor later than now by more than clockSkew: one written while
// the clock ran ahead, which would otherwise keep the trigger quiet until
// real time caught up with it.
func checkedAt(t port.Trigger, now time.Time) time.Time {
	if t.Cursor.CheckedAt.After(now.Add(clockSkew)) {
		return time.Time{}
	}

	return t.Cursor.CheckedAt
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}

	return a
}

// job is one planned job: trigger of routine, due at due, as gocron's
// job id, after failures runs in a row that failed.
type job struct {
	routine  port.RoutineID
	trigger  port.TriggerID
	due      time.Time
	id       uuid.UUID
	failures int
}

const (
	// retryAfter is how long a job waits after its first failure in a row;
	// each further one doubles the wait, up to maxRetryAfter.
	retryAfter    = time.Minute
	maxRetryAfter = time.Hour
)

// retryAt is when j, which failed for the failures-th time in a row, tries
// again, never sooner than t checks its source: a trigger whose act fails
// is still due, and would otherwise run at once, again and again.
func (j job) retryAt(now time.Time, t port.Trigger) time.Time {
	wait := retryAfter
	for range j.failures - 1 {
		wait = min(2*wait, maxRetryAfter)
	}

	return now.Add(max(wait, checkEvery(t)))
}

// checkEvery is how often t reads its source, a page or a mailbox; 0 for a
// trigger that reads none, or one not read from storage.
func checkEvery(t port.Trigger) time.Duration {
	switch s := t.Spec.(type) {
	case port.PageWatchTrigger:
		return s.Every
	case port.EmailTrigger:
		return mailEvery
	default:
		return 0
	}
}

// run acts on j's trigger and plans its next job unless the trigger was
// planned again meanwhile. A routine that is gone, or whose bot is
// archived, plans nothing more. One whose act fails, or that storage
// cannot read now, is tried again at retryAt.
func (w *triggerScheduler) run(ctx context.Context, j job) {
	r, t, err := w.load(ctx, j)
	if err == nil {
		err = w.a.act(ctx, r, t, j.due)
	}

	if err == nil {
		r, t, err = w.load(ctx, j)
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	switch {
	case w.jobs[j.trigger] != j.id:
	case errors.Is(err, errNotPlanned):
		delete(w.jobs, j.trigger)
	case err != nil:
		j.failures++
		slog.WarnContext(ctx, "a routine's trigger failed and is tried again", "routine", j.routine, "trigger", j.trigger, "failures", j.failures, "err", err)
		w.planJobLocked(ctx, j, j.retryAt(time.Now(), t))
	default:
		delete(w.jobs, j.trigger)
		w.planLocked(ctx, r, t)
	}
}

// act does what trigger t of r does when due at due, unless it has done it:
// a schedule fires for a time after its cursor, and a page watch or a
// mailbox is checked once its interval since the last check has passed.
func (a *agent) act(ctx context.Context, r port.Routine, t port.Trigger, due time.Time) error {
	now := time.Now()

	switch s := t.Spec.(type) {
	case port.ScheduleTrigger:
		if checkedAt(t, now).Before(due) {
			return a.advance(ctx, check{routine: r, trigger: t, next: port.TriggerCursor{CheckedAt: due}, fire: &firing{trigger: t.ID, actor: routineStream(r.ID)}})
		}
	case port.PageWatchTrigger:
		if !checkedAt(t, now).Add(s.Every).After(now) {
			return a.checkPage(ctx, r, t, s)
		}
	case port.EmailTrigger:
		if !checkedAt(t, now).Add(mailEvery).After(now) {
			return a.checkMail(ctx, r, t, s)
		}
	}

	return nil
}

// errNotPlanned marks a trigger that is gone, or whose routine's bot is
// archived, so nothing plans it again.
var errNotPlanned = errors.New("the trigger is gone or its bot archived")

// load returns j's routine with its trigger, and fails with errNotPlanned
// when either is gone or the routine's bot is archived.
func (w *triggerScheduler) load(ctx context.Context, j job) (port.Routine, port.Trigger, error) {
	var (
		r port.Routine
		b port.Bot
	)

	err := w.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if r, err = tx.Routine(ctx, j.routine); err != nil {
			return err
		}

		b, err = tx.Bot(ctx, r.Bot)

		return err
	})

	t, ok := triggerOf(r, j.trigger)

	switch {
	case errors.Is(err, port.ErrNotFound), err == nil && (!ok || b.Status == port.BotArchived):
		return port.Routine{}, port.Trigger{}, errNotPlanned
	case err != nil:
		return port.Routine{}, port.Trigger{}, err
	default:
		return r, t, nil
	}
}

func triggerOf(r port.Routine, id port.TriggerID) (port.Trigger, bool) {
	i := slices.IndexFunc(r.Triggers, func(t port.Trigger) bool { return t.ID == id })
	if i < 0 {
		return port.Trigger{}, false
	}

	return r.Triggers[i], true
}

// check is what one check of a trigger found: the cursor its trigger is to
// have next, and the firing it makes, nil for none.
type check struct {
	routine port.Routine
	trigger port.Trigger
	next    port.TriggerCursor
	fire    *firing
}

// advance makes c.next the cursor of c's trigger, and fires c.fire when it
// is set, in one transaction, only while the trigger's cursor is still the
// one c read: a trigger whose cursor moved on was handled by another job.
// Nothing fires for an archived bot, or for a routine that is gone.
func (a *agent) advance(ctx context.Context, c check) error {
	var run port.RoutineRun

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		stored, err := tx.Routine(ctx, c.routine.ID)
		if errors.Is(err, port.ErrNotFound) {
			return nil
		}

		if t, ok := triggerOf(stored, c.trigger.ID); err != nil || !ok || !sameCursor(t.Cursor, c.trigger.Cursor) {
			return err
		}

		if run, err = a.fireChecked(ctx, tx, stored, c.fire); err != nil {
			return err
		}

		return tx.SetTriggerCursor(ctx, stored.ID, c.trigger.ID, c.next)
	})
	if err != nil {
		return err
	}

	return a.startRun(ctx, c.routine.Bot, run)
}

func sameCursor(a, b port.TriggerCursor) bool {
	return a.Value == b.Value && a.CheckedAt.Equal(b.CheckedAt)
}

// fireChecked fires f, when set, for r, as it stands in tx, unless r's bot
// is archived.
func (a *agent) fireChecked(ctx context.Context, tx port.RepoTx, r port.Routine, f *firing) (port.RoutineRun, error) {
	if f == nil {
		return port.RoutineRun{}, nil
	}

	b, err := tx.Bot(ctx, r.Bot)
	if err != nil || b.Status == port.BotArchived {
		return port.RoutineRun{}, err
	}

	f.routine, f.bot, f.at = r, b, time.Now()

	return a.fire(ctx, tx, *f)
}

// readMark decodes a cursor value that markValue wrote; the empty value is
// the zero mark, that of a trigger that never checked.
func readMark[M any](value string) (M, error) {
	var m M

	if value == "" {
		return m, nil
	}

	if err := json.Unmarshal([]byte(value), &m); err != nil {
		return m, fmt.Errorf("the trigger's cursor: %w", err)
	}

	return m, nil
}

func markValue(m any) (string, error) {
	b, err := json.Marshal(m)

	return string(b), err
}
