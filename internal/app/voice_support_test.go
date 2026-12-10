package app_test

import (
	"context"
	"errors"
	"iter"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/fake/realtime"
	"gosuda.org/dalbang/internal/fake/speech"
	"gosuda.org/dalbang/internal/port"
)

var testRealtimeModel = port.ModelRef{Provider: port.ProviderXAI, ID: "grok-voice-test"}

// voiceBots is a bots rig whose app has a speech endpoint and a realtime
// model, and whose model answers the intent calls of pipeline
// conversations apart from its script.
type voiceBots struct {
	*bots
	speech   *speech.Speech
	realtime *realtime.Realtime
	intents  *intender
}

// newVoiceBots returns voiceBots under budget, whose realtime sessions
// answer with react. Make it inside a synctest bubble.
func newVoiceBots(t *testing.T, budget port.TokenBudget, react realtime.React) *voiceBots {
	t.Helper()

	sp := &speech.Speech{}
	rt := realtime.New(testRealtimeModel, react)
	m := model.New(port.ModelCapabilities{Computer: port.ComputerFunctions}, testModel)
	rv := &reviewer{Model: m}
	in := &intender{next: rv}
	r := newRigWith(t, nil, app.Agent{Budget: budget, Speech: sp, Realtime: rt, Model: in})
	b := &bots{rig: r, model: m, reviewer: rv, sent: app.AddGatedTool(r.app)}
	b.p = r.person("ada")

	bot, err := r.app.CreateBot(t.Context(), b.p, port.BotSettings{Name: "Dal", Model: testModel, Instructions: "Help Ada."})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	b.bot = bot

	return &voiceBots{bots: b, speech: sp, realtime: rt, intents: in}
}

// intender answers each intent call with the next answer queued by Intend,
// or with none of the two functions once none is queued, and passes every
// other request on.
type intender struct {
	next port.Model

	mu sync.Mutex
	// +checklocks:mu
	queued []model.Answer
	// +checklocks:mu
	asked []port.ModelRequest
}

// noCommand is an intent call's answer that calls neither function.
var noCommand = model.Answer{Events: []port.ModelEvent{model.Usage, port.StopEndTurn}}

// command is an intent call's answer that calls the function name.
func command(name port.ToolName) model.Answer {
	return model.Calls(model.Call("call-intent", name, map[string]any{}))
}

func (in *intender) Intend(answers ...model.Answer) {
	in.mu.Lock()
	defer in.mu.Unlock()

	in.queued = append(in.queued, answers...)
}

// Asked returns every intent call, in order.
func (in *intender) Asked() []port.ModelRequest {
	in.mu.Lock()
	defer in.mu.Unlock()

	return slices.Clone(in.asked)
}

func (in *intender) Offered() []port.ModelRef { return in.next.Offered() }

func (in *intender) Capabilities(m port.ModelRef) (port.ModelCapabilities, error) {
	return in.next.Capabilities(m)
}

func (in *intender) Generate(ctx context.Context, req port.ModelRequest) iter.Seq2[port.ModelEvent, error] {
	if req.Instructions != app.VoiceIntentInstructions {
		return in.next.Generate(ctx, req)
	}

	answer, queued := in.take(req)
	if !queued {
		answer = noCommand
	}

	return func(yield func(port.ModelEvent, error) bool) {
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

// take records the intent call req and returns the next queued answer, if
// any.
func (in *intender) take(req port.ModelRequest) (model.Answer, bool) {
	in.mu.Lock()
	defer in.mu.Unlock()

	in.asked = append(in.asked, req)
	if len(in.queued) == 0 {
		return model.Answer{}, false
	}

	answer := in.queued[0]
	in.queued = in.queued[1:]

	return answer, true
}

// errHungUp is what the client's recv returns once the test ends the
// conversation.
var errHungUp = errors.New("the client hung up")

// voiceCall is one Converse of ada's with her bot, driven as her client
// would: the test says what the client sends and reads what it got.
type voiceCall struct {
	t      *testing.T
	inputs chan port.VoiceInput
	hangUp context.CancelFunc
	ended  chan error
	// hungUp ends when the test hangs up, which is when Recv fails.
	hungUp context.Context
	run    sync.WaitGroup

	mu sync.Mutex
	// +checklocks:mu
	got []port.VoiceOutput
	// +checklocks:mu
	onSend func(port.VoiceOutput)
}

// converse starts a conversation of b's person with b's bot in mode.
func (b *voiceBots) converse(mode port.VoiceMode) *voiceCall {
	b.t.Helper()

	return b.converseAs(b.p, mode)
}

func (b *voiceBots) converseAs(p port.Principal, mode port.VoiceMode) *voiceCall {
	b.t.Helper()

	ctx, cancel := context.WithCancel(b.t.Context())
	c := &voiceCall{t: b.t, inputs: make(chan port.VoiceInput), hangUp: cancel, ended: make(chan error, 1), hungUp: ctx}

	c.run.Go(func() {
		c.ended <- b.app.Converse(ctx, p, port.VoiceSetup{Bot: b.bot.ID, Mode: mode}, c)
	})

	b.t.Cleanup(func() {
		cancel()
		c.run.Wait()
		wantInStep(b.t, c.outputs())
	})
	synctest.Wait()

	return c
}

// Recv returns what the test sends, until it hangs up.
func (c *voiceCall) Recv(ctx context.Context) (port.VoiceInput, error) {
	select {
	case in := <-c.inputs:
		return in, nil
	case <-c.hungUp.Done():
		return nil, errHungUp
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// Send keeps out, as the client got it.
func (c *voiceCall) Send(out port.VoiceOutput) error {
	c.mu.Lock()
	c.got = append(c.got, out)
	hook := c.onSend
	c.mu.Unlock()

	if hook != nil {
		hook(out)
	}

	return nil
}

// send sends ins as the client and waits for the conversation to settle.
func (c *voiceCall) send(ins ...port.VoiceInput) {
	c.t.Helper()

	for _, in := range ins {
		c.inputs <- in
	}

	synctest.Wait()
}

// say sends words as one utterance.
func (c *voiceCall) say(words string) {
	c.t.Helper()

	c.send(port.VoiceAudio{Audio: speech.Say(words)}, port.VoiceEndOfSpeech{})
}

// outputs returns what the client got so far.
func (c *voiceCall) outputs() []port.VoiceOutput {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.got)
}

// end hangs up and returns what Converse returned.
func (c *voiceCall) end() error {
	c.hangUp()

	return <-c.ended
}

// result returns what Converse returned on its own, failing the test when
// it still runs.
func (c *voiceCall) result() error {
	c.t.Helper()

	synctest.Wait()

	select {
	case err := <-c.ended:
		return err
	default:
		c.t.Fatal("the conversation goes on")

		return nil
	}
}

// outputsOf returns the outputs of type T the client got.
func outputsOf[T port.VoiceOutput](c *voiceCall) []T {
	var out []T

	for _, o := range c.outputs() {
		if v, ok := o.(T); ok {
			out = append(out, v)
		}
	}

	return out
}

// heardText is the words of the audio the client got of reply.
func heardText(c *voiceCall, reply port.VoiceReplyID) string {
	var audio port.Audio

	for _, s := range outputsOf[port.VoiceSpeech](c) {
		if s.Reply == reply {
			audio = append(audio, s.Audio...)
		}
	}

	return speech.Words(audio)
}
