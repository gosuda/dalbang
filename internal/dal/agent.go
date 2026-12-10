package dal

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// PutBlob implements port.BlobStore outside any transaction.
func (r *Repo) PutBlob(ctx context.Context, data []byte) (port.BlobRef, error) {
	if !r.migrated.Load() {
		return "", fmt.Errorf("put blob: %w", errNotMigrated)
	}

	ref := port.BlobRefOf(data)
	// A nil slice binds as NULL, which the column refuses; empty bytes are a
	// blob like any other.
	if data == nil {
		data = []byte{}
	}

	if _, err := r.db.ExecContext(ctx, `INSERT INTO blobs (ref, data, put_at) VALUES (?, ?, ?)
		ON CONFLICT (ref) DO UPDATE SET put_at = excluded.put_at`, string(ref), data, time.Now().UnixNano()); err != nil {
		return "", fmt.Errorf("put blob %s: %w: %w", ref, port.ErrUnavailable, err)
	}

	return ref, nil
}

// Blob implements port.BlobStore outside any transaction.
func (r *Repo) BlobSize(ctx context.Context, ref port.BlobRef) (int64, error) {
	if !r.migrated.Load() {
		return 0, fmt.Errorf("blob %s: %w", ref, errNotMigrated)
	}

	// length() of a BLOB reads the record's header, not the bytes.
	var size int64
	err := r.db.QueryRowContext(ctx, `SELECT length(data) FROM blobs WHERE ref = ?`, string(ref)).Scan(&size)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, fmt.Errorf("blob %s: %w", ref, port.ErrNotFound)
	case err != nil:
		return 0, fmt.Errorf("blob %s: %w: %w", ref, port.ErrUnavailable, err)
	default:
		return size, nil
	}
}

func (r *Repo) Blob(ctx context.Context, ref port.BlobRef) ([]byte, error) {
	if !r.migrated.Load() {
		return nil, fmt.Errorf("blob %s: %w", ref, errNotMigrated)
	}

	var data []byte
	err := r.db.QueryRowContext(ctx, `SELECT data FROM blobs WHERE ref = ?`, string(ref)).Scan(&data)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("blob %s: %w", ref, port.ErrNotFound)
	case err != nil:
		return nil, fmt.Errorf("blob %s: %w: %w", ref, port.ErrUnavailable, err)
	default:
		return data, nil
	}
}

const botColumns = `id, owner, name, avatar, model_provider, model_id, instructions, status, created_at, team, team_bot, read_outside`

func (t *tx) CreateBot(ctx context.Context, b port.Bot) error {
	_, err := t.exec(ctx, `INSERT INTO bots (`+botColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(b.ID), string(b.Owner), b.Name, string(b.Avatar), string(b.Model.Provider), b.Model.ID, b.Instructions,
		string(b.Status), timeText(b.CreatedAt), nullable(b.Team), nullable(b.TeamBot), b.ReadOutside)
	if err != nil {
		return fmt.Errorf("create bot %s: %w", b.ID, err)
	}

	return nil
}

func (t *tx) Bot(ctx context.Context, id port.BotID) (port.Bot, error) {
	b, err := scanBot(t.sql.QueryRowContext(ctx, `SELECT `+botColumns+` FROM bots WHERE id = ?`, string(id)))
	if err != nil {
		return port.Bot{}, fmt.Errorf("bot %s: %w", id, classify(err))
	}

	return b, nil
}

// Bots sorts in Go, since created_at is text whose order is not the order
// of the times it holds.
func (t *tx) Bots(ctx context.Context, owner port.AccountID) ([]port.Bot, error) {
	return t.botsWhere(ctx, `SELECT `+botColumns+` FROM bots WHERE owner = ?`, string(owner))
}

// botsWhere returns the bots query selects with key, oldest first.
func (t *tx) botsWhere(ctx context.Context, query, key string) ([]port.Bot, error) {
	rows, err := t.sql.QueryContext(ctx, query, key)
	bots, err := scanAll(rows, err, scanBot)
	if err != nil {
		return nil, fmt.Errorf("bots of %s: %w", key, err)
	}

	slices.SortFunc(bots, func(a, b port.Bot) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return bots, nil
}

func (t *tx) UpdateBot(ctx context.Context, b port.Bot) error {
	n, err := t.exec(ctx, `
		UPDATE bots SET name = ?, avatar = ?, model_provider = ?, model_id = ?, instructions = ?, status = ?
		WHERE id = ?`,
		b.Name, string(b.Avatar), string(b.Model.Provider), b.Model.ID, b.Instructions, string(b.Status), string(b.ID))
	if err != nil {
		return fmt.Errorf("update bot %s: %w", b.ID, err)
	}
	if n == 0 {
		return fmt.Errorf("update bot %s: %w", b.ID, port.ErrNotFound)
	}

	return nil
}

func scanBot(row scanner) (port.Bot, error) {
	var (
		b             port.Bot
		team, teamBot sql.NullString
	)
	err := row.Scan(&b.ID, &b.Owner, &b.Name, &b.Avatar, &b.Model.Provider, &b.Model.ID, &b.Instructions, &b.Status,
		timeColumn(&b.CreatedAt), &team, &teamBot, &b.ReadOutside)
	b.Team, b.TeamBot = port.TeamID(team.String), port.BotID(teamBot.String)

	return b, err
}

// nullable stores an empty ID as NULL, which a foreign key does not check,
// and which is how the usage table tells a record of a task from one of a
// conversation.
func nullable[ID ~string](id ID) any {
	if id == "" {
		return nil
	}

	return string(id)
}

func (t *tx) SetBotTeam(ctx context.Context, id port.BotID, team port.TeamID) error {
	b, err := t.Bot(ctx, id)
	if err != nil {
		return fmt.Errorf("set the team of bot %s: %w", id, err)
	}

	if team != "" {
		in, err := t.inTeam(ctx, team, b.Owner)

		switch {
		case err != nil:
			return fmt.Errorf("set the team of bot %s: %w", id, err)
		case !in:
			return fmt.Errorf("set the team of bot %s: its owner is not in team %s: %w", id, team, port.ErrConflict)
		}
	}

	if _, err := t.exec(ctx, `UPDATE bots SET team = ? WHERE id = ?`, nullable(team), string(id)); err != nil {
		return fmt.Errorf("set the team of bot %s: %w", id, err)
	}

	return nil
}

func (t *tx) TeamBots(ctx context.Context, team port.TeamID) ([]port.Bot, error) {
	return t.botsWhere(ctx, `SELECT `+botColumns+` FROM bots WHERE team = ?`, string(team))
}

func (t *tx) TeamBotChats(ctx context.Context, teamBot port.BotID) ([]port.Bot, error) {
	return t.botsWhere(ctx, `SELECT `+botColumns+` FROM bots WHERE team_bot = ?`, string(teamBot))
}

const taskColumns = `id, bot, state, problem, stopped, origin, created_at`

func (t *tx) CreateTask(ctx context.Context, rec port.TaskRecord) error {
	_, err := t.exec(ctx, `INSERT INTO tasks (`+taskColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		string(rec.ID), string(rec.Bot), string(rec.Status.State), string(rec.Status.Problem), rec.Status.Stopped,
		string(rec.Origin), timeText(rec.CreatedAt))
	if err != nil {
		return fmt.Errorf("create task %s: %w", rec.ID, err)
	}

	return nil
}

func (t *tx) Task(ctx context.Context, id port.TaskID) (port.TaskRecord, error) {
	rec, err := scanTask(t.sql.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, string(id)))
	if err != nil {
		return port.TaskRecord{}, fmt.Errorf("task %s: %w", id, classify(err))
	}

	return rec, nil
}

func (t *tx) OpenTask(ctx context.Context, bot port.BotID) (port.TaskRecord, error) {
	rec, err := scanTask(t.sql.QueryRowContext(ctx, `
		SELECT `+taskColumns+` FROM tasks WHERE bot = ? AND state NOT IN ('done', 'failed')`, string(bot)))
	if err != nil {
		return port.TaskRecord{}, fmt.Errorf("open task of bot %s: %w", bot, classify(err))
	}

	return rec, nil
}

func (t *tx) SetTaskStatus(ctx context.Context, id port.TaskID, s port.TaskStatus) error {
	n, err := t.exec(ctx, `UPDATE tasks SET state = ?, problem = ?, stopped = ? WHERE id = ?`,
		string(s.State), string(s.Problem), s.Stopped, string(id))
	if err != nil {
		return fmt.Errorf("set status of task %s: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("set status of task %s: %w", id, port.ErrNotFound)
	}

	return nil
}

func (t *tx) OpenTasks(ctx context.Context) ([]port.TaskRecord, error) {
	rows, err := t.sql.QueryContext(ctx, `
		SELECT `+taskColumns+` FROM tasks WHERE state NOT IN ('done', 'failed') ORDER BY id`)
	recs, err := scanAll(rows, err, scanTask)
	if err != nil {
		return nil, fmt.Errorf("open tasks: %w", err)
	}

	return recs, nil
}

func scanTask(row scanner) (port.TaskRecord, error) {
	var rec port.TaskRecord
	err := row.Scan(&rec.ID, &rec.Bot, &rec.Status.State, &rec.Status.Problem, &rec.Status.Stopped, &rec.Origin,
		timeColumn(&rec.CreatedAt))

	return rec, err
}

// AppendMessages encodes every message before it inserts any, and inserts
// them in one statement, so a refused message appends none.
func (t *tx) AppendMessages(ctx context.Context, bot port.BotID, msgs ...port.Message) error {
	// With no row to insert, no foreign key refuses a missing bot.
	if len(msgs) == 0 {
		err := t.botExists(ctx, bot)
		if errors.Is(err, port.ErrNotFound) {
			return fmt.Errorf("append to bot %s, which is not stored", bot)
		}
		if err != nil {
			return fmt.Errorf("append to bot %s: %w", bot, err)
		}

		return nil
	}

	appended := timeText(time.Now())
	args := make([]any, 0, 3*len(msgs))
	for i, m := range msgs {
		encoded, err := json.Marshal(m)
		if err != nil {
			return fmt.Errorf("append message %d for bot %s: %w", i, bot, err)
		}
		args = append(args, string(bot), string(encoded), appended)
	}

	const row = "(?, ?, ?)"
	_, err := t.exec(ctx, `INSERT INTO transcript_messages (bot, message, appended_at) VALUES `+
		strings.Repeat(row+", ", len(msgs)-1)+row, args...)
	if err != nil {
		return fmt.Errorf("append %d messages for bot %s: %w", len(msgs), bot, err)
	}

	return nil
}

func (t *tx) Transcript(ctx context.Context, bot port.BotID) ([]port.Message, error) {
	if err := t.botExists(ctx, bot); err != nil {
		return nil, fmt.Errorf("transcript of bot %s: %w", bot, err)
	}

	rows, err := t.sql.QueryContext(ctx, `SELECT message FROM transcript_messages WHERE bot = ? ORDER BY seq`, string(bot))
	msgs, err := scanAll(rows, err, scanMessage)
	if err != nil {
		return nil, fmt.Errorf("transcript of bot %s: %w", bot, err)
	}

	return msgs, nil
}

func (t *tx) HoldMessage(ctx context.Context, bot port.BotID, msg port.Message) error {
	encoded, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("hold a message for bot %s: %w", bot, err)
	}

	if _, err := t.exec(ctx, `INSERT INTO held_messages (bot, message) VALUES (?, ?)`, string(bot), string(encoded)); err != nil {
		return fmt.Errorf("hold a message for bot %s: %w", bot, err)
	}

	return nil
}

// AppendHeld moves the held rows in one INSERT ... SELECT, whose ORDER BY
// gives them new transcript seqs in the order they were held.
func (t *tx) AppendHeld(ctx context.Context, bot port.BotID) (int, error) {
	err := t.botExists(ctx, bot)
	if errors.Is(err, port.ErrNotFound) {
		return 0, fmt.Errorf("append the held messages of bot %s, which is not stored", bot)
	}
	if err != nil {
		return 0, fmt.Errorf("append the held messages of bot %s: %w", bot, err)
	}

	_, err = t.exec(ctx, `INSERT INTO transcript_messages (bot, message, appended_at)
		SELECT bot, message, ? FROM held_messages WHERE bot = ? ORDER BY seq`, timeText(time.Now()), string(bot))
	if err != nil {
		return 0, fmt.Errorf("append the held messages of bot %s: %w", bot, err)
	}

	n, err := t.exec(ctx, `DELETE FROM held_messages WHERE bot = ?`, string(bot))
	if err != nil {
		return 0, fmt.Errorf("append the held messages of bot %s: %w", bot, err)
	}

	return int(n), nil
}

func scanMessage(row scanner) (port.Message, error) {
	var stored string
	var m port.Message
	if err := row.Scan(&stored); err != nil {
		return m, err
	}

	return m, json.Unmarshal([]byte(stored), &m)
}

func (t *tx) botExists(ctx context.Context, bot port.BotID) error {
	var one int

	return classify(t.sql.QueryRowContext(ctx, `SELECT 1 FROM bots WHERE id = ?`, string(bot)).Scan(&one))
}

const toolCallColumns = `task, id, tool, effect, digest, status, approval, result_bytes`

func (t *tx) CreateToolCall(ctx context.Context, rec port.ToolCallRecord) error {
	_, err := t.exec(ctx, `INSERT INTO tool_calls (`+toolCallColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		string(rec.Task), string(rec.ID), string(rec.Tool), string(rec.Effect), rec.Digest[:], string(rec.Status),
		string(rec.Approval), rec.ResultBytes)
	if err != nil {
		return fmt.Errorf("create tool call %s of task %s: %w", rec.ID, rec.Task, err)
	}

	return nil
}

func (t *tx) ToolCall(ctx context.Context, task port.TaskID, id port.ToolCallID) (port.ToolCallRecord, error) {
	rec, err := scanToolCall(t.sql.QueryRowContext(ctx, `
		SELECT `+toolCallColumns+` FROM tool_calls WHERE task = ? AND id = ?`, string(task), string(id)))
	if err != nil {
		return port.ToolCallRecord{}, fmt.Errorf("tool call %s of task %s: %w", id, task, classify(err))
	}

	return rec, nil
}

func (t *tx) UpdateToolCall(ctx context.Context, rec port.ToolCallRecord) error {
	n, err := t.exec(ctx, `UPDATE tool_calls SET status = ?, result_bytes = ? WHERE task = ? AND id = ?`,
		string(rec.Status), rec.ResultBytes, string(rec.Task), string(rec.ID))
	if err != nil {
		return fmt.Errorf("update tool call %s of task %s: %w", rec.ID, rec.Task, err)
	}
	if n == 0 {
		return fmt.Errorf("update tool call %s of task %s: %w", rec.ID, rec.Task, port.ErrNotFound)
	}

	return nil
}

func (t *tx) ToolCalls(ctx context.Context, task port.TaskID) ([]port.ToolCallRecord, error) {
	var one int
	if err := t.sql.QueryRowContext(ctx, `SELECT 1 FROM tasks WHERE id = ?`, string(task)).Scan(&one); err != nil {
		return nil, fmt.Errorf("tool calls of task %s: %w", task, classify(err))
	}

	rows, err := t.sql.QueryContext(ctx, `
		SELECT `+toolCallColumns+` FROM tool_calls WHERE task = ? ORDER BY seq`, string(task))
	recs, err := scanAll(rows, err, scanToolCall)
	if err != nil {
		return nil, fmt.Errorf("tool calls of task %s: %w", task, err)
	}

	return recs, nil
}

func scanToolCall(row scanner) (port.ToolCallRecord, error) {
	var rec port.ToolCallRecord
	err := row.Scan(&rec.Task, &rec.ID, &rec.Tool, &rec.Effect, hashColumn(rec.Digest[:]), &rec.Status, &rec.Approval,
		&rec.ResultBytes)

	return rec, err
}

func (t *tx) CreateApproval(ctx context.Context, card port.ApprovalCard) error {
	review, err := jsonOrNull(card.Review)
	if err != nil {
		return fmt.Errorf("create approval %s: %w", card.ID, err)
	}

	scope, err := jsonOrNull(card.Scope)
	if err != nil {
		return fmt.Errorf("create approval %s: %w", card.ID, err)
	}

	_, err = t.exec(ctx, `
		INSERT INTO approvals (id, task, call_id, tool, digest, action, target, vault_item, review, taint, scope, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(card.ID), string(card.Task), string(card.Call), string(card.Tool), card.Digest[:], card.Action, card.Target,
		string(card.VaultItem), review, card.Taint, scope, timeOrNull(card.ExpiresAt))
	if err != nil {
		return fmt.Errorf("create approval %s: %w", card.ID, err)
	}

	return nil
}

func (t *tx) Approval(ctx context.Context, id port.ApprovalID) (port.ApprovalRecord, error) {
	var (
		rec                            port.ApprovalRecord
		review, scope, expires         sql.NullString
		verdict, source, decided, rule sql.NullString
	)
	c := &rec.Card
	err := t.sql.QueryRowContext(ctx, `
		SELECT id, task, call_id, tool, digest, action, target, vault_item, review, taint, scope, expires_at,
			verdict, source, decided_at, rule
		FROM approvals WHERE id = ?`, string(id)).
		Scan(&c.ID, &c.Task, &c.Call, &c.Tool, hashColumn(c.Digest[:]), &c.Action, &c.Target, &c.VaultItem, &review,
			&c.Taint, &scope, &expires, &verdict, &source, &decided, &rule)
	if err != nil {
		return port.ApprovalRecord{}, fmt.Errorf("approval %s: %w", id, classify(err))
	}

	if err := errors.Join(unmarshalNull(review, &c.Review), unmarshalNull(scope, &c.Scope),
		scanTimeOrNull(expires, &c.ExpiresAt)); err != nil {
		return port.ApprovalRecord{}, fmt.Errorf("approval %s: %w", id, err)
	}

	if verdict.Valid {
		d := port.CardDecision{Verdict: port.Verdict(verdict.String), Source: port.DecisionSource(source.String), Rule: port.RuleID(rule.String)}
		if err := timeColumn(&d.At).Scan(decided.String); err != nil {
			return port.ApprovalRecord{}, fmt.Errorf("approval %s: %w", id, err)
		}
		rec.Decision = &d
	}

	return rec, nil
}

// DecideApproval leaves the checks on d to the table, whose constraints
// match port.CardDecision.Validate.
func (t *tx) DecideApproval(ctx context.Context, id port.ApprovalID, d port.CardDecision) error {
	var decided bool
	if err := t.sql.QueryRowContext(ctx, `SELECT verdict IS NOT NULL FROM approvals WHERE id = ?`, string(id)).
		Scan(&decided); err != nil {
		return fmt.Errorf("decide approval %s: %w", id, classify(err))
	}
	if decided {
		return fmt.Errorf("decide approval %s: already decided: %w", id, port.ErrConflict)
	}

	var rule sql.NullString
	if d.Rule != "" {
		rule = sql.NullString{String: string(d.Rule), Valid: true}
	}

	if _, err := t.exec(ctx, `UPDATE approvals SET verdict = ?, source = ?, decided_at = ?, rule = ? WHERE id = ?`,
		string(d.Verdict), string(d.Source), timeText(d.At), rule, string(id)); err != nil {
		return fmt.Errorf("decide approval %s: %w", id, err)
	}

	return nil
}

func (t *tx) RecordUsage(ctx context.Context, at time.Time, rec port.UsageRecord) error {
	_, err := t.exec(ctx, `
		INSERT INTO usage (account, bot, task, voice_session, model_provider, model_id, input, cached_input, output, at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(rec.Account), string(rec.Bot), nullable(string(rec.Task)), nullable(string(rec.Session)), string(rec.Model.Provider), rec.Model.ID,
		rec.Tokens.Input, rec.Tokens.CachedInput, rec.Tokens.Output, at.UnixNano())
	if err != nil {
		return fmt.Errorf("record usage of task %q or conversation %q: %w", rec.Task, rec.Session, err)
	}

	return nil
}

func (t *tx) AccountTokens(ctx context.Context, account port.AccountID, from, to time.Time) (port.TokenUsage, error) {
	var sum port.TokenUsage
	err := t.sql.QueryRowContext(ctx, `
		SELECT coalesce(sum(input), 0), coalesce(sum(cached_input), 0), coalesce(sum(output), 0)
		FROM usage WHERE account = ? AND at >= ? AND at < ?`,
		string(account), from.UnixNano(), to.UnixNano()).
		Scan(&sum.Input, &sum.CachedInput, &sum.Output)
	if err != nil {
		return port.TokenUsage{}, fmt.Errorf("tokens of %s: %w", account, classify(err))
	}

	return sum, nil
}

func (t *tx) TaskModelCalls(ctx context.Context, task port.TaskID) (int, error) {
	var n int
	if err := t.sql.QueryRowContext(ctx, `SELECT count(*) FROM usage WHERE task = ?`, string(task)).Scan(&n); err != nil {
		return 0, fmt.Errorf("model calls of task %s: %w", task, classify(err))
	}

	return n, nil
}

func (t *tx) KeepImage(ctx context.Context, account port.AccountID, ref port.BlobRef) error {
	if _, err := t.exec(ctx, `INSERT INTO account_images (account, ref, kept_at) VALUES (?, ?, ?)
		ON CONFLICT (account, ref) DO UPDATE SET kept_at = excluded.kept_at`, string(account), string(ref), time.Now().UnixNano()); err != nil {
		return fmt.Errorf("keep image %s of %s: %w", ref, account, err)
	}

	return nil
}

func (t *tx) HasImage(ctx context.Context, account port.AccountID, ref port.BlobRef) (bool, error) {
	var n int
	if err := t.sql.QueryRowContext(ctx, `SELECT count(*) FROM account_images WHERE account = ? AND ref = ?`,
		string(account), string(ref)).Scan(&n); err != nil {
		return false, fmt.Errorf("image %s of %s: %w", ref, account, classify(err))
	}

	return n > 0, nil
}

type scanner interface{ Scan(dest ...any) error }

// scanAll scans every row of a query with scan, given what QueryContext
// returned.
func scanAll[T any](rows *sql.Rows, err error, scan func(scanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, classify(err)
	}
	defer func() { _ = rows.Close() }()

	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}

	return out, classify(rows.Err())
}
