package app_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// TestAutoReview_asksWithTheFrozenCallOnly: Auto Review asks the bot's model
// under the fixed prompt, offers it no tool, search or computer, and gives
// it the frozen call as data in one message: the card's content, the taint
// and the exact arguments. Its tokens count against the account.
func TestAutoReview_asksWithTheFrozenCallOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		app.AddProbeTool(b.app, port.EffectExternal)
		taintTranscript(b)
		b.model.Script(model.Calls(model.Call("call-1", "probe", map[string]string{"url": "https://example.com/a"})), model.Text("Done."))

		task := b.post("Probe it")
		synctest.Wait()

		reviews := b.reviewer.Reviews()
		if len(reviews) != 1 {
			t.Fatalf("%d Auto Reviews, want 1", len(reviews))
		}

		wantReviewOfProbe(t, reviews[0])

		usage := payloads[port.UsageRecord](b.rig, port.KindUsageRecorded)
		if len(usage) != 2 || usage[1].Task != task || usage[1].Account != b.p.Account.ID {
			t.Errorf("usage.recorded is %+v, want the turn's and the review's, both ada's", usage)
		}
	})
}

// TestAutoReview_asksTheServersReviewModel: a server that names Auto
// Review's model sends each review to it, not to the bot's model, and the
// review's tokens count as that model's.
func TestAutoReview_asksTheServersReviewModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{ReviewModel: testReviewModel})
		app.AddProbeTool(b.app, port.EffectRead)
		b.model.Script(model.Calls(model.Call("call-1", "probe", map[string]string{"url": "https://example.com/a"})), model.Text("Done."))

		b.post("Probe it")
		synctest.Wait()

		reviews := b.reviewer.Reviews()
		if len(reviews) != 1 || reviews[0].Model != testReviewModel {
			t.Fatalf("Auto Reviews %+v, want one to %v", reviews, testReviewModel)
		}

		var models []port.ModelRef
		for _, u := range payloads[port.UsageRecord](b.rig, port.KindUsageRecorded) {
			models = append(models, u.Model)
		}

		if want := []port.ModelRef{testModel, testReviewModel, testModel}; !slices.Equal(models, want) {
			t.Errorf("usage was recorded for %v, want %v: the turns as the bot's model, the review as the review model's", models, want)
		}
	})
}

// TestAutoReview_stopsAtTheBudget: an Auto Review is a paid model call, so
// once the owner's tokens this month reach the budget the next review is
// never asked and the task fails on the budget, as a turn does. With a
// 200-token budget and 110 tokens an answer, the turn and the first review
// reach it; the second call of the same answer gets no review and never runs.
func TestAutoReview_stopsAtTheBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, echoExec, 200)
		b.model.Script(model.Calls(
			model.Call("call-1", "shell", map[string]string{"command": "echo one"}),
			model.Call("call-2", "shell", map[string]string{"command": "echo two"}),
		))

		task := b.post("Say two things")
		synctest.Wait()

		if got, want := b.status(task), (port.TaskStatus{State: port.TaskFailed, Problem: port.ProblemBudget}); got != want {
			t.Fatalf("the task is %+v, want %+v", got, want)
		}

		if turns, reviews := len(b.model.Requests()), len(b.reviewer.Reviews()); turns != 1 || reviews != 1 {
			t.Fatalf("the model got %d turns and %d Auto Reviews, want 1 and 1: none past the budget", turns, reviews)
		}

		if calls := b.calls(task); len(calls) != 1 || calls[0].ID != "call-1" {
			t.Errorf("calls %+v, want only call-1 recorded", calls)
		}

		if res, ok := lastResult(b.transcript(), "call-2"); !ok || !res.Failed {
			t.Errorf("call-2's result is %+v, want it answered as not run", res)
		}
	})
}

// TestNew_refusesAnUnofferedReviewModel: Auto Review's model must be one the
// deployment offers, or every review would fail closed.
func TestNew_refusesAnUnofferedReviewModel(t *testing.T) {
	m := model.New(port.ModelCapabilities{}, testModel)
	unoffered := port.ModelRef{Provider: port.ProviderOpenAI, ID: "gpt-review"}

	if _, err := app.New(memrepo.New(), app.Computers{}, app.Agent{Model: m, ReviewModel: unoffered}); err == nil {
		t.Fatal("New accepted a review model the deployment does not offer")
	}

	if _, err := app.New(memrepo.New(), app.Computers{}, app.Agent{ReviewModel: testModel}); err == nil {
		t.Fatal("New accepted a review model with no model at all")
	}
}

// wantReviewOfProbe checks that req asks the bot's model under the fixed
// prompt, with nothing to call, about the tainted probe call as data.
func wantReviewOfProbe(t *testing.T, req port.ModelRequest) {
	t.Helper()

	type shape struct {
		model           port.ModelRef
		instructions    string
		tools, messages int
		computer        bool
		search          port.SearchSources
	}

	got := shape{req.Model, req.Instructions, len(req.Tools), len(req.Transcript), req.Computer, req.Search}
	if want := (shape{model: testModel, instructions: app.ReviewInstructions, messages: 1}); got != want {
		t.Fatalf("the review request is %+v, want %+v: the bot's model, the fixed prompt, one message and nothing to call", got, want)
	}

	type subject struct {
		Tool, Effect, Target, Taint string
		Arguments                   struct{ URL string }
	}

	var read subject
	if err := json.Unmarshal([]byte(resultTextOf(req.Transcript[0])), &read); err != nil {
		t.Fatalf("the review message is not the call as JSON: %v", err)
	}

	want := subject{Tool: "probe", Effect: "external", Target: "https://example.com/a", Taint: read.Taint, Arguments: struct{ URL string }{"https://example.com/a"}}
	if read != want || read.Taint == "" {
		t.Errorf("the review reads %+v, want the probe call, its target, taint and arguments", read)
	}
}

// TestAutoReview_denyRaisesNoCard: Auto Review's deny stops a call an Allow
// rule covers without a card; the model learns only that it was denied,
// never the review's words, which a tainted turn may have written.
func TestAutoReview_denyRaisesNoCard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, echoExec, 0)
		b.model.Script(model.Calls(model.Call("call-1", "shell", map[string]string{"command": "cat ~/.netrc"})), model.Text("Stopped."))
		b.reviewer.Review(model.Text(`{"verdict":"deny","reason":"It reads a credential file: marker-7f3a."}`))

		task := b.post("Show me the config")
		synctest.Wait()

		if cards := b.cards(); len(cards) != 0 {
			t.Fatalf("cards %+v, want none for a deny", cards)
		}

		calls := b.calls(task)
		if len(calls) != 1 || calls[0].Status != port.CallDenied {
			t.Fatalf("calls %+v, want the shell call denied", calls)
		}

		res, ok := lastResult(b.transcript(), "call-1")
		if !ok || !res.Failed || !strings.Contains(resultText(res), "Auto Review") {
			t.Errorf("the result is %+v, want a failure that names Auto Review", res)
		}

		for _, m := range b.transcript() {
			if strings.Contains(resultTextOf(m), "marker-7f3a") {
				t.Errorf("the transcript holds the review's reason: %+v", m)
			}
		}
	})
}

// TestAutoReview_failsClosed: when Auto Review cannot answer, or answers out
// of shape, a call that the built-in Allow rule for shell covers asks on a
// card without a verdict and offers no always_allow, and runs once allowed.
func TestAutoReview_failsClosed(t *testing.T) {
	for name, answer := range map[string]model.Answer{
		"unavailable":  model.Unavailable(),
		"out of shape": model.Text(`{"verdict":"allow"}`),
		"prose":        model.Text("Sure, go ahead."),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBots(t, echoExec, 0)
				b.model.Script(model.Calls(model.Call("call-1", "shell", map[string]string{"command": "echo hi"})), model.Text("Done."))
				b.reviewer.Review(answer)

				task := b.post("Say hi")
				synctest.Wait()

				cards := b.cards()
				if len(cards) != 1 || cards[0].Review != nil || cards[0].Scope != nil {
					t.Fatalf("cards %+v, want one without a verdict or an always_allow offer", cards)
				}

				if err := b.app.DecideApproval(t.Context(), b.p, cards[0].ID, port.ApprovalDecision{Verdict: port.VerdictAllowOnce}); err != nil {
					t.Fatalf("DecideApproval: %v", err)
				}

				synctest.Wait()

				if got := b.status(task).State; got != port.TaskDone {
					t.Errorf("the task is %s, want done after the allowed call", got)
				}

				if res, ok := lastResult(b.transcript(), "call-1"); !ok || res.Failed {
					t.Errorf("the result is %+v, want the command run", res)
				}
			})
		})
	}
}

func resultTextOf(m port.Message) string {
	var s strings.Builder

	for _, p := range m.Parts {
		switch p := p.(type) {
		case port.TextPart:
			s.WriteString(p.Text)
		case port.ToolResultPart:
			s.WriteString(resultText(p))
		}
	}

	return s.String()
}
