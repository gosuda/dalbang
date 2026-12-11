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

const channelColumns = `id, owner, bot, kind, spec, enabled, state, problem, cursor, created_at, updated_at`

// checkChannelOwner refuses a channel that fails Check, or whose owner is
// not its bot's, as a storage failure.
func (t *tx) checkChannelOwner(ctx context.Context, rec port.ChannelRecord) error {
	c := rec.Channel
	if err := c.Check(); err != nil {
		return fmt.Errorf("channel %s breaks port.Channel.Check: %w", c.ID, err)
	}

	var owner port.AccountID

	err := t.sql.QueryRowContext(ctx, `SELECT owner FROM bots WHERE id = ?`, string(c.Bot)).Scan(&owner)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("channel %s names bot %s, which is not stored", c.ID, c.Bot)
	case err != nil:
		return err
	case owner != rec.Owner:
		return fmt.Errorf("channel %s names owner %s, but its bot %s is %s's", c.ID, rec.Owner, c.Bot, owner)
	default:
		return nil
	}
}

// xUserID returns the column value of a channel's X user: the ID of an X
// spec, NULL for any other kind.
func xUserID(spec port.ChannelSpec) sql.NullString {
	if x, ok := spec.(port.XChannel); ok {
		return sql.NullString{String: x.UserID, Valid: true}
	}

	return sql.NullString{}
}

func (t *tx) CreateChannel(ctx context.Context, rec port.ChannelRecord) error {
	if err := t.checkChannelOwner(ctx, rec); err != nil {
		return fmt.Errorf("create %w", err)
	}

	c := rec.Channel

	spec, err := json.Marshal(c.Spec)
	if err != nil {
		return fmt.Errorf("encode channel %s: %w", c.ID, err)
	}

	if _, err := t.exec(ctx, `INSERT INTO channels (`+channelColumns+`, x_user_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(c.ID), string(rec.Owner), string(c.Bot), string(c.Spec.Kind()), string(spec), c.Enabled, string(c.State),
		string(c.Problem), rec.Cursor, timeText(c.CreatedAt), timeText(c.UpdatedAt), xUserID(c.Spec)); err != nil {
		return fmt.Errorf("create channel %s: %w", c.ID, err)
	}

	return nil
}

func scanChannel(row scanner) (port.ChannelRecord, error) {
	var (
		rec  port.ChannelRecord
		kind port.ChannelKind
		spec string
	)

	c := &rec.Channel
	if err := row.Scan(&c.ID, &rec.Owner, &c.Bot, &kind, &spec, &c.Enabled, &c.State, &c.Problem, &rec.Cursor,
		timeColumn(&c.CreatedAt), timeColumn(&c.UpdatedAt)); err != nil {
		return port.ChannelRecord{}, err
	}

	var err error
	c.Spec, err = decodeChannelSpec(kind, []byte(spec))

	return rec, err
}

// decodeChannelSpec decodes the spec column of a channel of kind.
func decodeChannelSpec(kind port.ChannelKind, spec []byte) (port.ChannelSpec, error) {
	switch kind {
	case port.ChannelSlack:
		return decodeChannelInto[port.SlackChannel](spec)
	case port.ChannelTeams:
		return decodeChannelInto[port.TeamsChannel](spec)
	case port.ChannelMailbox:
		return decodeChannelInto[port.MailboxChannel](spec)
	case port.ChannelX:
		return decodeChannelInto[port.XChannel](spec)
	default:
		return nil, fmt.Errorf("unknown channel kind %q", kind)
	}
}

func decodeChannelInto[S port.ChannelSpec](data []byte) (port.ChannelSpec, error) {
	var s S
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("decode %T: %w", s, err)
	}

	return s, nil
}

func (t *tx) channel(ctx context.Context, where string, arg any) (port.ChannelRecord, error) {
	rec, err := scanChannel(t.sql.QueryRowContext(ctx, `SELECT `+channelColumns+` FROM channels WHERE `+where, arg))
	if err != nil {
		return port.ChannelRecord{}, classify(err)
	}

	return rec, nil
}

func (t *tx) Channel(ctx context.Context, id port.ChannelID) (port.ChannelRecord, error) {
	rec, err := t.channel(ctx, `id = ?`, string(id))
	if err != nil {
		return port.ChannelRecord{}, fmt.Errorf("channel %s: %w", id, err)
	}

	return rec, nil
}

func (t *tx) ChannelByXUser(ctx context.Context, userID string) (port.ChannelRecord, error) {
	rec, err := t.channel(ctx, `x_user_id = ?`, userID)
	if err != nil {
		return port.ChannelRecord{}, fmt.Errorf("channel of X user %s: %w", userID, err)
	}

	return rec, nil
}

// Channels orders in SQL, for the reason VaultItems does.
func (t *tx) Channels(ctx context.Context, owner port.AccountID) ([]port.ChannelRecord, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+channelColumns+` FROM channels WHERE owner = ? ORDER BY bot, kind`, string(owner))

	recs, err := scanAll(rows, err, scanChannel)
	if err != nil {
		return nil, fmt.Errorf("channels of %s: %w", owner, err)
	}

	return recs, nil
}

func (t *tx) AllChannels(ctx context.Context) ([]port.ChannelRecord, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+channelColumns+` FROM channels ORDER BY id`)

	recs, err := scanAll(rows, err, scanChannel)
	if err != nil {
		return nil, fmt.Errorf("every channel: %w", err)
	}

	return recs, nil
}

func (t *tx) UpdateChannel(ctx context.Context, rec port.ChannelRecord) error {
	c := rec.Channel

	stored, err := t.Channel(ctx, c.ID)
	if err != nil {
		return fmt.Errorf("update %w", err)
	}

	if c.Spec == nil || c.Spec.Kind() != stored.Channel.Spec.Kind() {
		return fmt.Errorf("update channel %s: a spec of another kind than %s", c.ID, stored.Channel.Spec.Kind())
	}

	if err := c.Check(); err != nil {
		return fmt.Errorf("update channel %s breaks port.Channel.Check: %w", c.ID, err)
	}

	spec, err := json.Marshal(c.Spec)
	if err != nil {
		return fmt.Errorf("encode channel %s: %w", c.ID, err)
	}

	if _, err := t.exec(ctx, `UPDATE channels SET spec = ?, x_user_id = ?, enabled = ?, state = ?, problem = ?, updated_at = ? WHERE id = ?`,
		string(spec), xUserID(c.Spec), c.Enabled, string(c.State), string(c.Problem), timeText(c.UpdatedAt), string(c.ID)); err != nil {
		return fmt.Errorf("update channel %s: %w", c.ID, err)
	}

	return nil
}

func (t *tx) SetChannelCursor(ctx context.Context, id port.ChannelID, cursor string) error {
	n, err := t.exec(ctx, `UPDATE channels SET cursor = ? WHERE id = ?`, cursor, string(id))

	switch {
	case err != nil:
		return fmt.Errorf("set the cursor of channel %s: %w", id, err)
	case n == 0:
		return fmt.Errorf("set the cursor of channel %s: %w", id, port.ErrNotFound)
	default:
		return nil
	}
}

func (t *tx) DeleteChannel(ctx context.Context, id port.ChannelID) error {
	return t.deleteRow(ctx, `DELETE FROM channels WHERE id = ?`, "channel", string(id))
}

const channelMessageColumns = `m.id, m.channel, m.external_id, m.sender, m.text, m.reply_to, m.received_at, m.task`

func (t *tx) ReceiveChannelMessage(ctx context.Context, m port.ChannelMessage) error {
	ch, err := t.Channel(ctx, m.Channel)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return fmt.Errorf("receive message %s on channel %s, which is not stored", m.ID, m.Channel)
	case err != nil:
		return fmt.Errorf("receive message %s: %w", m.ID, err)
	case m.Task != "":
		return fmt.Errorf("receive message %s: a received message names no task yet", m.ID)
	}

	if err := m.Check(ch.Channel.Spec.Kind()); err != nil {
		return fmt.Errorf("receive message %s: %w", m.ID, err)
	}

	if err := t.admitChannelMessage(ctx, m); err != nil {
		return fmt.Errorf("receive message %s: %w", m.ID, err)
	}

	replyTo, err := json.Marshal(m.ReplyTo)
	if err != nil {
		return fmt.Errorf("encode message %s: %w", m.ID, err)
	}

	if _, err := t.exec(ctx, `
		INSERT INTO channel_messages (id, channel, external_id, sender, text, reply_to, received_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		string(m.ID), string(m.Channel), m.ExternalID, string(m.From), string(m.Text), string(replyTo), timeText(m.ReceivedAt)); err != nil {
		return fmt.Errorf("receive message %s: %w", m.ID, err)
	}

	return nil
}

// admitChannelMessage fails with ErrConflict when m's ID, or its external
// ID on its channel, is taken, and then with ErrRateLimited when the channel
// keeps MaxWaitingChannelMessages that wait.
func (t *tx) admitChannelMessage(ctx context.Context, m port.ChannelMessage) error {
	var taken, waiting int
	if err := t.sql.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM channel_messages WHERE id = ? OR (channel = ? AND external_id = ?)),
			(SELECT count(*) FROM channel_messages WHERE channel = ? AND task IS NULL)`,
		string(m.ID), string(m.Channel), m.ExternalID, string(m.Channel)).Scan(&taken, &waiting); err != nil {
		return err
	}

	switch {
	case taken > 0:
		return port.ErrConflict
	case waiting >= port.MaxWaitingChannelMessages:
		return fmt.Errorf("channel %s keeps %d waiting: %w", m.Channel, waiting, port.ErrRateLimited)
	default:
		return nil
	}
}

func scanChannelMessage(row scanner) (port.ChannelMessage, error) {
	var (
		m       port.ChannelMessage
		replyTo string
		task    sql.NullString
	)

	if err := row.Scan(&m.ID, &m.Channel, &m.ExternalID, &m.From, &m.Text, &replyTo, timeColumn(&m.ReceivedAt), &task); err != nil {
		return port.ChannelMessage{}, err
	}

	m.Task = port.TaskID(task.String)

	if err := json.Unmarshal([]byte(replyTo), &m.ReplyTo); err != nil {
		return port.ChannelMessage{}, fmt.Errorf("decode the reply address of message %s: %w", m.ID, err)
	}

	return m, nil
}

// WaitingChannelMessages sorts the messages in Go, as DropChannelMessages
// compares their times there: the text of a time does not sort as the time
// does.
func (t *tx) WaitingChannelMessages(ctx context.Context, bot port.BotID) ([]port.ChannelMessage, error) {
	rows, err := t.sql.QueryContext(ctx, `
		SELECT `+channelMessageColumns+` FROM channel_messages m JOIN channels c ON c.id = m.channel
		WHERE c.bot = ? AND m.task IS NULL`, string(bot))

	msgs, err := scanAll(rows, err, scanChannelMessage)
	if err != nil {
		return nil, fmt.Errorf("waiting messages of bot %s: %w", bot, err)
	}

	slices.SortFunc(msgs, func(a, b port.ChannelMessage) int {
		return cmp.Or(a.ReceivedAt.Compare(b.ReceivedAt), cmp.Compare(a.ID, b.ID))
	})

	return msgs, nil
}

func (t *tx) TakeUpChannelMessage(ctx context.Context, id port.ChannelMessageID, task port.TaskID) error {
	var (
		taken               sql.NullString
		channelBot, taskBot sql.NullString
	)

	err := t.sql.QueryRowContext(ctx, `
		SELECT m.task, c.bot, (SELECT bot FROM tasks WHERE id = ?) FROM channel_messages m JOIN channels c ON c.id = m.channel WHERE m.id = ?`,
		string(task), string(id)).Scan(&taken, &channelBot, &taskBot)

	switch {
	case err != nil:
		return fmt.Errorf("take up message %s: %w", id, classify(err))
	case taken.Valid:
		return fmt.Errorf("take up message %s: taken up by task %s: %w", id, taken.String, port.ErrConflict)
	case !taskBot.Valid || taskBot.String != channelBot.String:
		return fmt.Errorf("take up message %s: task %s is not a stored task of bot %s", id, task, channelBot.String)
	}

	if _, err := t.exec(ctx, `UPDATE channel_messages SET task = ? WHERE id = ?`, string(task), string(id)); err != nil {
		return fmt.Errorf("take up message %s: %w", id, err)
	}

	return nil
}

func (t *tx) ChannelMessageOfTask(ctx context.Context, task port.TaskID) (port.ChannelMessage, error) {
	m, err := scanChannelMessage(t.sql.QueryRowContext(ctx, `SELECT `+channelMessageColumns+` FROM channel_messages m WHERE m.task = ?`, string(task)))
	if err != nil {
		return port.ChannelMessage{}, fmt.Errorf("message of task %s: %w", task, classify(err))
	}

	return m, nil
}

// DropChannelMessages compares times in Go, as DropStreamEvents does, since
// the text of a time does not sort as the time does.
func (t *tx) DropChannelMessages(ctx context.Context, bot port.BotID, before time.Time) (int, error) {
	type received struct {
		id string
		at time.Time
	}

	rows, err := t.sql.QueryContext(ctx, `
		SELECT m.id, m.received_at FROM channel_messages m JOIN channels c ON c.id = m.channel WHERE c.bot = ?`, string(bot))

	all, err := scanAll(rows, err, func(row scanner) (received, error) {
		var m received
		err := row.Scan(&m.id, timeColumn(&m.at))

		return m, err
	})
	if err != nil {
		return 0, fmt.Errorf("old messages of bot %s: %w", bot, err)
	}

	var old []string

	for _, m := range all {
		if m.at.Before(before) {
			old = append(old, m.id)
		}
	}

	if len(old) == 0 {
		return 0, nil
	}

	ids, err := json.Marshal(old)
	if err != nil {
		return 0, fmt.Errorf("drop old messages of bot %s: %w", bot, err)
	}

	n, err := t.exec(ctx, `DELETE FROM channel_messages WHERE id IN (SELECT value FROM json_each(?))`, string(ids))
	if err != nil {
		return 0, fmt.Errorf("drop old messages of bot %s: %w", bot, err)
	}

	return int(n), nil
}

func (t *tx) CreateXSignIn(ctx context.Context, s port.XSignIn) error {
	if s.Verifier.Validate() != nil {
		return fmt.Errorf("create X sign-in of %s: the verifier is not sealed", s.Account)
	}

	if s.Return.Validate() != nil {
		return fmt.Errorf("create X sign-in of %s: the return %q is neither web nor app", s.Account, s.Return)
	}

	if err := t.botOf(ctx, s.Account, s.Bot); err != nil {
		return fmt.Errorf("create X sign-in of %s: %w", s.Account, err)
	}

	if _, err := t.exec(ctx, `INSERT INTO x_sign_ins (state_hash, account, bot, verifier, redirect_uri, return_to, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		s.StateHash[:], string(s.Account), string(s.Bot), []byte(s.Verifier), s.RedirectURI, string(s.Return), timeText(s.ExpiresAt)); err != nil {
		return fmt.Errorf("create X sign-in of %s: %w", s.Account, err)
	}

	return nil
}

// botOf fails unless bot is a stored bot of account's.
func (t *tx) botOf(ctx context.Context, account port.AccountID, bot port.BotID) error {
	var owner port.AccountID

	err := t.sql.QueryRowContext(ctx, `SELECT owner FROM bots WHERE id = ?`, string(bot)).Scan(&owner)

	switch {
	case err != nil:
		return fmt.Errorf("bot %s: %w", bot, err)
	case owner != account:
		return fmt.Errorf("bot %s is %s's", bot, owner)
	default:
		return nil
	}
}

func (t *tx) TakeXSignIn(ctx context.Context, h port.TokenHash) (port.XSignIn, error) {
	s := port.XSignIn{StateHash: h}

	err := t.sql.QueryRowContext(ctx, `
		DELETE FROM x_sign_ins WHERE state_hash = ? RETURNING account, bot, verifier, redirect_uri, return_to, expires_at`, h[:]).
		Scan(&s.Account, &s.Bot, &s.Verifier, &s.RedirectURI, &s.Return, timeColumn(&s.ExpiresAt))
	if err != nil {
		return port.XSignIn{}, fmt.Errorf("take X sign-in: %w", classify(err))
	}

	return s, nil
}

func (t *tx) ParkXLanding(ctx context.Context, l port.XLanding) error {
	if err := t.botOf(ctx, l.Account, l.Bot); err != nil {
		return fmt.Errorf("park X landing of %s: %w", l.Account, err)
	}

	// The account's landing goes first, so the insert conflicts only with
	// another account's state hash, never replaces that landing.
	if _, err := t.exec(ctx, `DELETE FROM x_landings WHERE account = ?`, string(l.Account)); err != nil {
		return fmt.Errorf("park X landing of %s: %w", l.Account, err)
	}

	if _, err := t.exec(ctx, `
		INSERT INTO x_landings (account, state_hash, bot, user_id, username, handoff_hash, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		string(l.Account), l.StateHash[:], string(l.Bot), l.User.ID, l.User.Username, l.Handoff[:], timeText(l.ExpiresAt)); err != nil {
		return fmt.Errorf("park X landing of %s: %w", l.Account, err)
	}

	return nil
}

func (t *tx) TakeXLanding(ctx context.Context, h port.TokenHash) (port.XLanding, error) {
	l := port.XLanding{StateHash: h}

	var handoff []byte

	err := t.sql.QueryRowContext(ctx, `
		DELETE FROM x_landings WHERE state_hash = ? RETURNING account, bot, user_id, username, handoff_hash, expires_at`, h[:]).
		Scan(&l.Account, &l.Bot, &l.User.ID, &l.User.Username, &handoff, timeColumn(&l.ExpiresAt))
	if err != nil {
		return port.XLanding{}, fmt.Errorf("take X landing: %w", classify(err))
	}

	copy(l.Handoff[:], handoff)

	return l, nil
}

func (t *tx) DropXSignIns(ctx context.Context, account port.AccountID, now time.Time) error {
	for _, q := range []xLinkQueries{
		{"SELECT state_hash, expires_at FROM x_sign_ins", "DELETE FROM x_sign_ins WHERE account = ?", "DELETE FROM x_sign_ins WHERE state_hash = ?"},
		{"SELECT state_hash, expires_at FROM x_landings", "DELETE FROM x_landings WHERE account = ?", "DELETE FROM x_landings WHERE state_hash = ?"},
	} {
		if err := t.dropXLinks(ctx, q, account, now); err != nil {
			return fmt.Errorf("drop X links of %s: %w", account, err)
		}
	}

	return nil
}

// xLinkQueries read and delete the rows of one table of X links,
// x_sign_ins or x_landings: all of them, an account's, and one by its state
// hash.
type xLinkQueries struct {
	all, ofAccount, ofState string
}

// dropXLinks deletes account's rows of q's table and every one that expired
// by now.
func (t *tx) dropXLinks(ctx context.Context, q xLinkQueries, account port.AccountID, now time.Time) error {
	lapsed, err := t.lapsedXLinks(ctx, q.all, now)
	if err != nil {
		return err
	}

	if _, err := t.exec(ctx, q.ofAccount, string(account)); err != nil {
		return err
	}

	for _, h := range lapsed {
		if _, err := t.exec(ctx, q.ofState, h); err != nil {
			return fmt.Errorf("drop a lapsed X link: %w", err)
		}
	}

	return nil
}

// lapsedXLinks returns the state hashes of the rows that query all reads
// that expired by now. The times are compared here, not in SQL: the text
// timeText writes does not sort as the times do, and SQLite's date
// functions keep less than a nanosecond.
func (t *tx) lapsedXLinks(ctx context.Context, all string, now time.Time) ([][]byte, error) {
	rows, err := t.sql.QueryContext(ctx, all)
	if err != nil {
		return nil, err
	}

	defer func() { _ = rows.Close() }()

	var lapsed [][]byte

	for rows.Next() {
		var (
			h       []byte
			expires time.Time
		)

		if err := rows.Scan(&h, timeColumn(&expires)); err != nil {
			return nil, err
		}

		if !expires.After(now) {
			lapsed = append(lapsed, h)
		}
	}

	return lapsed, rows.Err()
}

func (t *tx) XMentionsCursor(ctx context.Context) (string, error) {
	var since string
	if err := t.sql.QueryRowContext(ctx, `SELECT since_id FROM x_mentions WHERE id = 1`).Scan(&since); err != nil {
		return "", fmt.Errorf("X mentions cursor: %w", classify(err))
	}

	return since, nil
}

func (t *tx) SetXMentionsCursor(ctx context.Context, postID string) error {
	if (port.ChannelAddress{Conversation: postID}).Validate(port.ChannelX) != nil {
		return fmt.Errorf("set X mentions cursor: post ID %q is not a token", postID)
	}

	if _, err := t.exec(ctx, `INSERT INTO x_mentions (id, since_id) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET since_id = excluded.since_id`, postID); err != nil {
		return fmt.Errorf("set X mentions cursor: %w", err)
	}

	return nil
}
