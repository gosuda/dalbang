package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// errRaced marks a task created at the same time as another for the same
// bot; the post goes again and joins that one.
var errRaced = errors.New("another message started a task at the same time")

func (a *agent) PostMessage(ctx context.Context, p port.Principal, bot port.BotID, msg port.ChatMessage) (port.TaskID, error) {
	if err := msg.Validate(); err != nil {
		return "", fmt.Errorf("post message: %w", err)
	}

	task, err := a.send(ctx, p, post{bot: bot, text: msg.Text, actor: sessionStream(p.SessionID), origin: port.OriginChat})
	if err != nil {
		return "", fmt.Errorf("post message: %w", err)
	}

	return task, nil
}

// send delivers po to p's bot and returns the task it joined or started.
func (a *agent) send(ctx context.Context, p port.Principal, po post) (port.TaskID, error) {
	for {
		task, delivered, err := a.deliver(ctx, p, po)
		if err != nil || delivered {
			return task, err
		}
	}
}

// post is a message to a bot. origin is what started it, and so what a
// task it starts is.
type post struct {
	bot    port.BotID
	text   string
	actor  string
	origin port.TaskOrigin
}

// deliver makes one try at po: it starts a task with it, or hands it to the
// bot's open task. It reports false when the post must go again, because a
// task started or ended at the same time.
func (a *agent) deliver(ctx context.Context, p port.Principal, po post) (port.TaskID, bool, error) {
	task, created, err := a.openOrCreate(ctx, p, po)

	switch {
	case errors.Is(err, errRaced):
		return "", false, nil
	case err != nil:
		return "", false, err
	case created:
		return task, true, a.start(ctx, po.bot, task)
	}

	joined, err := a.join(ctx, task, po)

	return task, joined, err
}

// openOrCreate returns the bot's task that has not ended, or creates one,
// Idle, that starts with po, and logs the post.
func (a *agent) openOrCreate(ctx context.Context, p port.Principal, po post) (port.TaskID, bool, error) {
	var (
		task    port.TaskID
		created bool
	)

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		b, err := ownedBot(ctx, tx, p, po.bot)
		if err != nil {
			return err
		}

		if b.Status == port.BotArchived {
			return errArchived
		}

		open, err := tx.OpenTask(ctx, po.bot)
		if err == nil {
			task = open.ID

			return nil
		}

		if !errors.Is(err, port.ErrNotFound) {
			return err
		}

		task, created = port.TaskID(rand.Text()), true

		return a.createTask(ctx, tx, task, po)
	})

	return task, created, err
}

func (a *agent) createTask(ctx context.Context, tx port.RepoTx, task port.TaskID, po post) error {
	rec := port.TaskRecord{ID: task, Bot: po.bot, Status: port.TaskStatus{State: port.TaskIdle}, Origin: po.origin, CreatedAt: time.Now()}

	err := tx.CreateTask(ctx, rec)

	switch {
	case errors.Is(err, port.ErrConflict):
		return errRaced
	case err != nil:
		return err
	}

	if err := tx.AppendMessages(ctx, po.bot, userMessage(po.text)); err != nil {
		return err
	}

	return appendEvents(ctx, tx, po.actor, posted(po.bot, task, port.MessageUser, po.text))
}

// start makes sure a runner drives task, waiting out the runner of the
// bot's last task while it ends.
func (a *agent) start(ctx context.Context, bot port.BotID, task port.TaskID) error {
	for {
		r, err := a.runnerFor(bot, task)
		if err != nil {
			return err
		}

		if r.task == task {
			return nil
		}

		if err := r.wait(ctx); err != nil {
			return err
		}
	}
}

// join hands po to the runner of task, open in storage, for its next model
// call. It reports false when the task ended first, so the post goes again.
func (a *agent) join(ctx context.Context, task port.TaskID, po post) (bool, error) {
	r, err := a.runnerFor(po.bot, task)
	if err != nil {
		return false, err
	}

	if r.task == task {
		joined, err := r.join(ctx, po)
		if err != nil || joined {
			return joined, err
		}
	}

	return false, r.wait(ctx)
}

func userMessage(text string) port.Message {
	return port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: text}}}
}

func posted(bot port.BotID, task port.TaskID, from port.MessageRole, text string) fact {
	return fact{botStream(bot), port.MessagePosted{Task: task, From: from, Text: text}}
}

func (a *agent) StopTask(ctx context.Context, p port.Principal, task port.TaskID) error {
	var rec port.TaskRecord

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, _, err = ownedTask(ctx, tx, p, task)

		return err
	})
	if err != nil {
		return fmt.Errorf("stop task: %w", err)
	}

	if rec.Status.State.Ended() {
		return nil
	}

	if err := a.stop(ctx, rec.Bot, task, sessionStream(p.SessionID)); err != nil {
		return fmt.Errorf("stop task: %w", err)
	}

	return nil
}

// stop has the runner of task, started for it when none runs, end it as
// stopped, and returns once that is logged. A runner given a task that has
// ended exits at once.
func (a *agent) stop(ctx context.Context, bot port.BotID, task port.TaskID, actor string) error {
	for {
		r, err := a.runnerFor(bot, task)
		if err != nil {
			return err
		}

		if r.task == task {
			r.stop(actor)

			if err := r.wait(ctx); err != nil {
				return err
			}

			return a.checkEnded(ctx, task)
		}

		if err := r.wait(ctx); err != nil {
			return err
		}
	}
}

// checkEnded fails when task has not ended, as when the end of a stop could
// not be stored.
func (a *agent) checkEnded(ctx context.Context, task port.TaskID) error {
	return a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.Task(ctx, task)
		if err == nil && !rec.Status.State.Ended() {
			err = fmt.Errorf("the task is still %s: the stop could not be stored", rec.Status.State)
		}

		return err
	})
}

func (a *agent) WatchBot(ctx context.Context, p port.Principal, from port.BotCursor, send func(port.Event) error) error {
	if err := a.computers.lives.check(p); err != nil {
		return fmt.Errorf("watch bot: %w", err)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	defer a.computers.lives.onEnd(p, func() { cancel(errSessionEnded) })()

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		_, err := ownedBot(ctx, tx, p, from.Bot)

		return err
	})
	if err != nil {
		return fmt.Errorf("watch bot: %w", err)
	}

	stream, after := botStream(from.Bot), from.After

	for {
		rang := a.bell.wait()

		var full bool

		after, full, err = a.sendEvents(ctx, stream, after, send)
		if err != nil {
			return err
		}

		if full {
			continue
		}

		select {
		case <-rang:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// sendEvents sends the events of stream in the next page after after, and
// returns the Seq it read up to and whether the page was full.
func (a *agent) sendEvents(ctx context.Context, stream string, after int64, send func(port.Event) error) (int64, bool, error) {
	var events []port.Event

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		events, err = tx.StreamEvents(ctx, stream, after, watchPage)

		return err
	})
	if err != nil {
		return after, false, fmt.Errorf("watch bot: %w", err)
	}

	for _, e := range events {
		after = e.Seq

		if err := send(e); err != nil {
			return after, false, err
		}
	}

	return after, len(events) == watchPage, nil
}

// watchPage is how many events WatchBot reads at a time.
const watchPage = 256
