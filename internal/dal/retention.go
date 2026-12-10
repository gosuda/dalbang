package dal

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func (t *tx) TranscriptAppendTimes(ctx context.Context, bot port.BotID) ([]time.Time, error) {
	if err := t.botExists(ctx, bot); err != nil {
		return nil, fmt.Errorf("append times of bot %s: %w", bot, err)
	}

	rows, err := t.sql.QueryContext(ctx, `SELECT appended_at FROM transcript_messages WHERE bot = ? ORDER BY seq`, string(bot))
	times, err := scanAll(rows, err, func(row scanner) (time.Time, error) {
		var at time.Time
		err := row.Scan(timeColumn(&at))

		return at, err
	})
	if err != nil {
		return nil, fmt.Errorf("append times of bot %s: %w", bot, err)
	}

	return times, nil
}

func (t *tx) KeepTaint(ctx context.Context, bot port.BotID) error {
	n, err := t.exec(ctx, `UPDATE bots SET read_outside = 1 WHERE id = ?`, string(bot))
	if err != nil {
		return fmt.Errorf("keep the taint of bot %s: %w", bot, err)
	}
	if n == 0 {
		return fmt.Errorf("keep the taint of bot %s: %w", bot, port.ErrNotFound)
	}

	return nil
}

func (t *tx) DropTranscriptPrefix(ctx context.Context, bot port.BotID, n int) error {
	var count int
	if err := t.sql.QueryRowContext(ctx, `SELECT count(*) FROM transcript_messages WHERE bot = ?`, string(bot)).Scan(&count); err != nil {
		return fmt.Errorf("drop %d messages of bot %s: %w", n, bot, classify(err))
	}
	if n < 0 || n > count {
		return fmt.Errorf("drop %d messages of bot %s, which has %d", n, bot, count)
	}

	if _, err := t.exec(ctx, `DELETE FROM transcript_messages
		WHERE seq IN (SELECT seq FROM transcript_messages WHERE bot = ? ORDER BY seq LIMIT ?)`, string(bot), n); err != nil {
		return fmt.Errorf("drop %d messages of bot %s: %w", n, bot, err)
	}

	return nil
}

// DropStreamEvents compares times in Go, since the text of a time does not
// sort as the time does. It reads the stream in Seq order through
// events_by_stream and stops at the first event too new to go, so a daily
// sweep reads what it drops and one row more, not the whole stream.
func (t *tx) DropStreamEvents(ctx context.Context, stream string, before time.Time, upTo int64) (int, error) {
	old, err := t.oldEvents(ctx, stream, before, upTo)
	if err != nil || len(old) == 0 {
		return 0, err
	}

	seqs, err := json.Marshal(old)
	if err != nil {
		return 0, fmt.Errorf("drop old events of %s: %w", stream, err)
	}

	n, err := t.exec(ctx, `DELETE FROM events WHERE seq IN (SELECT value FROM json_each(?))`, string(seqs))
	if err != nil {
		return 0, fmt.Errorf("drop old events of %s: %w", stream, err)
	}

	return int(n), nil
}

// oldEvents returns the Seqs of the leading run of stream's events up to
// upTo whose Time is before before.
func (t *tx) oldEvents(ctx context.Context, stream string, before time.Time, upTo int64) ([]int64, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT seq, time FROM events WHERE stream = ? AND seq <= ? ORDER BY seq`, stream, upTo)
	if err != nil {
		return nil, fmt.Errorf("old events of %s: %w", stream, err)
	}
	defer func() { _ = rows.Close() }()

	var old []int64
	for rows.Next() {
		var (
			seq int64
			at  time.Time
		)
		if err := rows.Scan(&seq, timeColumn(&at)); err != nil {
			return nil, fmt.Errorf("old events of %s: %w", stream, err)
		}

		if !at.Before(before) {
			break
		}

		old = append(old, seq)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("old events of %s: %w", stream, err)
	}

	return old, nil
}

// DropChannelMessages reads the messages of bot's channels that a task took
// up and compares their times in Go, as DropStreamEvents does.
func (t *tx) DropChannelMessages(ctx context.Context, bot port.BotID, before time.Time) (int, error) {
	n, err := t.dropOld(ctx, aged{"channel_messages", `
		SELECT channel_messages.id, channel_messages.received_at FROM channel_messages
		JOIN channels ON channels.id = channel_messages.channel
		WHERE channels.bot = ? AND channel_messages.task IS NOT NULL`}, before, string(bot))
	if err != nil {
		return 0, fmt.Errorf("drop old channel messages of bot %s: %w", bot, err)
	}

	return n, nil
}

// DropAttentions compares times in Go, as DropStreamEvents does, since the
// text of a time does not sort as the time does.
func (t *tx) DropAttentions(ctx context.Context, bot port.BotID, before time.Time) (int, error) {
	type ended struct {
		id     port.AttentionID
		raised time.Time
	}

	rows, err := t.sql.QueryContext(ctx, `SELECT id, raised_at FROM attentions WHERE bot = ? AND outcome IS NOT NULL`, string(bot))
	all, err := scanAll(rows, err, func(row scanner) (ended, error) {
		var e ended
		err := row.Scan(&e.id, timeColumn(&e.raised))

		return e, err
	})
	if err != nil {
		return 0, fmt.Errorf("old attentions of bot %s: %w", bot, err)
	}

	var old []port.AttentionID

	for _, e := range all {
		if e.raised.Before(before) {
			old = append(old, e.id)
		}
	}

	if len(old) == 0 {
		return 0, nil
	}

	ids, err := json.Marshal(old)
	if err != nil {
		return 0, fmt.Errorf("drop old attentions of bot %s: %w", bot, err)
	}

	n, err := t.exec(ctx, `DELETE FROM attentions WHERE id IN (SELECT value FROM json_each(?))`, string(ids))
	if err != nil {
		return 0, fmt.Errorf("drop old attentions of bot %s: %w", bot, err)
	}

	return int(n), nil
}

// aged is a table, and the query that selects the ID and the time of the
// rows of it that a retention drop may remove.
type aged struct{ table, query string }

// dropOld deletes the rows a names, with args, whose time is before before,
// and returns how many.
func (t *tx) dropOld(ctx context.Context, a aged, before time.Time, args ...any) (int, error) {
	rows, err := t.sql.QueryContext(ctx, a.query, args...)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()

	var old []string

	for rows.Next() {
		var (
			id string
			at time.Time
		)
		if err := rows.Scan(&id, timeColumn(&at)); err != nil {
			return 0, err
		}

		if at.Before(before) {
			old = append(old, id)
		}
	}

	if err := rows.Err(); err != nil {
		return 0, err
	}

	if len(old) == 0 {
		return 0, nil
	}

	ids, err := json.Marshal(old)
	if err != nil {
		return 0, err
	}

	n, err := t.exec(ctx, `DELETE FROM `+a.table+` WHERE id IN (SELECT value FROM json_each(?))`, string(ids))

	return int(n), err
}

func (t *tx) LastTaskStart(ctx context.Context, owner port.AccountID) (time.Time, error) {
	rows, err := t.sql.QueryContext(ctx, `
		SELECT tasks.created_at FROM tasks JOIN bots ON bots.id = tasks.bot WHERE bots.owner = ?`, string(owner))
	starts, err := scanAll(rows, err, func(row scanner) (time.Time, error) {
		var at time.Time
		err := row.Scan(timeColumn(&at))

		return at, err
	})

	switch {
	case err != nil:
		return time.Time{}, fmt.Errorf("last task start of %s: %w", owner, err)
	case len(starts) == 0:
		return time.Time{}, fmt.Errorf("last task start of %s: %w", owner, port.ErrNotFound)
	default:
		return slices.MaxFunc(starts, time.Time.Compare), nil
	}
}
