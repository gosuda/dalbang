package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// computerSweepEvery is how often the computers' retention pass runs: the
// policy counts its periods in days.
const computerSweepEvery = 24 * time.Hour

// errKept stops a retention destroy that the owner's policy does not call
// for, or that an open task forbids.
var errKept = errors.New("the retention policy keeps the computer")

// StartComputerRetention runs the computers' retention pass now and then
// every computerSweepEvery, until ctx ends or the shutdown begins. Each pass
// destroys, with its files, the computer of every member of a team whose
// policy sets Retention.ComputersDays, once that period has passed since
// any of the member's bots last started a task and since the computer last
// changed state, and never while a task of the member's is open. A server
// without a computer backend runs no pass.
func (a *App) StartComputerRetention(ctx context.Context) {
	a.computers.startRetention(ctx)
}

func (c *computers) startRetention(ctx context.Context) {
	if c.backend() != nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closing {
		return
	}

	c.work.Go(func() { c.sweepEveryDay(ctx) })
}

func (c *computers) sweepEveryDay(ctx context.Context) {
	tick := time.NewTicker(computerSweepEvery)
	defer tick.Stop()

	for {
		c.sweep(ctx)

		select {
		case <-tick.C:
		case <-c.stopping:
			return
		case <-ctx.Done():
			return
		}
	}
}

// sweep runs one retention pass over every stored computer that can be
// destroyed. A computer it cannot judge or destroy waits for the next pass.
func (c *computers) sweep(ctx context.Context) {
	var records []port.ComputerRecord

	err := c.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		records, err = tx.Computers(ctx)

		return err
	})
	if err != nil {
		slog.ErrorContext(ctx, "the computers' retention pass could not list the computers", "err", err)

		return
	}

	for _, rec := range records {
		if !destroyable(rec.Status.State) {
			continue
		}

		_, err := c.change(ctx, rec.Owner, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
			return m.destroyIfDue(ctx)
		})

		switch {
		case errors.Is(err, errShuttingDown):
			return
		case err != nil:
			slog.ErrorContext(ctx, "the computers' retention pass could not judge or destroy a computer", "owner", rec.Owner, "err", err)
		}
	}
}

// destroyIfDue destroys m's computer when its owner's policy no longer keeps
// it. The judgement and the Destroyed record share one transaction, so no
// task opens between them; the turn, held from there to the end, keeps any
// wake waiting until the volumes are gone. A step that fails after the
// record leaves the rest to the next wake, which deletes the volumes before
// it provisions a new computer.
func (m *machine) destroyIfDue(ctx context.Context) (port.ComputerStatus, error) {
	rec, err := m.settle(ctx)
	if err != nil {
		return port.ComputerStatus{}, err
	}

	if !destroyable(rec.Status.State) {
		return rec.Status, nil
	}

	destroyed, err := m.move(ctx, rec, transition{
		to:    to(port.StateDestroyed),
		cause: port.CauseRetention,
		actor: instanceStream,
		guard: func(ctx context.Context, tx port.RepoTx) ([]fact, error) {
			return retentionDue(ctx, tx, rec, time.Now())
		},
	})

	switch {
	case errors.Is(err, errKept):
		return rec.Status, nil
	case err != nil:
		return port.ComputerStatus{}, err
	}

	comp, holder := m.leaveReady(ctx, leaveNow)
	stopQuietly(ctx, m.owner, comp)
	m.discardQuietly(ctx, rec.Checkpoint)

	if err := m.c.host.DestroyVolumes(ctx, m.owner); err != nil {
		slog.ErrorContext(ctx, "a destroyed computer's files could not be deleted; its next wake deletes them first", "owner", m.owner, "err", err)
	}

	if also := m.humanChanged(holder); len(also) > 0 {
		err := m.c.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
			return appendEvents(ctx, tx, instanceStream, also...)
		})
		if err != nil {
			slog.ErrorContext(ctx, "the end of a person's screen control could not be logged", "owner", m.owner, "err", err)
		}
	}

	return destroyed.Status, nil
}

// destroyable reports whether a computer in state s can be destroyed.
func destroyable(s port.ComputerState) bool {
	return port.CheckTransition(s, to(port.StateDestroyed)) == nil
}

// retentionDue decides, in tx, whether the retention policy of rec's
// owner's team calls for destroying rec's computer at now: the team sets
// ComputersDays, that period has passed since the computer was last used,
// and no task of the owner's is open. It returns the team's retention.swept
// fact, errKept, or a storage failure.
func retentionDue(ctx context.Context, tx port.RepoTx, rec port.ComputerRecord, now time.Time) ([]fact, error) {
	team, days, err := computersDays(ctx, tx, rec.Owner)
	if err != nil {
		return nil, err
	}

	used, err := lastUse(ctx, tx, rec)
	if err != nil {
		return nil, err
	}

	if now.Sub(used) < time.Duration(days)*24*time.Hour {
		return nil, errKept
	}

	open, err := hasOpenTask(ctx, tx, rec.Owner)

	switch {
	case err != nil:
		return nil, err
	case open:
		return nil, errKept
	}

	return []fact{{port.TeamStream(team), port.RetentionSwept{Computers: []port.AccountID{rec.Owner}}}}, nil
}

// computersDays returns owner's team and the ComputersDays of its policy,
// or errKept when owner is in no team or the policy keeps computers.
func computersDays(ctx context.Context, tx port.RepoTx, owner port.AccountID) (port.TeamID, int, error) {
	member, err := tx.Membership(ctx, owner)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return "", 0, errKept
	case err != nil:
		return "", 0, err
	}

	team, err := tx.Team(ctx, member.Team)

	switch {
	case err != nil:
		return "", 0, err
	case team.Policy.Retention.ComputersDays == 0:
		return "", 0, errKept
	default:
		return team.ID, team.Policy.Retention.ComputersDays, nil
	}
}

// lastUse is when rec's computer was last used: the later of its last
// change of state and the latest start of a task of its owner's bots.
func lastUse(ctx context.Context, tx port.RepoTx, rec port.ComputerRecord) (time.Time, error) {
	started, err := tx.LastTaskStart(ctx, rec.Owner)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return rec.Status.Since, nil
	case err != nil:
		return time.Time{}, err
	case started.After(rec.Status.Since):
		return started, nil
	default:
		return rec.Status.Since, nil
	}
}

// hasOpenTask reports whether a bot of owner's, a chat with a Team Bot
// included, has a task that has not ended.
func hasOpenTask(ctx context.Context, tx port.RepoTx, owner port.AccountID) (bool, error) {
	bots, err := tx.Bots(ctx, owner)
	if err != nil {
		return false, err
	}

	for _, b := range bots {
		_, err := tx.OpenTask(ctx, b.ID)

		switch {
		case err == nil:
			return true, nil
		case !errors.Is(err, port.ErrNotFound):
			return false, err
		}
	}

	return false, nil
}
