package dal

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// takenByOther reports whether a trigger ID or webhook key hash of r is
// stored for a routine other than r, so a write that would fail on one
// fails before it changes anything.
func (t *tx) takenByOther(ctx context.Context, r port.Routine) (bool, error) {
	for _, trig := range r.Triggers {
		var one int

		err := t.sql.QueryRowContext(ctx, `SELECT 1 FROM routine_triggers WHERE (id = ? OR key_hash = ?) AND routine <> ? LIMIT 1`,
			string(trig.ID), keyHash(trig.Spec), string(r.ID)).Scan(&one)

		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return false, err
		default:
			return true, nil
		}
	}

	return false, nil
}

// keyHash returns the column value of a trigger's webhook key hash: its
// bytes for a webhook, NULL for any other kind.
func keyHash(spec port.TriggerSpec) []byte {
	if w, ok := spec.(port.WebhookTrigger); ok {
		return w.KeyHash[:]
	}

	return nil
}

func (t *tx) CreateRoutine(ctx context.Context, r port.Routine) error {
	if err := r.Check(); err != nil {
		return fmt.Errorf("create routine: %w", err)
	}

	var one int

	err := t.sql.QueryRowContext(ctx, `SELECT 1 FROM routines WHERE id = ?`, string(r.ID)).Scan(&one)
	if err == nil {
		return fmt.Errorf("create routine %s: %w", r.ID, port.ErrConflict)
	}

	taken, err := t.takenByOther(ctx, r)
	switch {
	case err != nil:
		return fmt.Errorf("create routine %s: %w", r.ID, err)
	case taken:
		return fmt.Errorf("create routine %s: a trigger ID or webhook key is taken: %w", r.ID, port.ErrConflict)
	}

	if _, err := t.exec(ctx, `INSERT INTO routines (id, bot, name, instructions, paused, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		string(r.ID), string(r.Bot), r.Name, r.Instructions, string(r.Paused), timeText(r.CreatedAt), timeText(r.UpdatedAt)); err != nil {
		return fmt.Errorf("create routine %s: %w", r.ID, err)
	}

	return t.insertTriggers(ctx, r)
}

func (t *tx) insertTriggers(ctx context.Context, r port.Routine) error {
	for i, trig := range r.Triggers {
		spec, err := json.Marshal(trig.Spec)
		if err != nil {
			return fmt.Errorf("encode trigger %s: %w", trig.ID, err)
		}

		if _, err := t.exec(ctx, `
			INSERT INTO routine_triggers (id, routine, position, kind, spec, key_hash, cursor, checked_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			string(trig.ID), string(r.ID), i, string(trig.Spec.Kind()), string(spec), keyHash(trig.Spec), trig.Cursor.Value,
			timeOrNull(trig.Cursor.CheckedAt)); err != nil {
			return fmt.Errorf("store trigger %s of routine %s: %w", trig.ID, r.ID, err)
		}
	}

	return nil
}

const routineSelect = `SELECT id, bot, name, instructions, paused, created_at, updated_at FROM routines`

func (t *tx) Routine(ctx context.Context, id port.RoutineID) (port.Routine, error) {
	routines, err := t.routines(ctx, routineSelect+` WHERE id = ?`, string(id))

	switch {
	case err != nil:
		return port.Routine{}, fmt.Errorf("routine %s: %w", id, err)
	case len(routines) == 0:
		return port.Routine{}, fmt.Errorf("routine %s: %w", id, port.ErrNotFound)
	default:
		return routines[0], nil
	}
}

func (t *tx) Routines(ctx context.Context, bot port.BotID) ([]port.Routine, error) {
	routines, err := t.routines(ctx, routineSelect+` WHERE bot = ?`, string(bot))
	if err != nil {
		return nil, fmt.Errorf("routines of bot %s: %w", bot, err)
	}

	slices.SortFunc(routines, func(a, b port.Routine) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return routines, nil
}

func (t *tx) AllRoutines(ctx context.Context) ([]port.Routine, error) {
	routines, err := t.routines(ctx, routineSelect)
	if err != nil {
		return nil, fmt.Errorf("every routine: %w", err)
	}

	slices.SortFunc(routines, func(a, b port.Routine) int { return cmp.Compare(a.ID, b.ID) })

	return routines, nil
}

// routines reads the routines query picks, a routineSelect with any WHERE
// clause, each with its triggers in the order they were given.
func (t *tx) routines(ctx context.Context, query string, args ...any) ([]port.Routine, error) {
	rows, err := t.sql.QueryContext(ctx, query, args...)
	routines, err := scanAll(rows, err, func(row scanner) (port.Routine, error) {
		var r port.Routine

		return r, row.Scan(&r.ID, &r.Bot, &r.Name, &r.Instructions, &r.Paused, timeColumn(&r.CreatedAt), timeColumn(&r.UpdatedAt))
	})
	if err != nil {
		return nil, err
	}

	for i := range routines {
		if routines[i].Triggers, err = t.triggers(ctx, routines[i].ID); err != nil {
			return nil, err
		}
	}

	return routines, nil
}

func (t *tx) triggers(ctx context.Context, routine port.RoutineID) ([]port.Trigger, error) {
	rows, err := t.sql.QueryContext(ctx, `
		SELECT id, kind, spec, key_hash, cursor, checked_at FROM routine_triggers WHERE routine = ? ORDER BY position`, string(routine))

	return scanAll(rows, err, scanTrigger)
}

func scanTrigger(row scanner) (port.Trigger, error) {
	var (
		trig      port.Trigger
		kind      port.TriggerKind
		spec      string
		key       []byte
		checkedAt sql.NullString
	)

	if err := row.Scan(&trig.ID, &kind, &spec, &key, &trig.Cursor.Value, &checkedAt); err != nil {
		return port.Trigger{}, err
	}

	if checkedAt.Valid {
		if err := timeColumn(&trig.Cursor.CheckedAt).Scan(checkedAt.String); err != nil {
			return port.Trigger{}, err
		}
	}

	var err error
	trig.Spec, err = decodeSpec(kind, []byte(spec), key)

	return trig, err
}

// decodeSpec decodes the spec column of a trigger of kind, with the key hash
// column of a webhook.
func decodeSpec(kind port.TriggerKind, spec, key []byte) (port.TriggerSpec, error) {
	switch kind {
	case port.TriggerSchedule:
		return decodeInto[port.ScheduleTrigger](spec)
	case port.TriggerPageWatch:
		return decodeInto[port.PageWatchTrigger](spec)
	case port.TriggerEmail:
		return decodeInto[port.EmailTrigger](spec)
	case port.TriggerWebhook:
		var w port.WebhookTrigger
		if len(key) != len(w.KeyHash) {
			return nil, fmt.Errorf("webhook key hash of %d bytes", len(key))
		}

		copy(w.KeyHash[:], key)

		return w, nil
	default:
		return nil, fmt.Errorf("unknown trigger kind %q", kind)
	}
}

func decodeInto[S port.TriggerSpec](data []byte) (port.TriggerSpec, error) {
	var s S
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("decode %T: %w", s, err)
	}

	return s, nil
}

func (t *tx) UpdateRoutine(ctx context.Context, r port.Routine) error {
	if _, err := t.Routine(ctx, r.ID); err != nil {
		return fmt.Errorf("update %w", err)
	}

	if err := r.Check(); err != nil {
		return fmt.Errorf("update routine: %w", err)
	}

	taken, err := t.takenByOther(ctx, r)
	switch {
	case err != nil:
		return fmt.Errorf("update routine %s: %w", r.ID, err)
	case taken:
		return fmt.Errorf("update routine %s: a trigger ID or webhook key is taken: %w", r.ID, port.ErrConflict)
	}

	if _, err := t.exec(ctx, `UPDATE routines SET name = ?, instructions = ?, paused = ?, updated_at = ? WHERE id = ?`,
		r.Name, r.Instructions, string(r.Paused), timeText(r.UpdatedAt), string(r.ID)); err != nil {
		return fmt.Errorf("update routine %s: %w", r.ID, err)
	}

	if _, err := t.exec(ctx, `DELETE FROM routine_triggers WHERE routine = ?`, string(r.ID)); err != nil {
		return fmt.Errorf("update routine %s: %w", r.ID, err)
	}

	return t.insertTriggers(ctx, r)
}

func (t *tx) DeleteRoutine(ctx context.Context, id port.RoutineID) error {
	return t.deleteRow(ctx, `DELETE FROM routines WHERE id = ?`, "routine", string(id))
}

func (t *tx) RoutineByWebhookKey(ctx context.Context, h port.TokenHash) (port.Routine, port.TriggerID, error) {
	var routine, trigger string

	if err := t.sql.QueryRowContext(ctx, `SELECT routine, id FROM routine_triggers WHERE key_hash = ?`, h[:]).
		Scan(&routine, &trigger); err != nil {
		return port.Routine{}, "", fmt.Errorf("routine by webhook key: %w", classify(err))
	}

	r, err := t.Routine(ctx, port.RoutineID(routine))

	return r, port.TriggerID(trigger), err
}

func (t *tx) SetTriggerCursor(ctx context.Context, routine port.RoutineID, id port.TriggerID, c port.TriggerCursor) error {
	n, err := t.exec(ctx, `UPDATE routine_triggers SET cursor = ?, checked_at = ? WHERE routine = ? AND id = ?`,
		c.Value, timeOrNull(c.CheckedAt), string(routine), string(id))

	switch {
	case err != nil:
		return fmt.Errorf("set cursor of trigger %s: %w", id, err)
	case n == 0:
		return fmt.Errorf("set cursor of trigger %s of routine %s: %w", id, routine, port.ErrNotFound)
	default:
		return nil
	}
}

func (t *tx) CreateRoutineRun(ctx context.Context, r port.RoutineRun) error {
	if err := r.Check(); err != nil {
		return fmt.Errorf("create routine run %s: %w", r.ID, err)
	}

	cause, fix := failureColumns(r.Failure)

	n, err := t.exec(ctx, `
		INSERT INTO routine_runs (`+runColumns+`, account)
		SELECT ?, r.id, ?, ?, ?, ?, ?, ?, ?, ?, ?, b.owner FROM routines AS r JOIN bots AS b ON b.id = r.bot WHERE r.id = ?`,
		string(r.ID), string(r.Trigger), r.Test, nullText(string(r.Task)), r.StartedAt.UnixNano(), nanosOrNull(r.EndedAt),
		string(r.Outcome), cause, fix, string(r.Skip), string(r.Routine))

	switch {
	case err != nil:
		return fmt.Errorf("create routine run %s: %w", r.ID, err)
	case n == 0:
		return fmt.Errorf("create routine run %s: routine %s is not stored", r.ID, r.Routine)
	default:
		return nil
	}
}

const runColumns = `id, routine, trigger_id, test, task, started_at, ended_at, outcome, failure_cause, failure_fix, skip`

func failureColumns(f *port.RunFailure) (cause, fix sql.NullString) {
	if f == nil {
		return cause, fix
	}

	return nullText(string(f.Cause)), sql.NullString{String: f.Fix, Valid: true}
}

func nanosOrNull(t time.Time) sql.NullInt64 {
	return sql.NullInt64{Int64: t.UnixNano(), Valid: !t.IsZero()}
}

func scanRun(row scanner) (port.RoutineRun, error) {
	var (
		r          port.RoutineRun
		task       sql.NullString
		start      int64
		end        sql.NullInt64
		cause, fix sql.NullString
	)

	if err := row.Scan(&r.ID, &r.Routine, &r.Trigger, &r.Test, &task, &start, &end, &r.Outcome, &cause, &fix, &r.Skip); err != nil {
		return port.RoutineRun{}, err
	}

	r.Task, r.StartedAt = port.TaskID(task.String), time.Unix(0, start).UTC()
	if end.Valid {
		r.EndedAt = time.Unix(0, end.Int64).UTC()
	}

	if cause.Valid {
		r.Failure = &port.RunFailure{Cause: port.RunFailureCause(cause.String), Fix: fix.String}
	}

	return r, nil
}

const runSelect = `SELECT ` + runColumns + ` FROM routine_runs`

// routineRun reads the one run query picks, a runSelect with a WHERE clause
// on arg.
func (t *tx) routineRun(ctx context.Context, query, arg string) (port.RoutineRun, error) {
	r, err := scanRun(t.sql.QueryRowContext(ctx, query, arg))
	if err != nil {
		return port.RoutineRun{}, fmt.Errorf("routine run %s: %w", arg, classify(err))
	}

	return r, nil
}

func (t *tx) FinishRoutineRun(ctx context.Context, id port.RoutineRunID, e port.RunEnd) error {
	r, err := t.routineRun(ctx, runSelect+` WHERE id = ?`, string(id))
	switch {
	case err != nil:
		return fmt.Errorf("finish %w", err)
	case r.Outcome != port.RunRunning:
		return fmt.Errorf("finish routine run %s: it is %s: %w", id, r.Outcome, port.ErrConflict)
	}

	r.EndedAt, r.Outcome, r.Failure = e.At, e.Outcome, e.Failure
	if err := r.Check(); err != nil {
		return fmt.Errorf("finish routine run %s: %w", id, err)
	}

	cause, fix := failureColumns(r.Failure)

	if _, err := t.exec(ctx, `UPDATE routine_runs SET ended_at = ?, outcome = ?, failure_cause = ?, failure_fix = ? WHERE id = ?`,
		nanosOrNull(r.EndedAt), string(r.Outcome), cause, fix, string(id)); err != nil {
		return fmt.Errorf("finish routine run %s: %w", id, err)
	}

	return nil
}

func (t *tx) RoutineRuns(ctx context.Context, routine port.RoutineID, limit int) ([]port.RoutineRun, error) {
	if limit <= 0 {
		return nil, nil
	}

	rows, err := t.sql.QueryContext(ctx, `
		SELECT `+runColumns+` FROM routine_runs WHERE routine = ? ORDER BY started_at DESC, id DESC LIMIT ?`, string(routine), limit)
	runs, err := scanAll(rows, err, scanRun)
	if err != nil {
		return nil, fmt.Errorf("runs of routine %s: %w", routine, err)
	}

	return runs, nil
}

func (t *tx) RoutineRunByTask(ctx context.Context, task port.TaskID) (port.RoutineRun, error) {
	return t.routineRun(ctx, runSelect+` WHERE task = ?`, string(task))
}

func (t *tx) RunLedger(ctx context.Context, routine port.RoutineID, now time.Time) (port.RunLedger, error) {
	var (
		last sql.NullInt64
		l    port.RunLedger
	)

	err := t.sql.QueryRowContext(ctx, `
		SELECT
			(SELECT max(started_at) FROM routine_runs WHERE routine = r.id AND task IS NOT NULL),
			(SELECT count(*) FROM routine_runs
				WHERE account = b.owner AND task IS NOT NULL AND started_at >= ? AND started_at <= ?)
		FROM routines AS r JOIN bots AS b ON b.id = r.bot WHERE r.id = ?`,
		now.Add(-port.RunWindow).UnixNano(), now.UnixNano(), string(routine)).Scan(&last, &l.RunsInHour)
	if err != nil {
		return port.RunLedger{}, fmt.Errorf("run ledger of routine %s: %w", routine, classify(err))
	}

	if last.Valid {
		l.LastStart = time.Unix(0, last.Int64).UTC()
	}

	return l, nil
}
