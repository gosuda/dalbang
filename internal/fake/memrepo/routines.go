package memrepo

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// takenByOther reports whether another routine than r holds a trigger ID
// or webhook key hash of r's.
func (d *data) takenByOther(r port.Routine) bool {
	ours := map[port.TriggerID]bool{}
	keys := map[port.TriggerSpec]bool{}

	for _, trig := range r.Triggers {
		ours[trig.ID] = true
		if trig.Spec.Kind() == port.TriggerWebhook {
			keys[trig.Spec] = true
		}
	}

	for _, other := range d.routines {
		taken := slices.ContainsFunc(other.Triggers, func(theirs port.Trigger) bool { return ours[theirs.ID] || keys[theirs.Spec] })
		if other.ID != r.ID && taken {
			return true
		}
	}

	return false
}

// ownRoutine copies the triggers of r, so neither the caller nor the store
// changes what the other holds. Specs are values, copied with each trigger.
func ownRoutine(r port.Routine) port.Routine {
	r.Triggers = slices.Clone(r.Triggers)

	return r
}

func (t *tx) CreateRoutine(_ context.Context, r port.Routine) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case r.Check() != nil:
		return fmt.Errorf("memrepo: %w", r.Check())
	case hasKey(d.routines, r.ID), d.takenByOther(r):
		return port.ErrConflict
	case !hasKey(d.bots, r.Bot):
		return fmt.Errorf("memrepo: routine %s names bot %s, which is not stored", r.ID, r.Bot)
	default:
		d.routines[r.ID] = ownRoutine(r)

		return nil
	}
}

func (t *tx) Routine(_ context.Context, id port.RoutineID) (port.Routine, error) {
	r, err := lookup(t, func(d *data) (port.Routine, bool) {
		r, ok := d.routines[id]

		return r, ok
	})

	return ownRoutine(r), err
}

func (t *tx) Routines(_ context.Context, bot port.BotID) ([]port.Routine, error) {
	routines, err := t.routinesWhere(func(r port.Routine) bool { return r.Bot == bot })

	slices.SortFunc(routines, func(a, b port.Routine) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return routines, err
}

func (t *tx) AllRoutines(context.Context) ([]port.Routine, error) {
	routines, err := t.routinesWhere(func(port.Routine) bool { return true })

	slices.SortFunc(routines, func(a, b port.Routine) int { return cmp.Compare(a.ID, b.ID) })

	return routines, err
}

func (t *tx) routinesWhere(keep func(port.Routine) bool) ([]port.Routine, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var routines []port.Routine
	for _, r := range d.routines {
		if keep(r) {
			routines = append(routines, ownRoutine(r))
		}
	}

	return routines, nil
}

func (t *tx) UpdateRoutine(_ context.Context, r port.Routine) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.routines[r.ID]

	switch {
	case !ok:
		return port.ErrNotFound
	case r.Check() != nil:
		return fmt.Errorf("memrepo: %w", r.Check())
	case d.takenByOther(r):
		return port.ErrConflict
	default:
		r.Bot, r.CreatedAt = stored.Bot, stored.CreatedAt
		d.routines[r.ID] = ownRoutine(r)

		return nil
	}
}

func (t *tx) DeleteRoutine(_ context.Context, id port.RoutineID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.routines, id):
		return port.ErrNotFound
	default:
		delete(d.routines, id)

		return nil
	}
}

func (t *tx) RoutineByWebhookKey(_ context.Context, h port.TokenHash) (port.Routine, port.TriggerID, error) {
	d, err := t.live()
	if err != nil {
		return port.Routine{}, "", err
	}

	for _, r := range d.routines {
		for _, trig := range r.Triggers {
			if w, ok := trig.Spec.(port.WebhookTrigger); ok && w.KeyHash == h {
				return ownRoutine(r), trig.ID, nil
			}
		}
	}

	return port.Routine{}, "", port.ErrNotFound
}

func (t *tx) SetTriggerCursor(_ context.Context, routine port.RoutineID, id port.TriggerID, c port.TriggerCursor) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	r, ok := d.routines[routine]
	i := slices.IndexFunc(r.Triggers, func(trig port.Trigger) bool { return trig.ID == id })

	if !ok || i < 0 {
		return port.ErrNotFound
	}

	r = ownRoutine(r)
	r.Triggers[i].Cursor = c
	d.routines[routine] = r

	return nil
}

// storedRun is a run with the account its routine's bot had when it
// started, which outlives the routine.
type storedRun struct {
	run     port.RoutineRun
	account port.AccountID
}

// ownRun copies the failure of r, so neither the caller nor the store
// changes what the other holds.
func ownRun(r port.RoutineRun) port.RoutineRun {
	if r.Failure != nil {
		failure := *r.Failure
		r.Failure = &failure
	}

	return r
}

func (t *tx) CreateRoutineRun(_ context.Context, r port.RoutineRun) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	switch {
	case r.Check() != nil:
		return fmt.Errorf("memrepo: routine run %s: %w", r.ID, r.Check())
	case !hasKey(d.routines, r.Routine), r.Task != "" && !hasKey(d.tasks, r.Task):
		return fmt.Errorf("memrepo: routine run %s names routine %s or task %s, which is not stored", r.ID, r.Routine, r.Task)
	case hasKey(d.runs, r.ID), r.Task != "" && d.runOfTask(r.Task) != nil:
		return port.ErrConflict
	default:
		d.runs[r.ID] = storedRun{run: ownRun(r), account: d.bots[d.routines[r.Routine].Bot].Owner}

		return nil
	}
}

func (d *data) runOfTask(task port.TaskID) *port.RoutineRun {
	for _, s := range d.runs {
		if s.run.Task == task {
			return &s.run
		}
	}

	return nil
}

func (t *tx) FinishRoutineRun(_ context.Context, id port.RoutineRunID, e port.RunEnd) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	s, ok := d.runs[id]

	switch {
	case !ok:
		return port.ErrNotFound
	case s.run.Outcome != port.RunRunning:
		return port.ErrConflict
	}

	r := s.run
	r.EndedAt, r.Outcome, r.Failure = e.At, e.Outcome, e.Failure
	if err := r.Check(); err != nil {
		return fmt.Errorf("memrepo: finish routine run %s: %w", id, err)
	}

	s.run = ownRun(r)
	d.runs[id] = s

	return nil
}

func (t *tx) RoutineRuns(_ context.Context, routine port.RoutineID, limit int) ([]port.RoutineRun, error) {
	d, err := t.live()
	if err != nil || limit <= 0 {
		return nil, err
	}

	var runs []port.RoutineRun
	for _, s := range d.runs {
		if s.run.Routine == routine {
			runs = append(runs, ownRun(s.run))
		}
	}

	slices.SortFunc(runs, func(a, b port.RoutineRun) int {
		return cmp.Or(b.StartedAt.Compare(a.StartedAt), cmp.Compare(b.ID, a.ID))
	})

	return runs[:min(limit, len(runs))], nil
}

func (t *tx) RoutineRunByTask(_ context.Context, task port.TaskID) (port.RoutineRun, error) {
	d, err := t.live()
	if err != nil {
		return port.RoutineRun{}, err
	}

	if r := d.runOfTask(task); r != nil {
		return ownRun(*r), nil
	}

	return port.RoutineRun{}, port.ErrNotFound
}

func (t *tx) RunLedger(_ context.Context, routine port.RoutineID, now time.Time) (port.RunLedger, error) {
	d, err := t.live()
	if err != nil {
		return port.RunLedger{}, err
	}

	r, ok := d.routines[routine]
	if !ok {
		return port.RunLedger{}, port.ErrNotFound
	}

	owner := d.bots[r.Bot].Owner
	from := now.Add(-port.RunWindow)

	var l port.RunLedger
	for _, s := range d.runs {
		if s.run.Task == "" {
			continue
		}

		if s.run.Routine == routine {
			l.LastStart = latest(l.LastStart, s.run.StartedAt)
		}

		if s.account == owner && !s.run.StartedAt.Before(from) && !s.run.StartedAt.After(now) {
			l.RunsInHour++
		}
	}

	return l, nil
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}

	return a
}
