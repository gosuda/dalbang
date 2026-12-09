package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

var testModel = port.ModelRef{Provider: port.ProviderXAI, ID: "grok-test"}

// testReviewModel is the other model the scripted model offers, for a
// server that names Auto Review's model.
var testReviewModel = port.ModelRef{Provider: port.ProviderAnthropic, ID: "claude-review-test"}

// bots is a rig whose app runs one bot of ada's on a scripted model, with
// the gated tool send.
type bots struct {
	*rig
	model *model.Model
	// reviewer is the model the app asks, which answers Auto Reviews apart
	// from model's script.
	reviewer *reviewer
	p        port.Principal
	bot      port.Bot
	// sent counts the calls of send that ran.
	sent *atomic.Int32
}

// newBots returns bots on a rig whose computers answer Exec with exec,
// under budget. Make it inside a synctest bubble.
func newBots(t *testing.T, exec computer.Exec, budget port.TokenBudget) *bots {
	t.Helper()

	return newBotsUsing(t, exec, budget, port.ComputerFunctions)
}

// newBotsUsing is newBots with a model offered the computer as use says.
func newBotsUsing(t *testing.T, exec computer.Exec, budget port.TokenBudget, use port.ComputerUse) *bots {
	t.Helper()

	return newBotsOn(t, exec, use, app.Agent{Budget: budget})
}

// newBotsOn is newBotsUsing with the rest of the agent from ag, whose model
// it sets.
func newBotsOn(t *testing.T, exec computer.Exec, use port.ComputerUse, ag app.Agent) *bots {
	t.Helper()

	m := model.New(port.ModelCapabilities{
		ImageInput: true,
		Computer:   use,
		Screenshot: port.ScreenshotLimit{LongEdge: 32, Pixels: 32 * 24},
	}, testModel, testReviewModel)
	rv := &reviewer{Model: m}
	ag.Model = rv
	r := newRigWith(t, exec, ag)
	b := &bots{rig: r, model: m, reviewer: rv, sent: app.AddGatedTool(r.app)}
	b.p = r.person("ada")

	bot, err := r.app.CreateBot(t.Context(), b.p, port.BotSettings{Name: "Dal", Model: testModel, Instructions: "Help Ada."})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	b.bot = bot

	return b
}

func (b *bots) post(text string) port.TaskID {
	b.t.Helper()

	task, err := b.app.PostMessage(b.t.Context(), b.p, b.bot.ID, port.ChatMessage{Text: text})
	if err != nil {
		b.t.Fatalf("PostMessage %q: %v", text, err)
	}

	return task
}

// allowComputerCards allows every card the bot raises for a computer call
// from now until the test ends, as a person who reads each one would: a
// call that can reach the network from a turn that read outside content
// asks first.
func (b *bots) allowComputerCards() {
	b.t.Helper()

	var watch sync.WaitGroup
	b.t.Cleanup(watch.Wait)

	watch.Go(func() {
		_ = b.app.WatchBot(b.t.Context(), b.p, port.BotCursor{Bot: b.bot.ID}, func(e port.Event) error {
			if e.Kind != port.KindApprovalRequested {
				return nil
			}

			var card port.ApprovalCard
			if err := json.Unmarshal(e.Payload, &card); err != nil || card.Tool != port.ComputerToolName {
				return err
			}

			return b.app.DecideApproval(b.t.Context(), b.p, card.ID, port.ApprovalDecision{Verdict: port.VerdictAllowOnce})
		})
	})
}

// postBackground posts text as background work does, so the task it starts
// is a background task, whose cards lapse.
func (b *bots) postBackground(text string) port.TaskID {
	b.t.Helper()

	task, err := app.PostBackground(b.app, b.p, b.bot.ID, text)
	if err != nil {
		b.t.Fatalf("PostBackground %q: %v", text, err)
	}

	return task
}

// postToBots posts text to n bots of ada's, the rig's and n-1 new ones, and
// returns the tasks it starts.
func (b *bots) postToBots(n int, text string) []port.TaskID {
	b.t.Helper()

	tasks := []port.TaskID{b.post(text)}

	for i := 1; i < n; i++ {
		bot, err := b.app.CreateBot(b.t.Context(), b.p, port.BotSettings{Name: fmt.Sprintf("Dal %d", i), Model: testModel})
		if err != nil {
			b.t.Fatalf("CreateBot: %v", err)
		}

		task, err := b.app.PostMessage(b.t.Context(), b.p, bot.ID, port.ChatMessage{Text: text})
		if err != nil {
			b.t.Fatalf("PostMessage %q: %v", text, err)
		}

		tasks = append(tasks, task)
	}

	return tasks
}

// spent sums the tokens of every usage record logged.
func (b *bots) spent() int64 {
	var sum int64
	for _, u := range payloads[port.UsageRecord](b.rig, port.KindUsageRecorded) {
		sum += u.Tokens.Input + u.Tokens.Output
	}

	return sum
}

func (b *bots) stop(task port.TaskID) {
	b.t.Helper()

	if err := b.app.StopTask(b.t.Context(), b.p, task); err != nil {
		b.t.Fatalf("StopTask: %v", err)
	}
}

func (b *bots) status(task port.TaskID) port.TaskStatus {
	b.t.Helper()

	var rec port.TaskRecord

	b.read(func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, err = tx.Task(ctx, task)

		return err
	})

	return rec.Status
}

func (b *bots) transcript() []port.Message {
	b.t.Helper()

	var msgs []port.Message

	b.read(func(ctx context.Context, tx port.RepoTx) error {
		var err error

		msgs, err = tx.Transcript(ctx, b.bot.ID)

		return err
	})

	return msgs
}

func (b *bots) calls(task port.TaskID) []port.ToolCallRecord {
	b.t.Helper()

	var recs []port.ToolCallRecord

	b.read(func(ctx context.Context, tx port.RepoTx) error {
		var err error

		recs, err = tx.ToolCalls(ctx, task)

		return err
	})

	return recs
}

func (b *bots) card(id port.ApprovalID) port.ApprovalRecord {
	b.t.Helper()

	var rec port.ApprovalRecord

	b.read(func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, err = tx.Approval(ctx, id)

		return err
	})

	return rec
}

func (b *bots) read(fn func(ctx context.Context, tx port.RepoTx) error) {
	b.t.Helper()

	if err := b.repo.Tx(b.t.Context(), fn); err != nil {
		b.t.Fatalf("read storage: %v", err)
	}
}

// cards returns the cards raised so far, in order.
func (b *bots) cards() []port.ApprovalCard {
	return payloads[port.ApprovalCard](b.rig, port.KindApprovalRequested)
}

// moves returns the task's moves as logged, each "state" or
// "state(problem)", with "stopped" marking a stop.
func (b *bots) moves(task port.TaskID) []string {
	var moves []string

	for _, c := range payloads[port.TaskStateChanged](b.rig, port.KindTaskStateChanged) {
		if c.Task != task {
			continue
		}

		move := string(c.To)
		if c.Problem != "" {
			move += "(" + string(c.Problem) + ")"
		}

		if c.Stopped {
			move += " stopped"
		}

		moves = append(moves, move)
	}

	return moves
}

func wantMovesOf(t *testing.T, got []string, want ...string) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Errorf("the task moved %q, want %q", got, want)
	}
}

// payloads decodes the payloads of every logged event of kind, in order.
func payloads[T any](r *rig, kind port.EventKind) []T {
	r.t.Helper()

	var events []port.Event

	err := r.repo.Tx(r.t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		events, err = tx.Events(ctx, 0, 1<<20)

		return err
	})
	if err != nil {
		r.t.Fatalf("Events: %v", err)
	}

	var out []T

	for _, e := range events {
		if e.Kind != kind {
			continue
		}

		var p T
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			r.t.Fatalf("decode %s: %v", kind, err)
		}

		out = append(out, p)
	}

	return out
}

// wantAnswered checks the rule every transcript keeps: each assistant
// message that calls tools is followed by a tool message with a result for
// each of its calls, and for nothing else.
func wantAnswered(t *testing.T, msgs []port.Message) {
	t.Helper()

	for i, m := range msgs {
		calls := callIDs(m)
		if len(calls) == 0 {
			continue
		}

		if i+1 == len(msgs) || msgs[i+1].Role != port.MessageTool {
			t.Fatalf("message %d calls %v and no tool message answers it", i, calls)
		}

		if answered := resultIDs(msgs[i+1]); !slices.Equal(calls, answered) {
			t.Errorf("message %d calls %v, its tool message answers %v", i, calls, answered)
		}
	}
}

func callIDs(m port.Message) []port.ToolCallID {
	var ids []port.ToolCallID

	for _, p := range m.Parts {
		if c, ok := p.(port.ToolCallPart); ok {
			ids = append(ids, c.Call.ID)
		}
	}

	return ids
}

func resultIDs(m port.Message) []port.ToolCallID {
	var ids []port.ToolCallID

	for _, p := range m.Parts {
		if r, ok := p.(port.ToolResultPart); ok {
			ids = append(ids, r.CallID)
		}
	}

	return ids
}

// lastResult returns the text of the result of call id in msgs.
func lastResult(msgs []port.Message, id port.ToolCallID) (port.ToolResultPart, bool) {
	for _, m := range slices.Backward(msgs) {
		for _, p := range m.Parts {
			if r, ok := p.(port.ToolResultPart); ok && r.CallID == id {
				return r, true
			}
		}
	}

	return port.ToolResultPart{}, false
}

func resultText(r port.ToolResultPart) string {
	var s string
	for _, p := range r.Parts {
		if t, ok := p.(port.TextPart); ok {
			s += t.Text
		}
	}

	return s
}

// reviewer is a scripted model that answers each Auto Review with the next
// answer queued by Review, or with allow once none is queued, and every
// other request from its script.
type reviewer struct {
	*model.Model

	mu sync.Mutex
	// +checklocks:mu
	queued []model.Answer
	// +checklocks:mu
	reviews []port.ModelRequest
}

var allowReview = model.Text(`{"verdict":"allow","reason":"Ordinary work for the task."}`)

// Review queues answers for the next Auto Reviews.
func (rv *reviewer) Review(answers ...model.Answer) {
	rv.mu.Lock()
	defer rv.mu.Unlock()

	rv.queued = append(rv.queued, answers...)
}

// Reviews returns every Auto Review request, in order.
func (rv *reviewer) Reviews() []port.ModelRequest {
	rv.mu.Lock()
	defer rv.mu.Unlock()

	return slices.Clone(rv.reviews)
}

func (rv *reviewer) Generate(ctx context.Context, req port.ModelRequest) iter.Seq2[port.ModelEvent, error] {
	if req.Instructions != app.ReviewInstructions {
		return rv.Model.Generate(ctx, req)
	}

	answer, queued := rv.take(req)
	if !queued {
		answer = allowReview
	}

	return func(yield func(port.ModelEvent, error) bool) {
		if answer.Wait != nil {
			select {
			case <-answer.Wait:
			case <-ctx.Done():
				yield(nil, context.Cause(ctx))

				return
			}
		}

		for _, e := range answer.Events {
			if !yield(e, nil) {
				return
			}
		}

		if answer.Err != nil {
			yield(nil, answer.Err)
		}
	}
}

// take records the review request req and returns the next queued answer,
// if any.
func (rv *reviewer) take(req port.ModelRequest) (model.Answer, bool) {
	rv.mu.Lock()
	defer rv.mu.Unlock()

	rv.reviews = append(rv.reviews, req)
	if len(rv.queued) == 0 {
		return model.Answer{}, false
	}

	answer := rv.queued[0]
	rv.queued = rv.queued[1:]

	return answer, true
}

// sendToBob calls the gated tool send.
var sendToBob = model.Call("call-1", "send", map[string]string{"to": "bob"})

func unknownCall(i int) port.ToolCall {
	return port.ToolCall{ID: port.ToolCallID(fmt.Sprintf("call-%d", i)), Name: "nothing", Args: json.RawMessage(`{}`)}
}

// keepImage stores data as an image of ada's account, as a tool result of
// her bot's would, and returns its ref.
func keepImage(t *testing.T, b *bots, data []byte) port.BlobRef {
	t.Helper()

	ref, err := b.repo.PutBlob(t.Context(), data)
	if err != nil {
		t.Fatalf("PutBlob: %v", err)
	}

	err = b.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.KeepImage(ctx, b.p.Account.ID, ref)
	})
	if err != nil {
		t.Fatalf("KeepImage: %v", err)
	}

	return ref
}
