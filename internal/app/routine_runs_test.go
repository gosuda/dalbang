package app_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// TestRoutineRuns_fiveMinuteGap: a routine starts at most one run every
// five minutes, a Test included: a webhook inside the gap is skipped, a
// Test inside it is refused and leaves no run, and the gap's end lets the
// next run start.
func TestRoutineRuns_fiveMinuteGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.model.Script(model.Text("one"), model.Text("two"))
		r, keys := b.createRoutine(webhookOnly("Hook"))

		if _, err := b.app.TestRoutine(t.Context(), b.p, r.ID); err != nil {
			t.Fatalf("TestRoutine: %v", err)
		}

		synctest.Wait()
		time.Sleep(5*time.Minute - time.Second)

		wantSkipped(t, b.fire(keys[0], "early"), port.SkippedForGap)

		if _, err := b.app.TestRoutine(t.Context(), b.p, r.ID); !errors.Is(err, port.ErrRateLimited) {
			t.Errorf("a Test inside the gap: %v, want ErrRateLimited", err)
		}

		time.Sleep(time.Second)
		wantRunning(t, b.fire(keys[0], "on time"))
		synctest.Wait()

		if got := len(b.history(r.ID)); got != 3 {
			t.Errorf("the routine has %d runs, want the Test, the skip and the run", got)
		}
	})
}

// TestRoutineRuns_hourLimitPausesAndResumes: an account's routines start at
// most 300 runs in an hour, across its bots and its deleted routines. The
// next one is skipped, its routine paused for the limit with an event, and
// the routine resumes, with another event, once the hour has passed.
func TestRoutineRuns_hourLimitPausesAndResumes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)

		var keys []port.WebhookKey

		var routines []port.RoutineID

		for i := range 7 {
			bot := b.bot.ID
			if i > 0 {
				nb, err := b.app.CreateBot(t.Context(), b.p, port.BotSettings{Name: fmt.Sprint("Bot ", i), Model: testModel})
				if err != nil {
					t.Fatalf("CreateBot: %v", err)
				}

				bot = nb.ID
			}

			for j := range 50 {
				r, k := b.createRoutineOf(bot, webhookOnly(fmt.Sprintf("Hook %d-%d", i, j)))
				keys, routines = append(keys, k[0]), append(routines, r.ID)
			}
		}

		for i := range 300 {
			b.model.Script(model.Text("done"))
			wantRunning(t, b.fire(keys[i], "go"))
			synctest.Wait()
		}

		if err := b.app.DeleteRoutine(t.Context(), b.p, routines[0]); err != nil {
			t.Fatalf("DeleteRoutine: %v", err)
		}

		limited := routines[300]
		wantSkipped(t, b.fire(keys[300], "one too many"), port.SkippedForRunLimit)

		if got := b.routine(limited).Paused; got != port.PausedByRunLimit {
			t.Errorf("the routine past the limit is paused by %q, want run_limit", got)
		}

		time.Sleep(time.Hour + time.Second)
		b.model.Script(model.Text("done"))
		wantRunning(t, b.fire(keys[300], "an hour later"))

		if got, want := b.pauses(limited), []port.PauseCause{port.PausedByRunLimit, ""}; !equalCauses(got, want) {
			t.Errorf("routine.pause_changed said %q, want %q", got, want)
		}
	})
}

// runEnd is how a run is to end: its outcome, and the cause of its
// failure, empty unless it failed.
type runEnd struct {
	outcome port.RunOutcome
	cause   port.RunFailureCause
}

// wantRunEnd checks that run ended as want, with a fix for a failure, and
// logged its end once.
func wantRunEnd(t *testing.T, b *bots, run port.RoutineRun, want runEnd) {
	t.Helper()

	if run.Outcome != want.outcome || !failedOn(run, want.cause) {
		t.Errorf("the run ended %+v, want %+v and a fix for a failure", run, want)
	}

	ends := payloads[port.RoutineRunFinished](b.rig, port.KindRoutineRunFinished)
	if len(ends) != 1 || ends[0].Run != run.ID || ends[0].Outcome != want.outcome {
		t.Errorf("routine.run_finished is %+v, want one %s for %s", ends, want.outcome, run.ID)
	}
}

// failedOn reports whether run carries a failure with a fix exactly when
// cause is set, and on cause.
func failedOn(run port.RoutineRun, cause port.RunFailureCause) bool {
	if run.Failure == nil {
		return cause == ""
	}

	return run.Failure.Cause == cause && run.Failure.Fix != ""
}

func equalCauses(a, b []port.PauseCause) bool {
	return fmt.Sprint(a) == fmt.Sprint(b)
}

// TestRoutineRuns_budgetPausesAndResumes: once the owner's tokens this month
// reach the budget, a fired routine is skipped and paused for the budget,
// with an event, and a Test is refused; the next month it runs and resumes.
func TestRoutineRuns_budgetPausesAndResumes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Each answer counts 110 tokens: two reach a budget of 200.
		b := newBots(t, nil, 200)
		b.model.Script(model.Text("one"), model.Text("two"))
		b.post("Spend")
		synctest.Wait()
		b.post("Spend more")
		synctest.Wait()

		r, keys := b.createRoutine(webhookOnly("Hook"))
		wantSkipped(t, b.fire(keys[0], "go"), port.SkippedForBudget)

		if got := b.routine(r.ID).Paused; got != port.PausedByBudget {
			t.Errorf("the routine is paused by %q, want budget", got)
		}

		if _, err := b.app.TestRoutine(t.Context(), b.p, r.ID); !errors.Is(err, port.ErrConflict) {
			t.Errorf("a Test over budget: %v, want ErrConflict", err)
		}

		_, end := port.UsageMonth(time.Now())
		time.Sleep(time.Until(end))
		b.model.Script(model.Text("a new month"))
		wantRunning(t, b.fire(keys[0], "go"))

		if got, want := b.pauses(r.ID), []port.PauseCause{port.PausedByBudget, ""}; !equalCauses(got, want) {
			t.Errorf("routine.pause_changed said %q, want %q", got, want)
		}
	})
}

// TestRoutineRuns_busyBotAndOwnerPause: a run starts no task while the bot
// works on one, and none while its owner paused the routine; a Test runs
// paused or not, but not on a busy bot.
func TestRoutineRuns_busyBotAndOwnerPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.model.Script(model.Hold())
		chat := b.post("Think long")
		synctest.Wait()

		in := webhookOnly("Hook")
		r, keys := b.createRoutine(in)
		wantSkipped(t, b.fire(keys[0], "go"), port.SkippedForBusyBot)

		if _, err := b.app.TestRoutine(t.Context(), b.p, r.ID); !errors.Is(err, port.ErrConflict) {
			t.Errorf("a Test on a busy bot: %v, want ErrConflict", err)
		}

		b.stop(chat)

		in.Paused = true
		in.Triggers[0].ID = keys[0].Trigger
		if _, _, err := b.app.UpdateRoutine(t.Context(), b.p, r.ID, in); err != nil {
			t.Fatalf("UpdateRoutine: %v", err)
		}

		time.Sleep(5 * time.Minute)
		wantSkipped(t, b.fire(keys[0], "go"), port.SkippedWhilePaused)

		b.model.Script(model.Text("tested"))
		run, err := b.app.TestRoutine(t.Context(), b.p, r.ID)
		if err != nil || !run.Test {
			t.Fatalf("TestRoutine on a paused routine: %+v, %v; want a Test run", run, err)
		}

		synctest.Wait()

		if got := b.routine(r.ID).Paused; got != port.PausedByOwner {
			t.Errorf("after the Test the routine is paused by %q, want still owner", got)
		}
	})
}

// TestRoutineRun_endsWithItsTask: a run ends as its task does, succeeded,
// stopped or failed with the cause and a fix, and logs the end once.
func TestRoutineRun_endsWithItsTask(t *testing.T) {
	cases := []struct {
		name   string
		answer model.Answer
		stop   bool
		want   port.RunOutcome
		cause  port.RunFailureCause
	}{
		{"answers", model.Text("done"), false, port.RunSucceeded, ""},
		{"is stopped", model.Hold(), true, port.RunStopped, ""},
		{"fails", model.Calls(model.Call("call-1", "fetch", map[string]string{"url": "https://example.com"})), false, port.RunFailed, port.RunFailedBudget},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// One answer of 110 tokens reaches a budget of 100, so a task
				// that goes on after it fails on the budget.
				b := newBots(t, nil, 100)
				b.model.Script(tc.answer)
				r, keys := b.createRoutine(webhookOnly("Hook"))
				run := b.fire(keys[0], "go")
				synctest.Wait()

				if tc.stop {
					b.stop(run.Task)
				}

				wantRunEnd(t, b, b.history(r.ID)[0], runEnd{tc.want, tc.cause})
			})
		})
	}
}

// TestRoutineRun_failsAfterItsRoutineIsDeleted: a run under way when its
// owner deletes the routine goes on to its end, as port.Routines says. The
// task that then fails stores its failure and the run's end, and its own
// attention tells the owner, since no routine is left for one to name.
func TestRoutineRun_failsAfterItsRoutineIsDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		refusal := model.Answer{Events: []port.ModelEvent{model.Usage, port.StopRefusal}}
		b.model.Script(model.Calls(sendToBob), refusal)

		r, keys := b.createRoutine(webhookOnly("Hook"))
		run := b.fire(keys[0], "go")
		synctest.Wait()

		cards := b.cards()
		if len(cards) != 1 {
			t.Fatalf("the run's task raised %d cards, want the one it waits on", len(cards))
		}

		if err := b.app.DeleteRoutine(t.Context(), b.p, r.ID); err != nil {
			t.Fatalf("DeleteRoutine: %v", err)
		}

		deny := port.ApprovalDecision{Verdict: port.VerdictDeny}
		if err := b.app.DecideApproval(t.Context(), b.p, cards[0].ID, deny); err != nil {
			t.Fatalf("DecideApproval: %v", err)
		}

		synctest.Wait()

		if got := b.status(run.Task); got.State != port.TaskFailed || got.Problem != port.ProblemModel {
			t.Fatalf("the task is %+v, want failed on the model", got)
		}

		var ended port.RoutineRun

		b.read(func(ctx context.Context, tx port.RepoTx) error {
			var err error

			ended, err = tx.RoutineRunByTask(ctx, run.Task)

			return err
		})
		wantRunEnd(t, b, ended, runEnd{port.RunFailed, port.RunFailedModel})
		wantRaised(t, b, port.AttentionRaised{Kind: port.AttentionTaskFailed, Subject: string(run.Task), Title: "Dal could not finish"})

		if got := raised(b, port.AttentionRoutineFailed); len(got) != 0 {
			t.Errorf("raised %+v about a routine that is deleted, want none", got)
		}
	})
}
