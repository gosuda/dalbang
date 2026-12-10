package memrepo

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// PutBlob takes the turn transactions take, so a call from inside fn waits
// until ctx ends, as it can with dal, rather than passing in tests and
// hanging in production. Blobs live outside the transactional data, as
// port.BlobStore works outside transactions.
func (r *Repo) PutBlob(ctx context.Context, data []byte) (port.BlobRef, error) {
	if err := r.turn.Acquire(ctx, 1); err != nil {
		return "", fmt.Errorf("memrepo: put blob: %w: %w", port.ErrUnavailable, context.Cause(ctx))
	}
	defer r.turn.Release(1)

	ref := port.BlobRefOf(data)
	stored, ok := r.blobs[ref]
	if !ok {
		stored.data = slices.Clone(data)
	}
	stored.put = time.Now()
	r.blobs[ref] = stored

	return ref, nil
}

// Blob takes the turn as PutBlob does.
func (r *Repo) Blob(ctx context.Context, ref port.BlobRef) ([]byte, error) {
	if err := r.turn.Acquire(ctx, 1); err != nil {
		return nil, fmt.Errorf("memrepo: blob %s: %w: %w", ref, port.ErrUnavailable, context.Cause(ctx))
	}
	defer r.turn.Release(1)

	stored, ok := r.blobs[ref]
	if !ok {
		return nil, port.ErrNotFound
	}

	return slices.Clone(stored.data), nil
}

// BlobSize takes the turn as PutBlob does.
func (r *Repo) BlobSize(ctx context.Context, ref port.BlobRef) (int64, error) {
	if err := r.turn.Acquire(ctx, 1); err != nil {
		return 0, fmt.Errorf("memrepo: blob %s: %w: %w", ref, port.ErrUnavailable, context.Cause(ctx))
	}
	defer r.turn.Release(1)

	stored, ok := r.blobs[ref]
	if !ok {
		return 0, port.ErrNotFound
	}

	return int64(len(stored.data)), nil
}

func (t *tx) CreateBot(_ context.Context, b port.Bot) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case b.Team != "" && (b.TeamBot != "" || b.Status == port.BotArchived):
		return fmt.Errorf("memrepo: bot %s is shared, yet a chat or archived", b.ID)
	case hasKey(d.bots, b.ID), b.TeamBot != "" && d.hasChat(b.TeamBot, b.Owner):
		return port.ErrConflict
	case !hasKey(d.accounts, b.Owner):
		return fmt.Errorf("memrepo: bot %s names account %s, which is not stored", b.ID, b.Owner)
	case !d.sharedWithOwnersTeam(b):
		return fmt.Errorf("memrepo: bot %s is shared with, or a chat of, a team its owner is not in", b.ID)
	default:
		d.bots[b.ID] = b

		return nil
	}
}

func (t *tx) Bot(_ context.Context, id port.BotID) (port.Bot, error) {
	return lookup(t, func(d *data) (port.Bot, bool) {
		b, ok := d.bots[id]

		return b, ok
	})
}

func (t *tx) Bots(_ context.Context, owner port.AccountID) ([]port.Bot, error) {
	return t.botsWhere(func(b port.Bot) bool { return b.Owner == owner })
}

// botsWhere returns the bots match accepts, oldest first.
func (t *tx) botsWhere(match func(port.Bot) bool) ([]port.Bot, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var bots []port.Bot
	for _, b := range d.bots {
		if match(b) {
			bots = append(bots, b)
		}
	}

	slices.SortFunc(bots, func(a, b port.Bot) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return bots, nil
}

func (t *tx) UpdateBot(_ context.Context, b port.Bot) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.bots[b.ID]
	if !ok {
		return port.ErrNotFound
	}

	b.Owner, b.CreatedAt, b.Team, b.TeamBot, b.ReadOutside = stored.Owner, stored.CreatedAt, stored.Team, stored.TeamBot, stored.ReadOutside
	if b.Status == port.BotArchived && b.Team != "" {
		return fmt.Errorf("memrepo: bot %s is shared, so it cannot be archived", b.ID)
	}

	d.bots[b.ID] = b

	return nil
}

// sharedWithOwnersTeam reports whether b's team, or that of the Team Bot it
// is a chat with, holds b's owner, as dal's triggers require.
func (d *data) sharedWithOwnersTeam(b port.Bot) bool {
	switch {
	case b.Team != "":
		return d.inTeam(b.Team, b.Owner)
	case b.TeamBot != "":
		return d.inTeam(d.bots[b.TeamBot].Team, b.Owner)
	default:
		return true
	}
}

// hasChat reports whether owner has a chat with teamBot.
func (d *data) hasChat(teamBot port.BotID, owner port.AccountID) bool {
	for _, b := range d.bots {
		if b.TeamBot == teamBot && b.Owner == owner {
			return true
		}
	}

	return false
}

func (t *tx) SetBotTeam(_ context.Context, id port.BotID, team port.TeamID) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	b, ok := d.bots[id]

	switch {
	case !ok:
		return port.ErrNotFound
	case team != "" && b.TeamBot != "":
		return fmt.Errorf("memrepo: bot %s is a chat, which is never shared", id)
	case team != "" && b.Status == port.BotArchived:
		return fmt.Errorf("memrepo: bot %s is archived, which is shared with no team", id)
	case team != "" && !d.inTeam(team, b.Owner):
		return port.ErrConflict
	default:
		b.Team = team
		d.bots[id] = b

		return nil
	}
}

func (t *tx) TeamBots(_ context.Context, team port.TeamID) ([]port.Bot, error) {
	return t.botsWhere(func(b port.Bot) bool { return b.Team == team })
}

func (t *tx) TeamBotChats(_ context.Context, teamBot port.BotID) ([]port.Bot, error) {
	return t.botsWhere(func(b port.Bot) bool { return b.TeamBot == teamBot })
}

func (t *tx) CreateTask(_ context.Context, rec port.TaskRecord) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case hasKey(d.tasks, rec.ID), d.secondOpenTask(rec):
		return port.ErrConflict
	case !hasKey(d.bots, rec.Bot):
		return fmt.Errorf("memrepo: task %s names bot %s, which is not stored", rec.ID, rec.Bot)
	case rec.Origin.Validate() != nil:
		return fmt.Errorf("memrepo: task %s: %w", rec.ID, rec.Origin.Validate())
	default:
		d.tasks[rec.ID] = rec

		return nil
	}
}

func (t *tx) Task(_ context.Context, id port.TaskID) (port.TaskRecord, error) {
	return lookup(t, func(d *data) (port.TaskRecord, bool) {
		rec, ok := d.tasks[id]

		return rec, ok
	})
}

func (t *tx) OpenTask(_ context.Context, bot port.BotID) (port.TaskRecord, error) {
	return lookup(t, func(d *data) (port.TaskRecord, bool) {
		for _, rec := range d.tasks {
			if rec.Bot == bot && !rec.Status.State.Ended() {
				return rec, true
			}
		}

		return port.TaskRecord{}, false
	})
}

func (t *tx) SetTaskStatus(_ context.Context, id port.TaskID, s port.TaskStatus) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	rec, ok := d.tasks[id]
	if !ok {
		return port.ErrNotFound
	}

	rec.Status = s
	if d.secondOpenTask(rec) {
		return port.ErrConflict
	}

	d.tasks[id] = rec

	return nil
}

func (t *tx) OpenTasks(context.Context) ([]port.TaskRecord, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var open []port.TaskRecord
	for _, id := range slices.Sorted(maps.Keys(d.tasks)) {
		if rec := d.tasks[id]; !rec.Status.State.Ended() {
			open = append(open, rec)
		}
	}

	return open, nil
}

// secondOpenTask reports whether storing rec would give its bot a second
// task that has not ended.
func (d *data) secondOpenTask(rec port.TaskRecord) bool {
	if rec.Status.State.Ended() {
		return false
	}

	for _, other := range d.tasks {
		if other.ID != rec.ID && other.Bot == rec.Bot && !other.Status.State.Ended() {
			return true
		}
	}

	return false
}

// AppendMessages encodes every message before it appends any, so a refused
// message appends none.
func (t *tx) AppendMessages(_ context.Context, bot port.BotID, msgs ...port.Message) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	if !hasKey(d.bots, bot) {
		return fmt.Errorf("memrepo: transcript of bot %s, which is not stored", bot)
	}

	appended := time.Now()
	stored := make([]storedMessage, len(msgs))
	for i, m := range msgs {
		if stored[i].encoded, err = json.Marshal(m); err != nil {
			return fmt.Errorf("memrepo: message %d for bot %s: %w", i, bot, err)
		}
		stored[i].appended = appended
	}

	d.messages[bot] = append(slices.Clip(d.messages[bot]), stored...)

	return nil
}

func (t *tx) Transcript(_ context.Context, bot port.BotID) ([]port.Message, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	if !hasKey(d.bots, bot) {
		return nil, port.ErrNotFound
	}

	msgs := make([]port.Message, len(d.messages[bot]))
	for i, stored := range d.messages[bot] {
		if err := json.Unmarshal(stored.encoded, &msgs[i]); err != nil {
			return nil, fmt.Errorf("memrepo: message %d of bot %s: %w", i, bot, err)
		}
	}

	return msgs, nil
}

func (t *tx) HoldMessage(_ context.Context, bot port.BotID, msg port.Message) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	if !hasKey(d.bots, bot) {
		return fmt.Errorf("memrepo: hold a message for bot %s, which is not stored", bot)
	}

	encoded, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("memrepo: hold a message for bot %s: %w", bot, err)
	}

	d.held[bot] = append(slices.Clip(d.held[bot]), encoded)

	return nil
}

func (t *tx) AppendHeld(_ context.Context, bot port.BotID) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	if !hasKey(d.bots, bot) {
		return 0, fmt.Errorf("memrepo: append the held messages of bot %s, which is not stored", bot)
	}

	held := d.held[bot]
	appended := time.Now()
	for _, encoded := range held {
		d.messages[bot] = append(slices.Clip(d.messages[bot]), storedMessage{encoded: encoded, appended: appended})
	}
	delete(d.held, bot)

	return len(held), nil
}

type callKey struct {
	task port.TaskID
	id   port.ToolCallID
}

// storedCall keeps the order calls were created in, which ToolCalls returns.
type storedCall struct {
	rec   port.ToolCallRecord
	order int
}

func (t *tx) CreateToolCall(_ context.Context, rec port.ToolCallRecord) error {
	d, err := t.live()
	key := callKey{rec.Task, rec.ID}

	switch {
	case err != nil:
		return err
	case hasKey(d.calls, key):
		return port.ErrConflict
	case !hasKey(d.tasks, rec.Task):
		return fmt.Errorf("memrepo: tool call %s names task %s, which is not stored", rec.ID, rec.Task)
	default:
		d.callsMade++
		d.calls[key] = storedCall{rec: rec, order: d.callsMade}

		return nil
	}
}

func (t *tx) ToolCall(_ context.Context, task port.TaskID, id port.ToolCallID) (port.ToolCallRecord, error) {
	return lookup(t, func(d *data) (port.ToolCallRecord, bool) {
		c, ok := d.calls[callKey{task, id}]

		return c.rec, ok
	})
}

func (t *tx) UpdateToolCall(_ context.Context, rec port.ToolCallRecord) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	key := callKey{rec.Task, rec.ID}
	c, ok := d.calls[key]
	if !ok {
		return port.ErrNotFound
	}

	c.rec.Status, c.rec.ResultBytes = rec.Status, rec.ResultBytes
	d.calls[key] = c

	return nil
}

func (t *tx) ToolCalls(_ context.Context, task port.TaskID) ([]port.ToolCallRecord, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	if !hasKey(d.tasks, task) {
		return nil, port.ErrNotFound
	}

	var calls []storedCall
	for key, c := range d.calls {
		if key.task == task {
			calls = append(calls, c)
		}
	}

	slices.SortFunc(calls, func(a, b storedCall) int { return cmp.Compare(a.order, b.order) })

	recs := make([]port.ToolCallRecord, len(calls))
	for i, c := range calls {
		recs[i] = c.rec
	}

	return recs, nil
}

func (t *tx) CreateApproval(_ context.Context, card port.ApprovalCard) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case hasKey(d.approvals, card.ID):
		return port.ErrConflict
	case !hasKey(d.calls, callKey{card.Task, card.Call}):
		return fmt.Errorf("memrepo: card %s names call %s of task %s, which is not stored", card.ID, card.Call, card.Task)
	default:
		d.approvals[card.ID] = ownApproval(port.ApprovalRecord{Card: card})

		return nil
	}
}

func (t *tx) Approval(_ context.Context, id port.ApprovalID) (port.ApprovalRecord, error) {
	rec, err := lookup(t, func(d *data) (port.ApprovalRecord, bool) {
		rec, ok := d.approvals[id]

		return rec, ok
	})

	return ownApproval(rec), err
}

func (t *tx) DecideApproval(_ context.Context, id port.ApprovalID, dec port.CardDecision) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	rec, ok := d.approvals[id]

	switch {
	case !ok:
		return port.ErrNotFound
	case rec.Decision != nil:
		return port.ErrConflict
	}

	// The refusal is a storage failure, so it does not pass on Validate's
	// invalid code: the caller's input was the app's, not a client's.
	if dec.Validate() != nil {
		return fmt.Errorf("memrepo: the decision on card %s breaks port.CardDecision.Validate", id)
	}

	rec.Decision = &dec
	d.approvals[id] = rec

	return nil
}

// ownApproval gives rec a review, scope and decision of its own, so neither
// the caller nor the store changes what the other holds.
func ownApproval(rec port.ApprovalRecord) port.ApprovalRecord {
	rec.Card.Review = own(rec.Card.Review)
	rec.Card.Scope = own(rec.Card.Scope)
	rec.Decision = own(rec.Decision)

	return rec
}

// own returns a copy of what p points to, or nil.
func own[T any](p *T) *T {
	if p == nil {
		return nil
	}

	v := *p

	return &v
}

type usedTokens struct {
	at  time.Time
	rec port.UsageRecord
}

func (t *tx) RecordUsage(_ context.Context, at time.Time, rec port.UsageRecord) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.accounts, rec.Account), !hasKey(d.bots, rec.Bot), rec.Task != "" && !hasKey(d.tasks, rec.Task):
		return fmt.Errorf("memrepo: usage names account %s, bot %s or task %s, which is not stored", rec.Account, rec.Bot, rec.Task)
	case (rec.Task == "") == (rec.Session == ""):
		return fmt.Errorf("memrepo: usage names task %q and conversation %q, not exactly one", rec.Task, rec.Session)
	default:
		d.usage = append(slices.Clip(d.usage), usedTokens{at: at, rec: rec})

		return nil
	}
}

func (t *tx) AccountTokens(_ context.Context, account port.AccountID, from, to time.Time) (port.TokenUsage, error) {
	d, err := t.live()
	if err != nil {
		return port.TokenUsage{}, err
	}

	var sum port.TokenUsage
	for _, u := range d.usage {
		if u.rec.Account == account && !u.at.Before(from) && u.at.Before(to) {
			sum.Input += u.rec.Tokens.Input
			sum.CachedInput += u.rec.Tokens.CachedInput
			sum.Output += u.rec.Tokens.Output
		}
	}

	return sum, nil
}

func (t *tx) TaskModelCalls(_ context.Context, task port.TaskID) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	n := 0
	for _, u := range d.usage {
		if u.rec.Task == task {
			n++
		}
	}

	return n, nil
}

func (t *tx) KeepImage(_ context.Context, account port.AccountID, ref port.BlobRef) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.accounts, account):
		return fmt.Errorf("memrepo: image %s names account %s, which is not stored", ref, account)
	default:
		d.images[imageKey{account, ref}] = time.Now()

		return nil
	}
}

func (t *tx) HasImage(_ context.Context, account port.AccountID, ref port.BlobRef) (bool, error) {
	d, err := t.live()
	if err != nil {
		return false, err
	}

	return hasKey(d.images, imageKey{account, ref}), nil
}

func hasKey[K comparable, V any](m map[K]V, k K) bool {
	_, ok := m[k]

	return ok
}

// lookup runs find on the transaction's data and fails with ErrNotFound
// when it finds nothing.
func lookup[T any](t *tx, find func(*data) (T, bool)) (T, error) {
	var zero T

	d, err := t.live()
	if err != nil {
		return zero, err
	}

	v, ok := find(d)
	if !ok {
		return zero, port.ErrNotFound
	}

	return v, nil
}
