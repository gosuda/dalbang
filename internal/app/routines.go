package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var (
	_ port.Routines    = (*App)(nil)
	_ port.RoutineRuns = (*App)(nil)
)

var (
	// errNoWeb refuses a page watch on a server that fetches no pages.
	errNoWeb = fmt.Errorf("the server fetches no pages, so it cannot watch one: %w", port.ErrUnavailable)
	// errNoMail refuses an email trigger on a server that reads no mail.
	errNoMail = fmt.Errorf("the server reads no mail: %w", port.ErrUnavailable)
)

func (a *agent) ListRoutines(ctx context.Context, p port.Principal, bot port.BotID) ([]port.Routine, error) {
	var routines []port.Routine

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := ownedBot(ctx, tx, p, bot); err != nil {
			return err
		}

		var err error

		routines, err = tx.Routines(ctx, bot)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list routines: %w", err)
	}

	return routines, nil
}

func (a *agent) CreateRoutine(ctx context.Context, p port.Principal, bot port.BotID, in port.RoutineInput) (port.Routine, []port.WebhookKey, error) {
	if err := in.Validate(); err != nil {
		return port.Routine{}, nil, fmt.Errorf("create routine: %w", err)
	}

	now := time.Now()
	r := port.Routine{ID: port.RoutineID(rand.Text()), Bot: bot, Name: in.Name, Instructions: in.Instructions, CreatedAt: now, UpdatedAt: now}

	var keys []port.WebhookKey

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		b, err := changeableBot(ctx, tx, p, bot)
		if err != nil {
			return err
		}

		existing, err := tx.Routines(ctx, bot)
		if err != nil {
			return err
		}

		if err := port.CheckRoutineCount(len(existing)); err != nil {
			return err
		}

		if r.Triggers, keys, err = a.triggersOf(ctx, tx, draft{routine: r, owner: b.Owner}, in.Triggers); err != nil {
			return err
		}

		if in.Paused {
			r.Paused = port.PausedByOwner
		}

		return tx.CreateRoutine(ctx, r)
	})
	if err != nil {
		return port.Routine{}, nil, fmt.Errorf("create routine: %w", err)
	}

	a.watch.plan(ctx, nil, r)

	return r, keys, nil
}

func (a *agent) UpdateRoutine(ctx context.Context, p port.Principal, id port.RoutineID, in port.RoutineInput) (port.Routine, []port.WebhookKey, error) {
	if err := in.Validate(); err != nil {
		return port.Routine{}, nil, fmt.Errorf("update routine: %w", err)
	}

	var (
		r    port.Routine
		old  []port.Trigger
		keys []port.WebhookKey
	)

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var (
			b   port.Bot
			err error
		)

		if r, b, err = ownedRoutine(ctx, tx, p, id); err != nil {
			return err
		}

		if b.Status == port.BotArchived {
			return errArchived
		}

		old = r.Triggers
		r.Name, r.Instructions, r.UpdatedAt = in.Name, in.Instructions, time.Now()

		if r.Triggers, keys, err = a.triggersOf(ctx, tx, draft{routine: r, owner: b.Owner}, in.Triggers); err != nil {
			return err
		}

		paused := r.Paused
		r.Paused = ""

		if in.Paused {
			r.Paused = port.PausedByOwner
		}

		if err := tx.UpdateRoutine(ctx, r); err != nil {
			return err
		}

		if paused == r.Paused {
			return nil
		}

		return a.logPaused(ctx, tx, sessionStream(p.SessionID), r)
	})
	if err != nil {
		return port.Routine{}, nil, fmt.Errorf("update routine: %w", err)
	}

	a.watch.plan(ctx, old, r)

	return r, keys, nil
}

func (a *agent) DeleteRoutine(ctx context.Context, p port.Principal, id port.RoutineID) error {
	var r port.Routine

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var (
			b   port.Bot
			err error
		)

		if r, b, err = ownedRoutine(ctx, tx, p, id); err != nil {
			return err
		}

		if b.Status == port.BotArchived {
			return errArchived
		}

		if err := tx.DeleteRoutine(ctx, id); err != nil {
			return err
		}

		ended, err := resolve(ctx, tx, about{bot: r.Bot, kind: port.AttentionRoutinePaused, subject: string(id)})
		if err != nil {
			return err
		}

		return appendEvents(ctx, tx, sessionStream(p.SessionID), ended...)
	})
	if err != nil {
		return fmt.Errorf("delete routine: %w", err)
	}

	a.watch.drop(ctx, r.Triggers)

	return nil
}

// changeableBot returns p's bot id, failing as ownedBot does, and with
// errArchived for an archived one, whose routines do not change.
func changeableBot(ctx context.Context, tx port.RepoTx, p port.Principal, id port.BotID) (port.Bot, error) {
	b, err := ownedBot(ctx, tx, p, id)
	if err == nil && b.Status == port.BotArchived {
		err = errArchived
	}

	return b, err
}

// ownedRoutine returns p's routine id with its bot, and fails with
// ErrNotFound for another account's, as ownedBot does.
func ownedRoutine(ctx context.Context, tx port.RepoTx, p port.Principal, id port.RoutineID) (port.Routine, port.Bot, error) {
	r, err := tx.Routine(ctx, id)
	if err != nil {
		return port.Routine{}, port.Bot{}, err
	}

	b, err := ownedBot(ctx, tx, p, r.Bot)
	if err != nil {
		return port.Routine{}, port.Bot{}, fmt.Errorf("routine %s: %w", id, port.ErrNotFound)
	}

	return r, b, nil
}

// draft is a routine being saved: the routine as stored, or as it will be
// when new, and the owner of its bot.
type draft struct {
	routine port.Routine
	owner   port.AccountID
}

// triggersOf returns the triggers ins make of d's routine, with the keys of
// the webhook triggers it makes.
func (a *agent) triggersOf(ctx context.Context, tx port.RepoTx, d draft, ins []port.TriggerInput) ([]port.Trigger, []port.WebhookKey, error) {
	triggers := make([]port.Trigger, 0, len(ins))

	var keys []port.WebhookKey

	for _, in := range ins {
		t, key, err := d.trigger(in)
		if err != nil {
			return nil, nil, err
		}

		if err := a.checkTrigger(ctx, tx, d, t.Spec); err != nil {
			return nil, nil, err
		}

		if key != nil {
			keys = append(keys, *key)
		}

		triggers = append(triggers, t)
	}

	return triggers, keys, nil
}

// trigger returns the trigger in makes, and the key of a new webhook. A
// trigger without an ID is new. One named by ID keeps its kind, its webhook
// key, and its cursor while its spec stays the same; a schedule keeps its
// cursor whatever its rule, since the cursor marks the last time it fired.
func (d draft) trigger(in port.TriggerInput) (port.Trigger, *port.WebhookKey, error) {
	if in.ID == "" {
		t := port.Trigger{ID: port.TriggerID(rand.Text()), Spec: in.Spec}
		if _, ok := in.Spec.(port.WebhookTrigger); !ok {
			return t, nil, nil
		}

		key, hash := newToken()
		t.Spec = port.WebhookTrigger{KeyHash: hash}

		return t, &port.WebhookKey{Trigger: t.ID, Key: key}, nil
	}

	i := slices.IndexFunc(d.routine.Triggers, func(old port.Trigger) bool { return old.ID == in.ID })
	if i < 0 {
		return port.Trigger{}, nil, &port.InvalidError{Field: "trigger.id", Reason: "must name a trigger the routine has"}
	}

	old := d.routine.Triggers[i]

	switch {
	case old.Spec.Kind() != in.Spec.Kind():
		return port.Trigger{}, nil, &port.InvalidError{Field: "trigger.kind", Reason: "a trigger keeps its kind: remove it and add a new one"}
	case old.Spec.Kind() == port.TriggerWebhook:
		return old, nil, nil
	case old.Spec == in.Spec, old.Spec.Kind() == port.TriggerSchedule:
		return port.Trigger{ID: old.ID, Spec: in.Spec, Cursor: old.Cursor}, nil, nil
	default:
		return port.Trigger{ID: old.ID, Spec: in.Spec}, nil, nil
	}
}

// checkTrigger checks what Validate cannot: that the scheduler reads a
// schedule, that the server can fetch a page, and that an email trigger's
// mailbox is a login of d's owner for its host on a server that reads mail.
func (a *agent) checkTrigger(ctx context.Context, tx port.RepoTx, d draft, spec port.TriggerSpec) error {
	switch s := spec.(type) {
	case port.ScheduleTrigger:
		_, err := readSchedule(s, d.routine.CreatedAt, time.Now())

		return err
	case port.PageWatchTrigger:
		if a.web == nil {
			return errNoWeb
		}
	case port.EmailTrigger:
		return a.checkMailbox(ctx, tx, d, s)
	}

	return nil
}

func (a *agent) checkMailbox(ctx context.Context, tx port.RepoTx, d draft, s port.EmailTrigger) error {
	switch {
	case a.keys.server == nil:
		return errNoVault
	case a.mail == nil:
		return errNoMail
	}

	_, _, err := a.keys.mailboxLogin(ctx, tx, d.owner, s)

	switch {
	case errors.Is(err, errNotMailbox):
		return &port.InvalidError{Field: "trigger.mailbox_item", Reason: "must be a login vault item of yours whose origins list https://" + s.Host}
	case errors.Is(err, errUnmaskable):
		return &port.InvalidError{Field: "trigger.mailbox_item", Reason: fmt.Sprintf("must hold a password of at least %d bytes; a shorter one is too short to keep out of the bot's view", port.MinMaskedBytes)}
	default:
		return err
	}
}

func pauseChanged(r port.Routine) fact {
	return fact{botStream(r.Bot), port.RoutinePauseChanged{Routine: r.ID, Paused: r.Paused}}
}
