package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var _ port.MCPElicitations = (*App)(nil)

// waitingQuestion is a question an MCP server asked that waits for its
// owner's answer, which answer carries once.
type waitingQuestion struct {
	owner  port.AccountID
	ask    port.MCPElicitation
	answer chan port.MCPElicitAnswer
}

// question is what an MCP server asked during a call, on its way from the
// call's goroutine to the runner's, and the channel of the answer back.
type question struct {
	ask   port.MCPElicitation
	reply chan port.MCPElicitAnswer
}

// AnswerMCPElicitation gives a to p's waiting question id, the first answer
// only.
func (a *agent) AnswerMCPElicitation(ctx context.Context, p port.Principal, id port.MCPElicitationID, ans port.MCPElicitAnswer) error {
	if err := ans.Validate(); err != nil {
		return fmt.Errorf("answer MCP elicitation: %w", err)
	}

	a.mcp.mu.Lock()
	defer a.mcp.mu.Unlock()

	w, ok := a.mcp.waiting[id]
	if !ok || w.owner != p.Account.ID {
		return fmt.Errorf("MCP elicitation %s: %w", id, port.ErrNotFound)
	}

	if err := ans.Fits(w.ask); err != nil {
		return fmt.Errorf("answer MCP elicitation: %w", err)
	}

	delete(a.mcp.waiting, id)

	// The answer's channel holds one, and only the first answer sends.
	select {
	case w.answer <- ans:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// callAsking calls t with args on rec's server, for at most
// mcpCallTimeout, and answers what the server asks on the way. The call
// runs on a goroutine of its own and hands each question to this one, the
// runner's, which alone moves the task while the person answers.
//
// The call's own context ends at its deadline; the person's wait runs on
// the runner's, ctx, so a question that lapses with its call is logged
// expired and leaves the task Working, and only the runner's end stops it.
func (env *taskEnv) callAsking(ctx context.Context, rec port.MCPServerRecord, t mcpTool, args json.RawMessage) (port.MCPResult, error) {
	callCtx, cancel := context.WithTimeout(ctx, mcpCallTimeout)
	defer cancel()

	var (
		res  port.MCPResult
		err  error
		call sync.WaitGroup
	)

	questions, done := make(chan question), make(chan struct{})

	call.Go(func() {
		defer close(done)

		res, err = env.r.a.callTool(callCtx, rec, t, mcpCall{args: args, questions: questions})
	})
	defer call.Wait()

	deadline, _ := callCtx.Deadline()

	for {
		select {
		case <-done:
			return res, err
		case q := <-questions:
			env.answer(ctx, q, t.server.Name, deadline)
		case <-callCtx.Done():
			call.Wait()

			return res, err
		}
	}
}

// mcpCall is one call of an MCP tool: its arguments, and where the
// questions its server asks go.
type mcpCall struct {
	args      json.RawMessage
	questions chan<- question
}

// callTool makes call c of t on rec's server.
func (a *agent) callTool(ctx context.Context, rec port.MCPServerRecord, t mcpTool, c mcpCall) (port.MCPResult, error) {
	var res port.MCPResult

	err := a.withServer(ctx, rec, mcpCallTimeout, func(ctx context.Context, e port.MCPEndpoint) error {
		e.Elicit = func(ctx context.Context, ask port.MCPElicitation) (port.MCPElicitAnswer, error) {
			return askRunner(ctx, c.questions, ask)
		}

		var err error

		res, err = a.mcp.Client.CallMCPTool(ctx, e, t.tool.Name, c.args)

		return err
	})

	return res, err
}

// answer puts q, from server, to the person and sends their answer back.
func (env *taskEnv) answer(ctx context.Context, q question, server port.MCPServerName, deadline time.Time) {
	answer := env.elicit(ctx, server, deadline, q.ask)

	select {
	case q.reply <- answer:
	case <-ctx.Done():
	}
}

// askRunner hands ask to the runner through questions and returns its
// answer.
func askRunner(ctx context.Context, questions chan<- question, ask port.MCPElicitation) (port.MCPElicitAnswer, error) {
	reply := make(chan port.MCPElicitAnswer, 1)

	select {
	case questions <- question{ask: ask, reply: reply}:
	case <-ctx.Done():
		return port.MCPElicitAnswer{}, context.Cause(ctx)
	}

	select {
	case answer := <-reply:
		return answer, nil
	case <-ctx.Done():
		return port.MCPElicitAnswer{}, context.Cause(ctx)
	}
}

// elicit puts ask, from server, to the task's owner, with the task Waiting,
// until deadline, and returns the answer: the person's, or cancel for a
// question that lapsed or whose task stopped. A question that is not
// Askable, as a URL question whose page is not https, is declined unasked:
// the client shows only what the contract promises it.
//
// The question's message is shown with every secret of the owner's masked
// (Invariant 1). A question whose page or form holds one is declined
// unasked instead: a masked page is not the server's, and a masked form
// takes answers the server did not offer. So is every question when the
// owner's secrets cannot be read to check it.
func (env *taskEnv) elicit(ctx context.Context, server port.MCPServerName, deadline time.Time, ask port.MCPElicitation) port.MCPElicitAnswer {
	s, err := env.scrubber(ctx)
	if err != nil || ask.Askable() != nil || s.text(ask.URL) != ask.URL || s.text(string(ask.Fields)) != string(ask.Fields) {
		return port.MCPElicitAnswer{Action: port.ElicitDecline}
	}

	id := port.MCPElicitationID(rand.Text())
	w := &waitingQuestion{owner: env.owner, ask: ask, answer: make(chan port.MCPElicitAnswer, 1)}
	a := env.r.a

	a.mcp.mu.Lock()
	if a.mcp.waiting == nil {
		a.mcp.waiting = map[port.MCPElicitationID]*waitingQuestion{}
	}
	a.mcp.waiting[id] = w
	a.mcp.mu.Unlock()

	requested := port.MCPElicitationRequested{
		ID: id, Task: env.r.task, Server: server, Mode: ask.Mode, Message: port.UntrustedText(s.text(string(ask.Message))), Fields: ask.Fields, URL: ask.URL, ExpiresAt: deadline,
	}

	answer, outcome := env.awaitAnswer(ctx, requested, w)

	a.mcp.mu.Lock()
	delete(a.mcp.waiting, id)
	a.mcp.mu.Unlock()

	closed := port.MCPElicitationClosed{ID: id, Task: env.r.task, Outcome: outcome}
	err = a.tx(context.WithoutCancel(ctx), func(ctx context.Context, tx port.RepoTx) error {
		ended, err := resolve(ctx, tx, about{bot: env.r.bot, kind: port.AttentionMCPQuestion, subject: string(id)})
		if err != nil {
			return err
		}

		return appendEvents(ctx, tx, botStream(env.r.bot), append([]fact{{botStream(env.r.bot), closed}}, ended...)...)
	})
	if err == nil && ctx.Err() == nil {
		err = env.r.move(ctx, port.TaskStatus{State: port.TaskWorking}, botStream(env.r.bot))
	}

	if err != nil {
		return port.MCPElicitAnswer{Action: port.ElicitCancel}
	}

	return answer
}

// closeQuestions closes, as stopped, the questions an MCP server asked the
// task before a restart, with their attentions. A question waits only in the
// memory of the process that asked it, so none outlives that process; its
// attention would otherwise climb to a push and an email nobody can answer.
// A bot runs one task at a time, so each open question of the bot's is the
// task's.
func (r *runner) closeQuestions(ctx context.Context, tx port.RepoTx) error {
	open, err := tx.OpenAttentions(ctx, r.bot)
	if err != nil {
		return err
	}

	var facts []fact

	for _, at := range open {
		if at.Kind != port.AttentionMCPQuestion {
			continue
		}

		ended, err := resolve(ctx, tx, about{bot: r.bot, kind: at.Kind, subject: at.Subject})
		if err != nil {
			return err
		}

		closed := port.MCPElicitationClosed{ID: port.MCPElicitationID(at.Subject), Task: r.task, Outcome: port.ElicitationStopped}
		facts = append(append(facts, fact{botStream(r.bot), closed}), ended...)
	}

	return appendEvents(ctx, tx, botStream(r.bot), facts...)
}

// awaitAnswer logs requested and waits in Waiting for the answer w carries,
// the question's lapse or the end of ctx, and returns the answer and how
// the question closed.
func (env *taskEnv) awaitAnswer(ctx context.Context, requested port.MCPElicitationRequested, w *waitingQuestion) (port.MCPElicitAnswer, port.MCPElicitationOutcome) {
	cancelled := port.MCPElicitAnswer{Action: port.ElicitCancel}

	err := env.r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		raised, err := env.r.a.raise(ctx, tx, env.r.bot, notice{
			kind: port.AttentionMCPQuestion, subject: string(requested.ID),
			title: func(name string) string { return name + ": " + string(requested.Server) + " needs your answer" },
			body:  string(requested.Server) + " asks: " + string(requested.Message),
			// The question lapses with its call, so each rung comes due within it.
			lapses: requested.ExpiresAt,
		})
		if err != nil {
			return err
		}

		return appendEvents(ctx, tx, botStream(env.r.bot), fact{botStream(env.r.bot), requested}, raised)
	})
	if err == nil {
		err = env.r.move(ctx, port.TaskStatus{State: port.TaskWaiting}, botStream(env.r.bot))
	}

	if err != nil {
		return cancelled, port.ElicitationStopped
	}

	lapse := time.NewTimer(time.Until(requested.ExpiresAt))
	defer lapse.Stop()

	select {
	case answer := <-w.answer:
		return answer, map[port.MCPElicitAction]port.MCPElicitationOutcome{
			port.ElicitAccept: port.ElicitationAccepted, port.ElicitDecline: port.ElicitationDeclined, port.ElicitCancel: port.ElicitationCancelled,
		}[answer.Action]
	case <-lapse.C:
		return cancelled, port.ElicitationExpired
	case <-ctx.Done():
		return cancelled, port.ElicitationStopped
	}
}
