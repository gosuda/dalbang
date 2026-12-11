package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	nethttp "net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

var scriptedModel = port.ModelRef{Provider: port.ProviderXAI, ID: "grok-scripted"}

// TestAgent_endToEnd runs a bot the way its client does, through serve's
// wiring: dal storage, the app, the HTTP API and the bot's events socket,
// with the scripted model in place of a provider and the fake computer
// behind rfb.Dialer. Asked to open example.com, the bot wakes its owner's
// computer, takes a screenshot scaled to the model's limit, then in one call
// moves, clicks where the screenshot showed, types and presses a chord, and
// answers. Web search taints every turn, so the call that acts waits on a
// card until Ada allows it. A call with an action the computer tool refuses
// fails and sends nothing. The socket shows each step as it commits, and the
// task ends Done with the answer.
func TestAgent_endToEnd(t *testing.T) {
	desktop := testDesktop()
	host := computer.NewHost(desktop, nil)
	m := scripted()
	s := startInProcess(t, t.TempDir(), app.Computers{Host: host, Screens: rfb.Dialer{}}, withModel(m))
	_, ada := s.claim(t)
	owner := s.me(t, ada).ID

	offers := decodeAnswer[modelsBody](t, s.expect(t, get("/v1/models").as(ada.AccessToken), nethttp.StatusOK))
	if len(offers.Models) != 1 || offers.Models[0].Model != scriptedModel || !offers.Models[0].Computer {
		t.Fatalf("GET /v1/models: %+v, want the scripted model, which can use the computer", offers)
	}

	bot := s.createBot(t, ada)
	events := watchBot(t, s, bot, ada)

	const answer = "The heading is Example Domain."
	m.Script(
		model.Calls(computerCall("call-look", map[string]any{"actions": []map[string]any{{"type": "screenshot"}}})),
		allowReview,
		model.Calls(computerCall("call-act", map[string]any{"actions": []map[string]any{
			{"type": "move", "at": map[string]int{"x": 2, "y": 2}},
			{"type": "click", "at": map[string]int{"x": 10, "y": 6}},
			{"type": "type", "text": "ok"},
			{"type": "key", "keys": []string{"ctrl", "a"}},
		}})),
		allowReview,
		model.Calls(computerCall("call-refused", map[string]any{"actions": []map[string]any{
			{"type": "type", "text": "no"},
			{"type": "click", "button": "thumb"},
		}})),
		model.Text(answer),
	)

	task := s.post(t, ada, bot, "open example.com and tell me the heading")
	seen := events.until(t, func(e eventFrame) bool { return e.Kind == port.KindApprovalRequested })

	card := decodePayload[port.ApprovalCard](t, seen[len(seen)-1])
	if card.Call != "call-act" {
		t.Fatalf("the card is for %s, want call-act", card.Call)
	}

	s.expect(t, post("/v1/approvals/"+string(card.ID)+"/decision", map[string]string{"verdict": "allow_once"}).as(ada.AccessToken), nethttp.StatusNoContent)
	seen = append(seen, events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, task) })...)
	wantComputerTask(t, seen, task, answer)

	// The model reads screenshots at most 48 pixels wide, half the 96-pixel
	// desktop, so (10, 6) on the screenshot is (20, 12) on the screen. The
	// keysyms are X's: o, k, Control_L and a. The refused call sends none.
	want := []string{"press 20,12", "key 0x6f", "key 0x6b", "key 0xffe3", "key 0x61"}
	if got := presses(running(t, host, owner).Inputs()); !slices.Equal(got, want) {
		t.Errorf("button and key presses %v, want %v", got, want)
	}

	wantComputerRequests(t, m.Requests())
	wantUsage(t, s, ada, len(m.Requests()))
}

// wantUsage checks that GET /v1/usage counts calls model answers of
// model.Usage each, this calendar month in UTC, with no budget set.
func wantUsage(t *testing.T, s *inProcess, session sessionBody, calls int) {
	t.Helper()

	usage := decodeAnswer[usageBody](t, s.expect(t, get("/v1/usage").as(session.AccessToken), nethttp.StatusOK))
	n := int64(calls)
	want := port.TokenUsage{Input: n * model.Usage.Input, CachedInput: n * model.Usage.CachedInput, Output: n * model.Usage.Output}

	if usage.Tokens != want || usage.Budget != 0 || usage.Reached {
		t.Errorf("GET /v1/usage: %+v, want %+v of %d calls and no budget", usage, want, calls)
	}

	now := time.Now()
	if y, m, _ := usage.From.UTC().Date(); !usage.From.Equal(time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)) ||
		!usage.To.Equal(usage.From.AddDate(0, 1, 0)) || now.Before(usage.From) || !now.Before(usage.To) {
		t.Errorf("GET /v1/usage spans [%v, %v), want the UTC calendar month that holds %v", usage.From, usage.To, now)
	}
}

// wantComputerTask checks the events of the end-to-end task: its moves, both
// computer calls succeeding, and the answer.
func wantComputerTask(t *testing.T, seen []eventFrame, task port.TaskID, answer string) {
	t.Helper()

	// The first call finds the computer Absent, so the task waits, Blocked,
	// while it wakes; the second waits on its card.
	wantStates(t, seen, task, "idle>thinking", "thinking>working", "working>blocked", "blocked>working", "working>thinking",
		"thinking>working", "working>waiting", "waiting>working", "working>thinking", "thinking>working", "working>thinking", "thinking>done")

	for _, call := range []port.ToolCallID{"call-look", "call-act"} {
		if got := callStatus(t, seen, call); got != port.CallSucceeded {
			t.Errorf("call %s ended %q, want succeeded", call, got)
		}
	}

	if got := callStatus(t, seen, "call-refused"); got != port.CallFailed {
		t.Errorf("call call-refused ended %q, want failed", got)
	}

	if said := assistantText(t, seen, task); !slices.Equal(said, []string{answer}) {
		t.Errorf("the bot said %q, want %q", said, answer)
	}
}

// wantComputerRequests checks that the task asked the scripted model four
// times, with web search and the computer tool offered, and for an Auto
// Review of each of the two calls that ran, with nothing to call.
func wantComputerRequests(t *testing.T, reqs []port.ModelRequest) {
	t.Helper()

	reviews := slices.DeleteFunc(slices.Clone(reqs), func(r port.ModelRequest) bool { return len(r.Tools) > 0 })
	if len(reqs) != 6 || len(reviews) != 2 || reqs[0].Model != scriptedModel || !reqs[0].Search.Web {
		t.Fatalf("the model got %d requests, %d of them reviews, the first %+v; want 4 turns with web search and 2 reviews", len(reqs), len(reviews), reqs[0])
	}

	if !slices.ContainsFunc(reqs[0].Tools, func(s port.ToolSpec) bool { return s.Name == port.ComputerToolName }) {
		t.Errorf("the request offered %v, want the computer tool among them", reqs[0].Tools)
	}
}

// TestAgent_stopMidTask: Stop ends a task while its model call is under
// way: the call is cancelled, the task ends Done and stopped, and the bot
// takes the next message as a new task.
func TestAgent_stopMidTask(t *testing.T) {
	m := scripted()
	s := startInProcess(t, t.TempDir(), app.Computers{}, withModel(m))
	_, ada := s.claim(t)
	bot := s.createBot(t, ada)
	events := watchBot(t, s, bot, ada)

	m.Script(model.Hold())
	asked := m.Asked()
	task := s.post(t, ada, bot, "open example.com and tell me the heading")

	select {
	case <-asked:
	case <-time.After(30 * time.Second):
		t.Fatal("the model was not asked within 30 seconds")
	}

	s.expect(t, post("/v1/tasks/"+string(task)+"/stop", nil).as(ada.AccessToken), nethttp.StatusNoContent)

	seen := events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, task) })
	end := stateChanges(t, seen, task)
	if last := end[len(end)-1]; last.To != port.TaskDone || !last.Stopped {
		t.Errorf("the task ended %+v, want done and stopped", last)
	}

	m.Script(model.Text("Here again."))
	if next := s.post(t, ada, bot, "Are you there?"); next == task {
		t.Errorf("the message after the stop joined the stopped task %s", task)
	}
}

// TestAgent_resumesAfterRestart: a task under way when the server stops is
// left open, and the next start on the same data takes it up without a new
// message: the task asks the model again and ends Done with its answer.
func TestAgent_resumesAfterRestart(t *testing.T) {
	dir := t.TempDir()
	m := scripted()
	first := startInProcess(t, dir, app.Computers{}, withModel(m))
	_, ada := first.claim(t)
	bot := first.createBot(t, ada)

	m.Script(model.Hold())
	asked := m.Asked()
	task := first.post(t, ada, bot, "open example.com and tell me the heading")

	select {
	case <-asked:
	case <-time.After(30 * time.Second):
		t.Fatal("the model was not asked within 30 seconds")
	}

	if err := first.stop(t); err != nil {
		t.Fatalf("stop: %v", err)
	}

	const answer = "The heading is Example Domain."
	m.Script(model.Text(answer))

	second := startInProcess(t, dir, app.Computers{}, withModel(m))
	seen := watchBot(t, second, bot, ada).until(t, func(e eventFrame) bool { return isTaskEnd(t, e, task) })

	if end := stateChanges(t, seen, task); end[len(end)-1].To != port.TaskDone {
		t.Errorf("the task ended %+v, want done", end[len(end)-1])
	}

	if said := assistantText(t, seen, task); !slices.Equal(said, []string{answer}) {
		t.Errorf("the bot said %q after the restart, want %q", said, answer)
	}
}

// TestAgent_noProviderKey: a server whose config gives no provider a key
// starts and serves, offers no model, and refuses a new bot with an invalid
// model whose message tells the operator's fix.
func TestAgent_noProviderKey(t *testing.T) {
	s := startInProcess(t, t.TempDir(), app.Computers{}, config{}.agent)
	_, ada := s.claim(t)

	offers := decodeAnswer[modelsBody](t, s.expect(t, get("/v1/models").as(ada.AccessToken), nethttp.StatusOK))
	if len(offers.Models) != 0 {
		t.Errorf("GET /v1/models: %+v, want none", offers)
	}

	refused := decodeAnswer[errorBody](t, s.expect(t, post("/v1/bots", botSettingsBody{Name: "Dal", Model: scriptedModel}).as(ada.AccessToken), nethttp.StatusBadRequest))
	if refused.Code != "invalid" || !strings.HasPrefix(refused.Message, "model: ") || !strings.Contains(refused.Message, "API key") {
		t.Errorf("POST /v1/bots: %+v, want invalid model naming the API key to set", refused)
	}

	if !strings.Contains(s.logs.String(), "no model is offered") {
		t.Errorf("the server did not log that it offers no model:\n%s", s.logs)
	}
}

// TestConfig_agent: each provider with a key offers its models, the
// default first and the rest in the config's order, a provider without a
// key offers nothing and is logged, and Auto Review asks the model
// auto_review_model names.
func TestConfig_agent(t *testing.T) {
	key := rand.Text()
	grok := modelConfig{ID: "grok-5", ImageInput: true, Computer: port.ComputerFunctions, ScreenshotLongEdge: 1280, ScreenshotPixels: 1 << 20, XSearch: true}
	mini := modelConfig{ID: "grok-5-mini"}
	claude := modelConfig{ID: "claude-opus-5-5", ImageInput: true, Computer: port.ComputerFunctions, ScreenshotLongEdge: 1568, ScreenshotPixels: 1150000}

	var c config
	c.Providers.XAI = provider{APIKey: key, Models: []modelConfig{grok, mini}}
	c.Providers.OpenAI = provider{Models: []modelConfig{{ID: "gpt-6"}}}
	c.Providers.Anthropic = provider{APIKey: key, Models: []modelConfig{claude}}
	c.DefaultModel = "anthropic/claude-opus-5-5"
	c.AutoReviewModel = "xai/grok-5-mini"
	c.Media = mediaModels{Image: "openai/gpt-image-2", Video: "xai/grok-imagine-video"}

	var logs logBuffer

	ag, err := c.agent(memrepo.New(), slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("agent: %v", err)
	}

	want := []port.ModelRef{
		{Provider: port.ProviderAnthropic, ID: claude.ID},
		{Provider: port.ProviderXAI, ID: grok.ID},
		{Provider: port.ProviderXAI, ID: mini.ID},
	}
	if got := ag.Model.Offered(); !slices.Equal(got, want) {
		t.Errorf("Offered = %v, want %v", got, want)
	}

	if ag.ReviewModel != want[2] {
		t.Errorf("ReviewModel = %v, want %v, as auto_review_model names it", ag.ReviewModel, want[2])
	}

	if caps, err := ag.Model.Capabilities(want[1]); err != nil || caps != grok.capabilities() {
		t.Errorf("Capabilities of %v = %+v, %v; want %+v", want[1], caps, err, grok.capabilities())
	}

	if _, err := ag.Model.Capabilities(port.ModelRef{Provider: port.ProviderOpenAI, ID: "gpt-6"}); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("Capabilities of a model whose provider has no key: %v, want not found", err)
	}

	wantLeftOut(t, ag, logs.String())
}

// wantLeftOut checks that TestConfig_agent's keyless OpenAI offers no image
// model and that the log says both its models and its image model were
// left out.
func wantLeftOut(t *testing.T, ag app.Agent, logs string) {
	t.Helper()

	if ag.Media == nil || ag.Media.Offers(port.MediaImage) || !ag.Media.Offers(port.MediaVideo) {
		t.Errorf("media %+v, want the video model only: the image model's provider has no key", ag.Media)
	}

	for _, left := range []string{"openai", "media.image"} {
		if !strings.Contains(logs, left) {
			t.Errorf("the log does not say %s was left out:\n%s", left, logs)
		}
	}
}

// TestConfig_agentRefuses: a model the provider cannot have, such as Claude
// with X search, fails naming the provider and without quoting the key.
func TestConfig_agentRefuses(t *testing.T) {
	key := rand.Text()

	var c config
	c.Providers.Anthropic = provider{APIKey: key, Models: []modelConfig{{ID: "claude-opus-5-5", XSearch: true}}}

	_, err := c.agent(memrepo.New(), slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "providers.anthropic") || strings.Contains(err.Error(), key) {
		t.Errorf("agent with X search on Claude: %v, want an error naming providers.anthropic without the key", err)
	}
}

// scripted is a model that reads 48 by 32 screenshots and uses the computer
// as a function, as xAI's models do.
func scripted() *model.Model {
	return model.New(port.ModelCapabilities{
		ImageInput: true,
		Computer:   port.ComputerFunctions,
		Screenshot: port.ScreenshotLimit{LongEdge: 48, Pixels: 48 * 32},
		Search:     port.SearchSources{Web: true},
	}, scriptedModel)
}

// allowReview is Auto Review's allow, the answer the scripted model gives
// to each review request, which comes right after the call it reviews.
var allowReview = model.Text(`{"verdict":"allow","reason":"Ordinary work for the task."}`)

// withModel builds the agent as serve does from a config with no provider,
// with m as its model.
func withModel(m port.Model) agentFor {
	return func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Model = m

		return ag, err
	}
}

func computerCall(id port.ToolCallID, args map[string]any) port.ToolCall {
	return model.Call(id, port.ComputerToolName, args)
}

// The wire shapes of the bot API.
type (
	botSettingsBody struct {
		Name         string        `json:"name"`
		Model        port.ModelRef `json:"model"`
		Instructions string        `json:"instructions"`
	}
	botBody struct {
		ID port.BotID `json:"id"`
	}
	postedBody struct {
		Task port.TaskID `json:"task_id"`
	}
	usageBody struct {
		From    time.Time        `json:"from"`
		To      time.Time        `json:"to"`
		Tokens  port.TokenUsage  `json:"tokens"`
		Budget  port.TokenBudget `json:"budget"`
		Reached bool             `json:"reached"`
	}
	modelsBody struct {
		Models []struct {
			Model    port.ModelRef `json:"model"`
			Computer bool          `json:"computer"`
		} `json:"models"`
	}
	eventFrame struct {
		Type        string          `json:"type"`
		Seq         int64           `json:"seq"`
		Time        *string         `json:"time,omitempty"`
		Kind        port.EventKind  `json:"kind"`
		KindVersion int             `json:"kind_version"`
		Payload     json.RawMessage `json:"payload"`
	}
)

func (s *inProcess) createBot(t *testing.T, session sessionBody) port.BotID {
	t.Helper()

	settings := botSettingsBody{Name: "Dal", Model: scriptedModel, Instructions: "Help Ada."}

	return decodeAnswer[botBody](t, s.expect(t, post("/v1/bots", settings).as(session.AccessToken), nethttp.StatusCreated)).ID
}

func (s *inProcess) post(t *testing.T, session sessionBody, bot port.BotID, text string) port.TaskID {
	t.Helper()

	msg := map[string]string{"text": text}

	return decodeAnswer[postedBody](t, s.expect(t, post("/v1/bots/"+string(bot)+"/messages", msg).as(session.AccessToken), nethttp.StatusCreated)).Task
}

// botEvents is a client's events socket on one bot. A goroutine reads the
// socket for as long as the test runs, so that it answers the server's pings
// between the reads of a test: the server drops a client that does not, and a
// test that hibernates and wakes a real computer between two tasks is silent
// for longer than the server waits.
type botEvents struct {
	frames chan frameRead
}

// frameRead is what one read of the socket returned.
type frameRead struct {
	data []byte
	err  error
}

func watchBot(t *testing.T, s *inProcess, bot port.BotID, session sessionBody) *botEvents {
	t.Helper()

	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(s.base, "http")+"/v1/bots/"+string(bot)+"/events", nil)
	if err != nil {
		t.Fatalf("dial the bot's events: %v", err)
	}

	var reader sync.WaitGroup

	t.Cleanup(func() {
		_ = conn.CloseNow()

		reader.Wait()
	})

	auth, err := json.Marshal(map[string]string{"type": "auth", "access_token": session.AccessToken})
	if err != nil {
		t.Fatal(err)
	}

	if err := conn.Write(t.Context(), websocket.MessageText, auth); err != nil {
		t.Fatalf("authenticate the bot's events: %v", err)
	}

	// A test reads far fewer frames than this holds; a full queue would block
	// the reader, and with it the pongs.
	frames := make(chan frameRead, 1<<12)

	reader.Go(func() {
		for {
			_, data, err := conn.Read(t.Context())

			select {
			case frames <- frameRead{data: data, err: err}:
			case <-t.Context().Done():
				return
			}

			if err != nil {
				return
			}
		}
	})

	return &botEvents{frames: frames}
}

// next returns the next event of the socket, after the count the test has
// read, and ends the test when the socket or ctx does.
func (b *botEvents) next(ctx context.Context, t *testing.T, count int) eventFrame {
	t.Helper()

	var read frameRead

	select {
	case read = <-b.frames:
	case <-ctx.Done():
		t.Fatalf("read the bot's events after %d: %v", count, context.Cause(ctx))
	}

	if read.err != nil {
		t.Fatalf("read the bot's events after %d: %v", count, read.err)
	}

	var e eventFrame
	if err := json.Unmarshal(read.data, &e); err != nil || e.Type != "event" {
		t.Fatalf("frame %s, want an event", read.data)
	}

	return e
}

// until reads events until done holds for one, and returns every event
// read, that one last. Their seqs must rise.
func (b *botEvents) until(t *testing.T, done func(eventFrame) bool) []eventFrame {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	var seen []eventFrame

	for {
		e := b.next(ctx, t, len(seen))

		if len(seen) > 0 && e.Seq <= seen[len(seen)-1].Seq {
			t.Fatalf("event seq %d after %d", e.Seq, seen[len(seen)-1].Seq)
		}

		seen = append(seen, e)
		if done(e) {
			return seen
		}
	}
}

func decodePayload[P any](t *testing.T, e eventFrame) P {
	t.Helper()

	var p P
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		t.Fatalf("decode %s %s: %v", e.Kind, e.Payload, err)
	}

	return p
}

func isTaskEnd(t *testing.T, e eventFrame, task port.TaskID) bool {
	if e.Kind != port.KindTaskStateChanged {
		return false
	}

	c := decodePayload[port.TaskStateChanged](t, e)

	return c.Task == task && (c.To == port.TaskDone || c.To == port.TaskFailed)
}

func stateChanges(t *testing.T, seen []eventFrame, task port.TaskID) []port.TaskStateChanged {
	t.Helper()

	var changes []port.TaskStateChanged

	for _, e := range seen {
		if e.Kind == port.KindTaskStateChanged {
			if c := decodePayload[port.TaskStateChanged](t, e); c.Task == task {
				changes = append(changes, c)
			}
		}
	}

	return changes
}

// wantStates compares the moves of task, each "from>to", with want.
func wantStates(t *testing.T, seen []eventFrame, task port.TaskID, want ...string) {
	t.Helper()

	var got []string
	for _, c := range stateChanges(t, seen, task) {
		got = append(got, string(c.From)+">"+string(c.To))
	}

	if !slices.Equal(got, want) {
		t.Errorf("the task moved %v, want %v", got, want)
	}
}

// callStatus returns how call ended, empty when it did not.
func callStatus(t *testing.T, seen []eventFrame, call port.ToolCallID) port.ToolCallStatus {
	t.Helper()

	for _, e := range seen {
		if e.Kind == port.KindToolFinished {
			if f := decodePayload[port.ToolFinished](t, e); f.Call == call {
				return f.Status
			}
		}
	}

	return ""
}

func assistantText(t *testing.T, seen []eventFrame, task port.TaskID) []string {
	t.Helper()

	var said []string

	for _, e := range seen {
		if e.Kind == port.KindMessagePosted {
			if p := decodePayload[port.MessagePosted](t, e); p.Task == task && p.From == port.MessageAssistant {
				said = append(said, p.Text)
			}
		}
	}

	return said
}

// presses lists, in order, the button presses of the RFB PointerEvent
// messages among inputs and the key presses of their KeyEvent messages.
func presses(inputs [][]byte) []string {
	const (
		keyEvent, keyEventBytes         = 4, 8
		pointerEvent, pointerEventBytes = 5, 6
	)

	var got []string

	for _, msg := range inputs {
		switch {
		case len(msg) == pointerEventBytes && msg[0] == pointerEvent && msg[1] != 0:
			got = append(got, fmt.Sprintf("press %d,%d", binary.BigEndian.Uint16(msg[2:4]), binary.BigEndian.Uint16(msg[4:6])))
		case len(msg) == keyEventBytes && msg[0] == keyEvent && msg[1] != 0:
			got = append(got, fmt.Sprintf("key %#x", binary.BigEndian.Uint32(msg[4:8])))
		}
	}

	return got
}

// toolResults is the text of each tool result in req's transcript, and
// whether it carries an image.
func toolResults(req port.ModelRequest) (map[port.ToolCallID]string, map[port.ToolCallID]bool) {
	texts, images := map[port.ToolCallID]string{}, map[port.ToolCallID]bool{}

	for _, msg := range req.Transcript {
		for _, r := range msg.Parts {
			if r, ok := r.(port.ToolResultPart); ok {
				texts[r.CallID], images[r.CallID] = resultParts(r)
			}
		}
	}

	return texts, images
}

func resultParts(r port.ToolResultPart) (text string, image bool) {
	for _, p := range r.Parts {
		switch p := p.(type) {
		case port.TextPart:
			text += p.Text
		case port.ImagePart:
			image = true
		}
	}

	return text, image
}
