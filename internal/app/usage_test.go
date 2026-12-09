package app_test

import (
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// TestUsageSummary_sumsTheCallersMonth: the summary counts the caller's
// model calls of the current UTC month and nobody else's, says the budget is
// reached exactly when the runner stops the next task on it, and starts from
// zero when the month turns.
func TestUsageSummary_sumsTheCallersMonth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Two answers of model.Usage reach the budget.
		budget := port.TokenBudget(2 * (model.Usage.Input + model.Usage.Output))
		b := newBots(t, nil, budget)

		bob := b.person("bob")

		bobsBot, err := b.app.CreateBot(t.Context(), bob, port.BotSettings{Name: "Bo", Model: testModel})
		if err != nil {
			t.Fatalf("CreateBot: %v", err)
		}

		b.model.Script(model.Text("one"), model.Text("bob's"), model.Text("two"))
		b.post("First")
		synctest.Wait()

		if _, err := b.app.PostMessage(t.Context(), bob, bobsBot.ID, port.ChatMessage{Text: "Mine"}); err != nil {
			t.Fatalf("PostMessage for bob: %v", err)
		}

		synctest.Wait()

		// synctest's clock starts at midnight UTC on 2000-01-01.
		jan := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
		feb := time.Date(2000, 2, 1, 0, 0, 0, 0, time.UTC)
		mar := time.Date(2000, 3, 1, 0, 0, 0, 0, time.UTC)
		once := port.UsageSummary{From: jan, To: feb, Tokens: model.Usage, Budget: budget}
		wantSummary(t, b, "after one answer", once)

		b.post("Second")
		synctest.Wait()

		twice := once
		twice.Tokens = port.TokenUsage{Input: 2 * model.Usage.Input, CachedInput: 2 * model.Usage.CachedInput, Output: 2 * model.Usage.Output}
		twice.Reached = true
		wantSummary(t, b, "after two answers", twice)

		third := b.post("Third")
		synctest.Wait()

		if got, want := b.status(third), (port.TaskStatus{State: port.TaskFailed, Problem: port.ProblemBudget}); got != want {
			t.Errorf("a task once the summary says reached is %+v, want %+v", got, want)
		}

		time.Sleep(time.Until(feb))
		wantSummary(t, b, "in the next month", port.UsageSummary{From: feb, To: mar, Budget: budget})
	})
}

func wantSummary(t *testing.T, b *bots, when string, want port.UsageSummary) {
	t.Helper()

	got, err := b.app.UsageSummary(t.Context(), b.p)
	if err != nil {
		t.Fatalf("UsageSummary %s: %v", when, err)
	}

	if !got.From.Equal(want.From) || !got.To.Equal(want.To) || got.Tokens != want.Tokens || got.Budget != want.Budget || got.Reached != want.Reached {
		t.Errorf("UsageSummary %s = %+v, want %+v", when, got, want)
	}
}
