package memrepo

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// xUser returns the X user an X channel linked, and "" for any other kind.
func xUser(c port.Channel) string {
	if x, ok := c.Spec.(port.XChannel); ok {
		return x.UserID
	}

	return ""
}

// checkChannel refuses what dal refuses with a storage failure: a channel
// that fails Check, or whose owner is not its bot's.
func (d *data) checkChannel(rec port.ChannelRecord) error {
	c := rec.Channel
	if err := c.Check(); err != nil {
		return fmt.Errorf("memrepo: channel %s breaks port.Channel.Check: %w", c.ID, err)
	}

	bot, ok := d.bots[c.Bot]
	if !ok || bot.Owner != rec.Owner {
		return fmt.Errorf("memrepo: channel %s names bot %s, which is not a stored bot of %s", c.ID, c.Bot, rec.Owner)
	}

	return nil
}

// channelTaken reports whether a channel other than rec's has its bot and
// kind, is the X channel of its owner, or linked its X user.
func (d *data) channelTaken(rec port.ChannelRecord) bool {
	c := rec.Channel
	kind, user := c.Spec.Kind(), xUser(c)

	return slices.ContainsFunc(slices.Collect(maps.Values(d.channels)), func(other port.ChannelRecord) bool {
		o := other.Channel
		sameBotKind := o.Bot == c.Bot && o.Spec.Kind() == kind
		ownersX := kind == port.ChannelX && o.Spec.Kind() == port.ChannelX && other.Owner == rec.Owner

		return o.ID != c.ID && (sameBotKind || ownersX || user != "" && xUser(o) == user)
	})
}

func (t *tx) CreateChannel(_ context.Context, rec port.ChannelRecord) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case d.checkChannel(rec) != nil:
		return d.checkChannel(rec)
	case hasKey(d.channels, rec.Channel.ID), d.channelTaken(rec):
		return port.ErrConflict
	default:
		d.channels[rec.Channel.ID] = rec

		return nil
	}
}

func (t *tx) Channel(_ context.Context, id port.ChannelID) (port.ChannelRecord, error) {
	return lookup(t, func(d *data) (port.ChannelRecord, bool) {
		rec, ok := d.channels[id]

		return rec, ok
	})
}

func (t *tx) ChannelByXUser(_ context.Context, userID string) (port.ChannelRecord, error) {
	return lookup(t, func(d *data) (port.ChannelRecord, bool) {
		for _, rec := range d.channels {
			if userID != "" && xUser(rec.Channel) == userID {
				return rec, true
			}
		}

		return port.ChannelRecord{}, false
	})
}

func (t *tx) channels(keep func(port.ChannelRecord) bool, order func(a, b port.ChannelRecord) int) ([]port.ChannelRecord, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var recs []port.ChannelRecord
	for _, rec := range d.channels {
		if keep(rec) {
			recs = append(recs, rec)
		}
	}

	slices.SortFunc(recs, order)

	return recs, nil
}

func (t *tx) Channels(_ context.Context, owner port.AccountID) ([]port.ChannelRecord, error) {
	return t.channels(func(rec port.ChannelRecord) bool { return rec.Owner == owner }, func(a, b port.ChannelRecord) int {
		return cmp.Or(cmp.Compare(a.Channel.Bot, b.Channel.Bot), cmp.Compare(a.Channel.Spec.Kind(), b.Channel.Spec.Kind()))
	})
}

func (t *tx) AllChannels(context.Context) ([]port.ChannelRecord, error) {
	return t.channels(func(port.ChannelRecord) bool { return true }, func(a, b port.ChannelRecord) int {
		return cmp.Compare(a.Channel.ID, b.Channel.ID)
	})
}

func (t *tx) UpdateChannel(_ context.Context, rec port.ChannelRecord) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.channels[rec.Channel.ID]
	if !ok {
		return port.ErrNotFound
	}

	if rec.Channel.Spec == nil || rec.Channel.Spec.Kind() != stored.Channel.Spec.Kind() {
		return fmt.Errorf("memrepo: update of channel %s with a spec of another kind than %s", rec.Channel.ID, stored.Channel.Spec.Kind())
	}

	rec.Owner, rec.Cursor = stored.Owner, stored.Cursor
	rec.Channel.Bot, rec.Channel.CreatedAt = stored.Channel.Bot, stored.Channel.CreatedAt

	switch {
	case d.checkChannel(rec) != nil:
		return d.checkChannel(rec)
	case d.channelTaken(rec):
		return port.ErrConflict
	default:
		d.channels[rec.Channel.ID] = rec

		return nil
	}
}

func (t *tx) SetChannelCursor(_ context.Context, id port.ChannelID, cursor string) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	rec, ok := d.channels[id]
	if !ok {
		return port.ErrNotFound
	}

	rec.Cursor = cursor
	d.channels[id] = rec

	return nil
}

func (t *tx) DeleteChannel(_ context.Context, id port.ChannelID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.channels, id):
		return port.ErrNotFound
	default:
		delete(d.channels, id)

		for mid, m := range d.inbox {
			if m.Channel == id {
				delete(d.inbox, mid)
			}
		}

		return nil
	}
}

func (t *tx) ReceiveChannelMessage(_ context.Context, m port.ChannelMessage) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	ch, ok := d.channels[m.Channel]

	switch {
	case !ok:
		return fmt.Errorf("memrepo: message %s names channel %s, which is not stored", m.ID, m.Channel)
	case m.Task != "":
		return fmt.Errorf("memrepo: received message %s names a task", m.ID)
	case m.Check(ch.Channel.Spec.Kind()) != nil:
		return fmt.Errorf("memrepo: %w", m.Check(ch.Channel.Spec.Kind()))
	}

	if err := d.admitChannelMessage(m); err != nil {
		return err
	}

	d.inbox[m.ID] = m

	return nil
}

// admitChannelMessage refuses m as dal's does.
func (d *data) admitChannelMessage(m port.ChannelMessage) error {
	waiting := 0

	for id, other := range d.inbox {
		if id == m.ID || other.Channel == m.Channel && other.ExternalID == m.ExternalID {
			return port.ErrConflict
		}

		if other.Channel == m.Channel && other.Task == "" {
			waiting++
		}
	}

	if waiting >= port.MaxWaitingChannelMessages {
		return port.ErrRateLimited
	}

	return nil
}

func (t *tx) WaitingChannelMessages(_ context.Context, bot port.BotID) ([]port.ChannelMessage, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var msgs []port.ChannelMessage
	for _, m := range d.inbox {
		if m.Task == "" && d.channels[m.Channel].Channel.Bot == bot {
			msgs = append(msgs, m)
		}
	}

	slices.SortFunc(msgs, func(a, b port.ChannelMessage) int {
		return cmp.Or(a.ReceivedAt.Compare(b.ReceivedAt), cmp.Compare(a.ID, b.ID))
	})

	return msgs, nil
}

func (t *tx) TakeUpChannelMessage(_ context.Context, id port.ChannelMessageID, task port.TaskID) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	m, ok := d.inbox[id]
	if !ok {
		return port.ErrNotFound
	}

	if m.Task != "" || d.answers(task) {
		return port.ErrConflict
	}

	if rec, ok := d.tasks[task]; !ok || rec.Bot != d.channels[m.Channel].Channel.Bot {
		return fmt.Errorf("memrepo: task %s is not a stored task of the bot of channel %s", task, m.Channel)
	}

	m.Task = task
	d.inbox[id] = m

	return nil
}

// answers reports whether task took up a message.
func (d *data) answers(task port.TaskID) bool {
	for _, m := range d.inbox {
		if m.Task == task {
			return true
		}
	}

	return false
}

func (t *tx) ChannelMessageOfTask(_ context.Context, task port.TaskID) (port.ChannelMessage, error) {
	return lookup(t, func(d *data) (port.ChannelMessage, bool) {
		for _, m := range d.inbox {
			if task != "" && m.Task == task {
				return m, true
			}
		}

		return port.ChannelMessage{}, false
	})
}

func (t *tx) DropChannelMessages(_ context.Context, bot port.BotID, before time.Time) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	n := 0

	for id, m := range d.inbox {
		if m.ReceivedAt.Before(before) && d.channels[m.Channel].Channel.Bot == bot {
			delete(d.inbox, id)

			n++
		}
	}

	return n, nil
}

func (t *tx) CreateXSignIn(_ context.Context, s port.XSignIn) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	bot, ok := d.bots[s.Bot]

	switch {
	case s.Verifier.Validate() != nil:
		return fmt.Errorf("memrepo: the verifier of an X sign-in of %s is not sealed", s.Account)
	case s.Return.Validate() != nil:
		return fmt.Errorf("memrepo: X sign-in of %s returns %q, neither web nor app", s.Account, s.Return)
	case hasKey(d.xSignIns, s.StateHash):
		return port.ErrConflict
	case !ok || bot.Owner != s.Account || !hasKey(d.accounts, s.Account):
		return fmt.Errorf("memrepo: X sign-in names bot %s, which is not a stored bot of %s", s.Bot, s.Account)
	default:
		s.Verifier = slices.Clone(s.Verifier)
		d.xSignIns[s.StateHash] = s

		return nil
	}
}

func (t *tx) TakeXSignIn(_ context.Context, h port.TokenHash) (port.XSignIn, error) {
	d, err := t.live()
	if err != nil {
		return port.XSignIn{}, err
	}

	s, ok := d.xSignIns[h]
	if !ok {
		return port.XSignIn{}, port.ErrNotFound
	}

	delete(d.xSignIns, h)
	s.Verifier = slices.Clone(s.Verifier)

	return s, nil
}

func (t *tx) DropXSignIns(_ context.Context, account port.AccountID, now time.Time) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	maps.DeleteFunc(d.xSignIns, func(_ port.TokenHash, s port.XSignIn) bool { return s.Account == account || !s.ExpiresAt.After(now) })
	maps.DeleteFunc(d.xLandings, func(_ port.AccountID, l port.XLanding) bool { return l.Account == account || !l.ExpiresAt.After(now) })

	return nil
}

func (t *tx) ParkXLanding(_ context.Context, l port.XLanding) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	bot, ok := d.bots[l.Bot]

	switch {
	case !ok || bot.Owner != l.Account || !hasKey(d.accounts, l.Account):
		return fmt.Errorf("memrepo: X landing names bot %s, which is not a stored bot of %s", l.Bot, l.Account)
	case slices.ContainsFunc(slices.Collect(maps.Values(d.xLandings)), func(o port.XLanding) bool { return o.StateHash == l.StateHash && o.Account != l.Account }):
		return port.ErrConflict
	default:
		d.xLandings[l.Account] = l

		return nil
	}
}

func (t *tx) TakeXLanding(_ context.Context, h port.TokenHash) (port.XLanding, error) {
	d, err := t.live()
	if err != nil {
		return port.XLanding{}, err
	}

	for account, l := range d.xLandings {
		if l.StateHash == h {
			delete(d.xLandings, account)

			return l, nil
		}
	}

	return port.XLanding{}, port.ErrNotFound
}

func (t *tx) XMentionsCursor(context.Context) (string, error) {
	return lookup(t, func(d *data) (string, bool) { return d.xSince, d.xSince != "" })
}

func (t *tx) SetXMentionsCursor(_ context.Context, postID string) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case (port.ChannelAddress{Conversation: postID}).Validate(port.ChannelX) != nil:
		return fmt.Errorf("memrepo: X mentions cursor %q is not a token", postID)
	default:
		d.xSince = postID

		return nil
	}
}
