package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

var _ port.Attentions = (*App)(nil)

// notice is what an attention says: its kind, the ID of its subject, its
// title, which title gives from the bot's name, its body, and when its
// subject lapses by itself, zero when it does not.
type notice struct {
	kind    port.AttentionKind
	subject string
	title   func(botName string) string
	body    string
	lapses  time.Time
}

// raise stores an open attention of bot's that says n, its title and body
// scrubbed of the owner's vault values and then cut to fit, and returns
// attention.raised to log in the same transaction. It runs in agent.tx,
// whose ring after the commit wakes the escalator to plan the new
// attention's next rung.
func (a *agent) raise(ctx context.Context, tx port.RepoTx, bot port.BotID, n notice) (fact, error) {
	b, err := tx.Bot(ctx, bot)
	if err != nil {
		return fact{}, err
	}

	kind, subject := n.kind, n.subject
	words, text := n.title(b.Name), n.body

	// A vault the server cannot open, as after its identity changed, gives
	// no scrubber; the attention then carries only the server's own words,
	// since the bot's could hold a value it cannot mask, and what it
	// reports, such as the run that failed on that vault, is still kept.
	s, err := a.keys.ownerScrubber(ctx, tx, b.Owner)

	switch {
	case errors.Is(err, errKeyLocked):
		words, text = lockedTitles[kind], ""
	case err != nil:
		return fact{}, err
	}

	now := time.Now()
	at := port.Attention{
		ID: port.AttentionID(rand.Text()), Bot: bot, Kind: kind, Subject: subject,
		Title: attentionTitle(s, words), Body: attentionBody(s, text),
		Stage: port.StageNotified, RaisedAt: now, LapsesAt: n.lapses, NextAt: a.notices.options.NextAt(kind, port.StageNotified, now, n.lapses),
	}

	if err := tx.CreateAttention(ctx, at); err != nil {
		return fact{}, err
	}

	return fact{botStream(bot), port.AttentionRaised{Attention: at.ID, Kind: kind, Subject: subject, Title: at.Title, Body: at.Body}}, nil
}

// about names open attentions: bot's of kind about subject, or about
// anything when subject is empty.
type about struct {
	bot     port.BotID
	kind    port.AttentionKind
	subject string
}

// resolve ends, as resolved, every open attention of, and returns
// attention.ended of each to log in the same transaction. One that an
// acknowledgement ended first stays as it ended.
func resolve(ctx context.Context, tx port.RepoTx, of about) ([]fact, error) {
	open, err := tx.OpenAttentions(ctx, of.bot)
	if err != nil {
		return nil, err
	}

	var facts []fact

	for _, at := range open {
		if at.Kind != of.kind || of.subject != "" && at.Subject != of.subject {
			continue
		}

		err := tx.EndAttention(ctx, at.ID, port.AttentionEnd{Outcome: port.AttentionResolved, At: time.Now()})

		switch {
		case errors.Is(err, port.ErrConflict):
			continue
		case err != nil:
			return nil, err
		}

		facts = append(facts, fact{botStream(of.bot), port.AttentionEnded{Attention: at.ID, Subject: at.Subject, Outcome: port.AttentionResolved}})
	}

	return facts, nil
}

// AcknowledgeAttention ends the attention in one transaction with its
// event. It changes nothing but the attention: no card, form or question it
// is about (Invariant 3).
func (a *App) AcknowledgeAttention(ctx context.Context, p port.Principal, id port.AttentionID) error {
	err := a.agent.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		at, err := tx.Attention(ctx, id)
		if err != nil {
			return err
		}

		if _, err := ownedBot(ctx, tx, p, at.Bot); err != nil {
			return fmt.Errorf("attention %s: %w", id, port.ErrNotFound)
		}

		if at.End != nil {
			return nil
		}

		err = tx.EndAttention(ctx, id, port.AttentionEnd{Outcome: port.AttentionAcknowledged, At: time.Now(), By: p.SessionID})

		switch {
		case errors.Is(err, port.ErrConflict):
			return nil
		case err != nil:
			return err
		}

		ended := fact{botStream(at.Bot), port.AttentionEnded{Attention: id, Subject: at.Subject, Outcome: port.AttentionAcknowledged}}

		return appendEvents(ctx, tx, sessionStream(p.SessionID), ended)
	})
	if err != nil {
		return fmt.Errorf("acknowledge attention: %w", err)
	}

	return nil
}

// attentionTitle is t scrubbed, then made one line and cut to
// port.MaxAttentionTitleRunes. Scrubbing first keeps a cut from leaving
// the unmasked start of a value.
func attentionTitle(s scrubber, t string) string {
	words := strings.FieldsFunc(strings.ToValidUTF8(s.text(t), string(utf8.RuneError)), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})

	return cutRunes(strings.Join(words, " "), port.MaxAttentionTitleRunes)
}

// attentionBody is b scrubbed, then rid of control characters other than
// newline and tab and cut to port.MaxAttentionBodyRunes.
func attentionBody(s scrubber, b string) string {
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return ' '
		}

		return r
	}, strings.ToValidUTF8(s.text(b), string(utf8.RuneError)))

	return cutRunes(strings.TrimSpace(text), port.MaxAttentionBodyRunes)
}

// cutRunes cuts s to at most n runes, the last an ellipsis when it cut.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}

	return string([]rune(s)[:n-1]) + "…"
}

// The banners of the state table, which a notification's body carries so a
// person can judge it away from the app, and the titles of an owner whose
// vault the server cannot open.
var (
	lockedTitles = map[port.AttentionKind]string{
		port.AttentionApproval:      "A bot needs your approval",
		port.AttentionSecureForm:    "A bot asks for a vault item",
		port.AttentionMCPQuestion:   "An MCP server needs your answer",
		port.AttentionMemoryEntry:   "A bot has a memory entry to approve",
		port.AttentionTaskFailed:    "A bot could not finish",
		port.AttentionRoutinePaused: "A routine is paused",
		port.AttentionRoutineFailed: "A routine failed",
		port.AttentionMessage:       "A bot answered",
	}
	taskFailedBodies = map[port.TaskProblem]string{
		port.ProblemModel:     "The model refused or kept cutting its answer short. Fix: rephrase the request, or choose another model in the bot's settings.",
		port.ProblemComputer:  "The task could not go on without your computer. Fix: recover or wake the computer, then ask again.",
		port.ProblemStepLimit: "The task used every step a task may take. Fix: ask again with a narrower request.",
		port.ProblemBudget:    "This month's token budget is used up. Fix: tasks run again when the month turns in UTC, or when the operator raises the budget.",
		port.ProblemInternal:  "Something went wrong on the server. Fix: ask again; if it repeats, give the operator the time it happened.",
	}
	pausedBodies = map[port.PauseCause]string{
		port.PausedByRunLimit: "Your routines started 300 runs in the last hour. It runs again by itself when the hour's runs fall below that.",
		port.PausedByBudget:   "This month's token budget is used up. It runs again when the month turns in UTC, or when the operator raises the budget.",
	}
)

// raiseTaskFailed raises the attention of rows 11 and 13 to 16 for the
// task, which failed with problem.
func (r *runner) raiseTaskFailed(ctx context.Context, tx port.RepoTx, problem port.TaskProblem) (fact, error) {
	title := func(name string) string { return name + " could not finish" }
	if problem == port.ProblemBudget {
		title = func(name string) string { return name + " stopped: the monthly budget is used up" }
	}

	return r.a.raise(ctx, tx, r.bot, notice{kind: port.AttentionTaskFailed, subject: string(r.task), title: title, body: taskFailedBodies[problem]})
}

// raiseMessage raises the attention of row 20 for an answer of the task's,
// and resolves the unread one it replaces: the title carries the answer's
// first line, the body the rest of its first paragraph.
func (r *runner) raiseMessage(ctx context.Context, tx port.RepoTx, text string) ([]fact, error) {
	replaced, err := resolve(ctx, tx, about{bot: r.bot, kind: port.AttentionMessage})
	if err != nil {
		return nil, err
	}

	paragraph, _, _ := strings.Cut(strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n")), "\n\n")
	first, rest, _ := strings.Cut(paragraph, "\n")

	raised, err := r.a.raise(ctx, tx, r.bot, notice{
		kind: port.AttentionMessage, subject: string(r.task), title: func(name string) string { return name + ": " + first }, body: rest,
	})

	return append(replaced, raised), err
}

// logPaused logs, as actor, routine.pause_changed of routine r, whose pause
// has just changed, with the attention of row 22: it resolves the one an
// earlier pause raised, since that pause ended, and raises one when a limit
// paused r. The end comes before the change, so a device that dismisses
// the earlier pause's notice on it shows the new pause's after.
func (a *agent) logPaused(ctx context.Context, tx port.RepoTx, actor string, r port.Routine) error {
	facts, err := resolve(ctx, tx, about{bot: r.Bot, kind: port.AttentionRoutinePaused, subject: string(r.ID)})
	if err != nil {
		return err
	}

	facts = append(facts, pauseChanged(r))

	if body, byLimit := pausedBodies[r.Paused]; byLimit {
		raised, err := a.raise(ctx, tx, r.Bot, notice{
			kind: port.AttentionRoutinePaused, subject: string(r.ID), title: func(name string) string { return name + ": " + r.Name + " is paused" }, body: body,
		})
		if err != nil {
			return err
		}

		facts = append(facts, raised)
	}

	return appendEvents(ctx, tx, actor, facts...)
}

// routineEnded returns routine.run_finished for run of bot's, and for a
// failed run also the attention of row 23, which names the routine. A run
// outlives the deletion of its routine (port.Routines), so a failed run of a
// routine that is gone raises none: the task's own attention tells the owner.
func (a *agent) routineEnded(ctx context.Context, tx port.RepoTx, bot port.BotID, run port.RoutineRun) ([]fact, error) {
	facts := []fact{runFinished(bot, run)}
	if run.Outcome != port.RunFailed {
		return facts, nil
	}

	r, err := tx.Routine(ctx, run.Routine)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return facts, nil
	case err != nil:
		return nil, err
	}

	var fix string
	if run.Failure != nil {
		fix = "Fix: " + run.Failure.Fix
	}

	raised, err := a.raise(ctx, tx, bot, notice{
		kind: port.AttentionRoutineFailed, subject: string(run.ID), title: func(name string) string { return name + ": " + r.Name + " failed" }, body: fix,
	})

	return append(facts, raised), err
}
