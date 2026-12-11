package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	// sweepEvery is how often the retention sweep runs: the policy counts
	// in days.
	sweepEvery = 24 * time.Hour
	// blobGrace is how long a blob nothing names outlives its put: a use
	// case names the blob it put within one request. A task's calls make
	// blobs it names only when the step ends, so the task holds them
	// (port.BlobHoldStore), whatever their age, until it ends.
	blobGrace = 24 * time.Hour
)

// Retention sweeps the messages retention of every team whose policy sets
// one, once a day from Start until Stop.
type Retention struct {
	repo port.Repo
	// exported is whether the telemetry export reads the event log, so no
	// event goes before the export cursor has passed it.
	exported bool
	stop     context.CancelFunc
	work     sync.WaitGroup
}

// NewRetention returns a sweep on repo. exported says whether the telemetry
// export reads the event log.
func NewRetention(repo port.Repo, exported bool) *Retention {
	return &Retention{repo: repo, exported: exported}
}

// Start sweeps now and then every day until Stop. It keeps none of ctx's
// cancellation, only its values, since the sweep lives until Stop.
func (r *Retention) Start(ctx context.Context) {
	ctx, r.stop = context.WithCancel(context.WithoutCancel(ctx))

	r.work.Go(func() {
		daily := time.NewTicker(sweepEvery)
		defer daily.Stop()

		for {
			if err := r.Sweep(ctx, time.Now()); err != nil {
				slog.ErrorContext(ctx, "the retention sweep failed; the next one tries again", "error", err)
			}

			select {
			case <-ctx.Done():
				return
			case <-daily.C:
			}
		}
	})
}

// Stop ends the sweeps Start began and waits for one under way, so storage
// can close after it. A server that failed before Start stops none.
func (r *Retention) Stop() {
	if r.stop == nil {
		return
	}

	r.stop()
	r.work.Wait()
}

// Sweep applies at now each team's messages retention, then sweeps the
// blobs nothing names any more and the sign-ins that lapsed, which an
// abandoned single sign-on would otherwise leave stored for good. A team
// whose sweep fails leaves the others swept.
func (r *Retention) Sweep(ctx context.Context, now time.Time) error {
	var teams []port.Team

	if err := r.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		teams, err = tx.Teams(ctx)

		return err
	}); err != nil {
		return fmt.Errorf("sweep retention: %w", err)
	}

	var errs []error
	swept := false

	for _, team := range teams {
		days := team.Policy.Retention.MessagesDays
		if days == 0 {
			continue
		}

		swept = true
		before := now.Add(-time.Duration(days) * 24 * time.Hour)

		if err := r.sweepTeam(ctx, team.ID, before); err != nil {
			errs = append(errs, fmt.Errorf("sweep the messages of team %s: %w", team.ID, err))
		}
	}

	if swept {
		errs = append(errs, r.sweepBlobs(ctx, now))
	}

	errs = append(errs, r.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		_, err := tx.DropLapsedSignIns(ctx, now)

		return err
	}))

	return errors.Join(errs...)
}

// reach is what one team's sweep may drop: what was appended or happened
// before before, and of the events, only those up to Seq upTo.
type reach struct {
	before time.Time
	upTo   int64
}

// sweepTeam sweeps every bot of every member of team, chats with Team Bots
// included, each in a transaction of its own, so the sweep holds storage no
// longer than one bot's turn reads its transcript; then it logs what it
// dropped on the team's stream, what the bots before a failing one dropped
// included, since those drops have committed.
func (r *Retention) sweepTeam(ctx context.Context, team port.TeamID, before time.Time) error {
	var (
		members []port.Membership
		in      = reach{before: before}
	)

	if err := r.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error
		if in.upTo, err = r.exportedUpTo(ctx, tx); err != nil {
			return err
		}

		members, err = tx.Members(ctx, team)

		return err
	}); err != nil {
		return err
	}

	var (
		done   port.RetentionSwept
		failed error
	)

	for _, m := range members {
		swept, err := r.sweepMember(ctx, m.Account, in)
		done.Messages += swept.Messages
		done.Events += swept.Events

		if err != nil {
			failed = fmt.Errorf("member %s: %w", m.Account, err)

			break
		}
	}

	if done.Messages == 0 && done.Events == 0 {
		return failed
	}

	return errors.Join(failed, r.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return appendEvents(ctx, tx, instanceStream, fact{port.TeamStream(team), done})
	}))
}

// exportedUpTo returns the Seq up to which events may go: the export
// cursor when the export reads the log, and any otherwise.
func (r *Retention) exportedUpTo(ctx context.Context, tx port.RepoTx) (int64, error) {
	if !r.exported {
		return math.MaxInt64, nil
	}

	return tx.ExportCursor(ctx)
}

// sweepMember sweeps each of account's bots, then forgets the images of
// account's that only dropped messages named.
func (r *Retention) sweepMember(ctx context.Context, account port.AccountID, in reach) (port.RetentionSwept, error) {
	var (
		done port.RetentionSwept
		bots []port.Bot
	)

	if err := r.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		bots, err = tx.Bots(ctx, account)

		return err
	}); err != nil {
		return done, err
	}

	for _, b := range bots {
		var messages, events int

		err := r.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
			var err error

			messages, events, err = sweepBot(ctx, tx, b.ID, in)

			return err
		})
		if err != nil {
			return done, fmt.Errorf("bot %s: %w", b.ID, err)
		}

		done.Messages += messages
		done.Events += events
	}

	err := r.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		_, err := tx.DropOldImages(ctx, account, in.before)

		return err
	})

	return done, err
}

// sweepBot drops what TranscriptCut allows of bot's transcript, bot's events
// within in, the messages its channels received before in.before, which keep
// the senders and texts the transcript holds a copy of, and the attentions of
// bot's that ended before in, which hold the words of its answers and cards,
// and returns how many messages and events it dropped, those channel messages
// among the messages. It skips a bot with an open task, whose runner reads the
// transcript. A cut that drops outside content keeps the bot tainted, since
// what it keeps may repeat that content (Invariant 5).
func sweepBot(ctx context.Context, tx port.RepoTx, bot port.BotID, in reach) (messages, events int, err error) {
	switch _, err := tx.OpenTask(ctx, bot); {
	case err == nil:
		return 0, 0, nil
	case !errors.Is(err, port.ErrNotFound):
		return 0, 0, err
	}

	if messages, err = cutTranscript(ctx, tx, bot, in.before); err != nil {
		return 0, 0, err
	}

	if events, err = tx.DropStreamEvents(ctx, botStream(bot), in.before, in.upTo); err != nil {
		return 0, 0, err
	}

	received, err := tx.DropChannelMessages(ctx, bot, in.before)
	if err != nil {
		return 0, 0, err
	}

	_, err = tx.DropAttentions(ctx, bot, in.before)

	return messages + received, events, err
}

// cutTranscript drops what TranscriptCut allows of bot's transcript, and
// returns how many messages it dropped. It decodes the transcript only when
// its first message was appended before before.
func cutTranscript(ctx context.Context, tx port.RepoTx, bot port.BotID, before time.Time) (int, error) {
	appended, err := tx.TranscriptAppendTimes(ctx, bot)
	if err != nil || len(appended) == 0 || !appended[0].Before(before) {
		return 0, err
	}

	transcript, err := tx.Transcript(ctx, bot)
	if err != nil {
		return 0, err
	}

	n := port.TranscriptCut(transcript, appended, before)
	if n == 0 {
		return 0, nil
	}

	if readsOutside(transcript[:n]) {
		if err := tx.KeepTaint(ctx, bot); err != nil {
			return 0, err
		}
	}

	return n, tx.DropTranscriptPrefix(ctx, bot, n)
}

// sweepBlobs deletes the blobs nothing names that were put before blobGrace
// ago, but those a task that has not ended holds.
func (r *Retention) sweepBlobs(ctx context.Context, now time.Time) error {
	if _, err := r.repo.SweepBlobs(ctx, now.Add(-blobGrace)); err != nil {
		return fmt.Errorf("sweep blobs: %w", err)
	}

	return nil
}
