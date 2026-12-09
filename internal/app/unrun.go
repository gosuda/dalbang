package app

import (
	"context"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

// answerUnrun answers each call of ans with a failed result that says why it
// did not run, since a call cut short can still parse, with the screen when
// the model's built-in computer tool needs one.
func (r *runner) answerUnrun(ctx context.Context, ans answer, why string) error {
	if len(ans.calls) == 0 {
		return nil
	}

	results := make([]port.ToolResultPart, len(ans.calls))
	for i, call := range ans.calls {
		results[i] = r.withScreen(ctx, call, unrunResult(call, why))
	}

	return r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return r.appendResults(ctx, tx, results)
	})
}

// goOnAfterCut answers the calls of the cut answer ans, or asks the model to
// go on when it made none, so the transcript does not end with the answer:
// port.Model sends one that does as a prefill, which providers refuse.
func (r *runner) goOnAfterCut(ctx context.Context, ans answer) error {
	if len(ans.calls) > 0 {
		return r.answerUnrun(ctx, ans, "the answer was cut short, so the call did not run")
	}

	return r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return tx.AppendMessages(ctx, r.bot, userMessage("Your answer was cut short at the output limit. Go on in shorter steps."))
	})
}

func unrunResult(c port.ToolCall, why string) port.ToolResultPart {
	return port.ToolResultPart{CallID: c.ID, Parts: []port.Part{port.TextPart{Text: why}}, Failed: true}
}

// serverStopped answers a call whose result a restart lost: the call may
// have run, in part or whole, before the server stopped.
const serverStopped = "the server stopped before the call's result was kept; it may have run"

// unrunAnswer answers calls that will not run: why they did not, and the
// screen for those that need it.
type unrunAnswer struct {
	why    string
	screen []port.Part
}

// settleCalls answers the calls of the transcript's last message that have
// no results with unrun, and records every call of the
// task still waiting or running as ended: denied by stop when stopped,
// failed otherwise. The card of a call that waited is denied either way,
// since the call can no longer run.
func (r *runner) settleCalls(ctx context.Context, tx port.RepoTx, unrun unrunAnswer, stopped bool) error {
	transcript, err := tx.Transcript(ctx, r.bot)
	if err != nil {
		return err
	}

	if calls := unanswered(transcript); len(calls) > 0 {
		if err := r.appendResults(ctx, tx, r.answerRest(calls, unrun)); err != nil {
			return err
		}
	}

	records, err := tx.ToolCalls(ctx, r.task)
	if err != nil {
		return err
	}

	var facts []fact

	for _, rec := range records {
		more, err := r.settleCall(ctx, tx, rec, stopped)
		if err != nil {
			return err
		}

		facts = append(facts, more...)
	}

	return appendEvents(ctx, tx, botStream(r.bot), facts...)
}

// answerRest answers calls, those of the transcript's last message: each
// that ran with its result, and the rest with unrun.
func (r *runner) answerRest(calls []port.ToolCall, unrun unrunAnswer) []port.ToolResultPart {
	results := make([]port.ToolResultPart, len(calls))

	for i, call := range calls {
		if j := slices.IndexFunc(r.ran, func(res port.ToolResultPart) bool { return res.CallID == call.ID }); j >= 0 {
			results[i] = r.ran[j]

			continue
		}

		results[i] = unrunResult(call, unrun.why)
		if r.needsScreen(call) {
			results[i] = showScreen(results[i], unrun.screen)
		}
	}

	return results
}

func (r *runner) settleCall(ctx context.Context, tx port.RepoTx, rec port.ToolCallRecord, stopped bool) ([]fact, error) {
	var facts []fact

	switch {
	case rec.Status == port.CallAwaitingApproval && stopped:
		decided, err := r.denyCard(ctx, tx, rec.Approval, port.DecidedByStop)
		if err != nil {
			return nil, err
		}

		facts = append(facts, decided...)
		rec.Status = port.CallDenied
	case rec.Status == port.CallAwaitingApproval:
		decided, err := r.denyCard(ctx, tx, rec.Approval, port.DecidedOnAbandon)
		if err != nil {
			return nil, err
		}

		facts = append(facts, decided...)
		rec.Status = port.CallFailed
	case rec.Status == port.CallRunning:
		rec.Status = port.CallFailed
	default:
		return nil, nil
	}

	if err := tx.UpdateToolCall(ctx, rec); err != nil {
		return nil, err
	}

	finished := port.ToolFinished{Task: rec.Task, Call: rec.ID, Status: rec.Status}

	return append(facts, fact{botStream(r.bot), finished}), nil
}

// unanswered returns the calls of the transcript's last message when it is
// an assistant message whose results are not stored.
func unanswered(transcript []port.Message) []port.ToolCall {
	if len(transcript) == 0 || transcript[len(transcript)-1].Role != port.MessageAssistant {
		return nil
	}

	var calls []port.ToolCall
	for _, p := range transcript[len(transcript)-1].Parts {
		if c, ok := p.(port.ToolCallPart); ok {
			calls = append(calls, c.Call)
		}
	}

	return calls
}
