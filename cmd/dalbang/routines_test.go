package main

import (
	"fmt"
	nethttp "net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// The wire shapes of the routine API, written from docs/api.md, with the
// outcome and skip words as the strings a client reads.
type (
	routineMade struct {
		Routine struct {
			ID port.RoutineID `json:"id"`
		} `json:"routine"`
		Keys []struct {
			Trigger string `json:"trigger_id"`
			Key     string `json:"key"`
		} `json:"webhook_keys"`
	}
	runBody struct {
		Trigger   string    `json:"trigger_id"`
		Task      string    `json:"task_id"`
		StartedAt time.Time `json:"started_at"`
		Outcome   string    `json:"outcome"`
		Skip      string    `json:"skip"`
	}
	firedBody struct {
		Outcome string `json:"outcome"`
		Skip    string `json:"skip"`
	}
)

// TestRoutine_scheduleFiresOncePerPeriodAcrossRestart: a routine that runs
// every six minutes runs once at each mark while the server is up, through
// a stop and a start on the same data directory, and records each run with
// its task. The marks the server was down for do not run. The oracle counts
// the marks of each up interval with Unix arithmetic, not the scheduler.
func TestRoutine_scheduleFiresOncePerPeriodAcrossRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const period = 6 * time.Minute

		m := scripted()
		cfg := bubbleConfig(t)
		srv, stop := openInBubble(t, cfg, withModel(m))
		h := &recordingAPI{t: t, handler: srv.handler}
		ada := h.claim(srv)
		bot := h.createBot(ada)

		// The bubble's clock starts on a mark; the routine is made off one.
		time.Sleep(time.Minute)

		created := time.Now()
		routine := h.createRoutine(ada, bot, "Brief", map[string]any{"kind": "schedule", "syntax": "cron", "rule": "*/6 * * * *", "time_zone": "UTC"}).Routine.ID

		for range 6 {
			m.Script(model.Text("Summarized."))
		}

		time.Sleep(19 * time.Minute)
		synctest.Wait()

		down := time.Now()
		stop()
		time.Sleep(13 * time.Minute)

		up := time.Now()
		srv, _ = openInBubble(t, cfg, withModel(m))
		h.handler = srv.handler

		time.Sleep(17 * time.Minute)
		synctest.Wait()

		want := slices.Concat(marks(created, down, period), marks(up, time.Now(), period))
		runs := h.runs(ada, routine)
		slices.Reverse(runs)

		var got []time.Time
		for _, run := range runs {
			got = append(got, run.StartedAt.Truncate(time.Minute))

			if run.Outcome != "succeeded" || run.Task == "" {
				t.Errorf("run %+v, want a succeeded run with its task", run)
			}
		}

		if !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Errorf("the routine ran at %v, want once at each mark the server was up for: %v", got, want)
		}
	})
}

// marks returns each multiple of period in (from, to], by Unix time.
func marks(from, to time.Time, period time.Duration) []time.Time {
	step := int64(period / time.Second)

	var at []time.Time
	for s := (from.Unix()/step + 1) * step; s <= to.Unix(); s += step {
		at = append(at, time.Unix(s, 0).UTC())
	}

	return at
}

// TestRoutine_webhookKeyAndFiveMinuteGap: a webhook fired with its key
// starts a run, which ends with its task; a wrong key or none answers 401
// and leaves no run. A second firing within five minutes is skipped as
// min_gap, and a Test then is refused as rate_limited with a message; five
// minutes on, the webhook starts a run again.
func TestRoutine_webhookKeyAndFiveMinuteGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := scripted()
		srv, _ := openInBubble(t, bubbleConfig(t), withModel(m))
		h := &recordingAPI{t: t, handler: srv.handler}
		ada := h.claim(srv)
		made := h.createRoutine(ada, h.createBot(ada), "Orders", map[string]any{"kind": "webhook"})
		routine, hook := made.Routine.ID, made.Keys[0]

		for _, key := range []string{h.fresh(), ""} {
			if refused := decodeAnswer[errorBody](t, h.fire(hook.Trigger, key, nethttp.StatusUnauthorized)); refused.Code != "unauthenticated" {
				t.Errorf("a firing with key %q answered %+v, want unauthenticated", key, refused)
			}
		}

		if runs := h.runs(ada, routine); len(runs) != 0 {
			t.Fatalf("refused firings left runs %+v", runs)
		}

		m.Script(model.Text("Handled."))
		h.wantFired(hook.Trigger, hook.Key, firedBody{Outcome: "running"})
		synctest.Wait()

		runs := h.runs(ada, routine)
		if len(runs) != 1 || runs[0].Outcome != "succeeded" || runs[0].Task == "" || runs[0].Trigger != hook.Trigger {
			t.Fatalf("runs %+v after the firing, want one succeeded run of the trigger with its task", runs)
		}

		h.wantFired(hook.Trigger, hook.Key, firedBody{Outcome: "skipped", Skip: "min_gap"})
		h.wantTestRefused(ada, routine)

		time.Sleep(5 * time.Minute)
		m.Script(model.Text("Handled again."))
		h.wantFired(hook.Trigger, hook.Key, firedBody{Outcome: "running"})
		synctest.Wait()
	})
}

// TestRoutine_hourLimit: an account's routines start 300 runs in an hour,
// and the next firing is skipped as run_limit and pauses its routine as
// run_limit; a Test is then refused as rate_limited with a message.
func TestRoutine_hourLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const routines, rounds = 50, 6

		m := scripted()
		srv, _ := openInBubble(t, bubbleConfig(t), withModel(m))
		h := &recordingAPI{t: t, handler: srv.handler}
		ada := h.claim(srv)
		bot := h.createBot(ada)

		made := make([]routineMade, routines)
		for i := range made {
			made[i] = h.createRoutine(ada, bot, fmt.Sprintf("Hook %d", i), map[string]any{"kind": "webhook"})
		}

		for range rounds {
			for _, r := range made {
				m.Script(model.Text("Done."))
				h.wantFired(r.Keys[0].Trigger, r.Keys[0].Key, firedBody{Outcome: "running"})
				synctest.Wait()
			}

			time.Sleep(5 * time.Minute)
		}

		first := made[0]
		h.wantFired(first.Keys[0].Trigger, first.Keys[0].Key, firedBody{Outcome: "skipped", Skip: "run_limit"})

		listed := decodeAnswer[struct {
			Routines []struct {
				ID     port.RoutineID `json:"id"`
				Paused string         `json:"paused_by"`
			} `json:"routines"`
		}](t, h.send(get("/v1/bots/"+string(bot)+"/routines").as(ada.AccessToken), nethttp.StatusOK))
		for _, r := range listed.Routines {
			want := ""
			if r.ID == first.Routine.ID {
				want = "run_limit"
			}

			if r.Paused != want {
				t.Errorf("routine %s is paused_by %q, want %q: only the one that fired past the limit pauses", r.ID, r.Paused, want)
			}
		}

		h.wantTestRefused(ada, made[1].Routine.ID)
	})
}

func (a *recordingAPI) createBot(session sessionBody) port.BotID {
	a.t.Helper()

	settings := botSettingsBody{Name: "Dal", Model: scriptedModel, Instructions: "Help Ada."}

	return decodeAnswer[botBody](a.t, a.send(post("/v1/bots", settings).as(session.AccessToken), nethttp.StatusCreated)).ID
}

// createRoutine makes a routine of bot named name with the one trigger
// given, and returns the answer with its keys.
func (a *recordingAPI) createRoutine(session sessionBody, bot port.BotID, name string, trigger map[string]any) routineMade {
	a.t.Helper()

	in := map[string]any{"name": name, "instructions": "Do the routine.", "triggers": []any{trigger}}

	return decodeAnswer[routineMade](a.t, a.send(post("/v1/bots/"+string(bot)+"/routines", in).as(session.AccessToken), nethttp.StatusCreated))
}

// runs returns routine's runs, newest first.
func (a *recordingAPI) runs(session sessionBody, routine port.RoutineID) []runBody {
	a.t.Helper()

	return decodeAnswer[struct {
		Runs []runBody `json:"runs"`
	}](a.t, a.send(get("/v1/routines/"+string(routine)+"/runs?limit=100").as(session.AccessToken), nethttp.StatusOK)).Runs
}

// fire posts a body to trigger's webhook with key, requires status want,
// and returns the answer.
func (a *recordingAPI) fire(trigger, key string, want int) []byte {
	a.t.Helper()

	return a.send(post("/v1/hooks/"+trigger, map[string]string{"order": "42", "state": "shipped"}).as(key), want)
}

func (a *recordingAPI) wantFired(trigger, key string, want firedBody) {
	a.t.Helper()

	if got := decodeAnswer[firedBody](a.t, a.fire(trigger, key, nethttp.StatusAccepted)); got != want {
		a.t.Errorf("the webhook answered %+v, want %+v", got, want)
	}
}

// wantTestRefused requires a Test of routine to be refused as rate_limited
// with a message that states why.
func (a *recordingAPI) wantTestRefused(session sessionBody, routine port.RoutineID) {
	a.t.Helper()

	refused := decodeAnswer[errorBody](a.t, a.send(post("/v1/routines/"+string(routine)+"/test", nil).as(session.AccessToken), nethttp.StatusTooManyRequests))
	if refused.Code != "rate_limited" || refused.Message == "" {
		a.t.Errorf("a Test answered %+v, want rate_limited with a message", refused)
	}
}
