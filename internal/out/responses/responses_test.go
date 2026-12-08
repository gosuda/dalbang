package responses_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/out/responses"
	"gosuda.org/dalbang/internal/port"
)

// The output items of the fixtures, as the tests expect them back.
const (
	reasoningItem = `{"id":"rs_01","type":"reasoning","summary":[],"encrypted_content":"gAAAAB-reasoning-01"}`
	webSearchItem = `{"id":"ws_01","type":"web_search_call","status":"completed","action":{"type":"search","query":"capital of France"}}`
	messageItem   = `{"id":"msg_01","type":"message","role":"assistant","status":"completed","phase":"final_answer","content":[{"type":"output_text","text":"Paris is the capital of France.","annotations":[{"type":"url_citation","url":"https://en.wikipedia.org/wiki/Paris","title":"Paris - Wikipedia","start_index":0,"end_index":5}],"logprobs":[]}]}`
	computerItem  = `{"id":"cu_03","type":"computer_call","call_id":"call_03","status":"completed","pending_safety_checks":[],"actions":[{"type":"click","button":"left","x":0,"y":412,"keys":null},{"type":"type","text":"dalbang <docs> & notes"},{"type":"keypress","keys":["CTRL","S"]},{"type":"screenshot"}]}`
)

func userText(text string) port.Message {
	return port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: text}}}
}

// TestGenerate_text: an answer's text arrives as deltas, then as one
// TextPart that keeps the provider's message item and its citations; the
// reasoning and the search call it ran are kept as continuations of the
// model that made them, in the order the model wrote them; the usage
// precedes the StopReason that ends the answer.
func TestGenerate_text(t *testing.T) {
	m, fake := newModel(t, port.ProviderOpenAI, memrepo.New(), fixture(t, "text.sse"))

	events, err := collect(t, m.Generate(t.Context(), port.ModelRequest{
		Model: gpt, Instructions: "Answer briefly.", Transcript: []port.Message{userText("Capital of France?")},
		MaxOutputTokens: 2048, Search: port.SearchSources{Web: true},
	}))
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	checkEvents(t, events, []port.ModelEvent{
		port.TextDelta{Text: "Paris is "},
		port.TextDelta{Text: "the capital of France."},
		native(gpt, reasoningItem),
		native(gpt, webSearchItem),
		port.TextPart{
			Text:      "Paris is the capital of France.",
			Native:    native(gpt, messageItem),
			Citations: []port.Citation{{URL: "https://en.wikipedia.org/wiki/Paris", Title: "Paris - Wikipedia"}},
		},
		port.TokenUsage{Input: 1200, CachedInput: 1000, Output: 85},
		port.StopEndTurn,
	})

	body := fake.only()
	if body.Model != gpt.ID || body.Instructions != "Answer briefly." || body.MaxOutputTokens != 2048 {
		t.Errorf("model %q, instructions %q, max_output_tokens %d: want the request's", body.Model, body.Instructions, body.MaxOutputTokens)
	}

	wantTools := []string{`{"type":"web_search"}`}
	checkItems(t, "tools", body.Tools, wantTools)
	checkItems(t, "input", body.Input, []string{`{"type":"message","role":"user","content":[{"type":"input_text","text":"Capital of France?"}]}`})
}

func checkItems(t *testing.T, what string, got []json.RawMessage, want []string) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("%s has %d items, want %d:\n got %s\nwant %s", what, len(got), len(want), got, want)
	}

	for i := range want {
		if !jsonEqual(t, got[i], []byte(want[i])) {
			t.Errorf("%s item %d:\n got %s\nwant %s", what, i, got[i], want[i])
		}
	}
}

// TestGenerate_functionCall: a function call comes out with the arguments
// exactly as the model wrote them, and an answer holding one stops for its
// result.
func TestGenerate_functionCall(t *testing.T) {
	m, _ := newModel(t, port.ProviderXAI, memrepo.New(), fixture(t, "function_call.sse"))

	events, err := collect(t, m.Generate(t.Context(), port.ModelRequest{
		Model: grok, Transcript: []port.Message{userText("Read my notes.")},
		Tools: []port.ToolSpec{{Name: "read_file", Description: "Read a file.", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}))
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	args := `{"path":"/workspace/notes.md"}`
	checkEvents(t, events, []port.ModelEvent{
		native(grok, `{"id":"rs_02","type":"reasoning","summary":[],"encrypted_content":"xai-encrypted-02","status":"completed"}`),
		port.ToolCallPart{
			Call:   port.ToolCall{ID: "call_02", Name: "read_file", Args: json.RawMessage(args)},
			Native: native(grok, `{"id":"fc_02","type":"function_call","call_id":"call_02","name":"read_file","arguments":"{\"path\":\"/workspace/notes.md\"}","status":"completed"}`),
		},
		port.TokenUsage{Input: 800, Output: 60},
		port.StopToolUse,
	})

	if call, ok := events[1].(port.ToolCallPart); !ok || string(call.Call.Args) != args {
		t.Errorf("the call's arguments are %s, want the model's bytes %s", call.Call.Args, args)
	}
}

// TestGenerate_stopReasons: an answer cut short by the output cap and one
// the model refused end with their own reasons, and keep their text.
func TestGenerate_stopReasons(t *testing.T) {
	cases := []struct {
		fixture string
		text    string
		usage   port.TokenUsage
		stop    port.StopReason
	}{
		{"incomplete.sse", "The report begins", port.TokenUsage{Input: 50, Output: 16}, port.StopMaxTokens},
		{"refusal.sse", "I cannot help with that.", port.TokenUsage{Input: 40, Output: 8}, port.StopRefusal},
	}

	for _, tc := range cases {
		m, _ := newModel(t, port.ProviderOpenAI, memrepo.New(), fixture(t, tc.fixture))

		events, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Transcript: []port.Message{userText("Go on.")}}))
		if err != nil {
			t.Fatalf("%s: Generate failed: %v", tc.fixture, err)
		}

		if len(events) != 4 {
			t.Fatalf("%s: got %#v, want a delta, a TextPart, the usage and the stop", tc.fixture, events)
		}

		text, ok := events[1].(port.TextPart)
		if !ok || text.Text != tc.text || events[0] != (port.TextDelta{Text: tc.text}) || events[2] != tc.usage || events[3] != tc.stop {
			t.Errorf("%s: got %#v, want text %q, usage %+v and stop %s", tc.fixture, events, tc.text, tc.usage, tc.stop)
		}
	}
}

// TestGenerate_cutFunctionCall: a function call that the output cap cut in
// its arguments is kept with empty arguments and without its item, which
// is not valid to send back, and the answer stops on the cap, so the agent
// loop answers the call as not run.
func TestGenerate_cutFunctionCall(t *testing.T) {
	item := `{"id":"fc_c","type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"/ho","status":"incomplete"}`
	stream := "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"sequence_number\":1,\"response\":" +
		"{\"id\":\"resp_c\",\"object\":\"response\",\"created_at\":1765180800,\"model\":\"grok-5\",\"status\":\"incomplete\"," +
		"\"output\":[" + item + "],\"usage\":{\"input_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":0},\"output_tokens\":5," +
		"\"output_tokens_details\":{\"reasoning_tokens\":0},\"total_tokens\":15},\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n"
	m, _ := newModel(t, port.ProviderXAI, memrepo.New(), streamOf(stream))

	events, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: grok, Transcript: []port.Message{userText("Read my notes.")}}))
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	checkEvents(t, events, []port.ModelEvent{
		port.ToolCallPart{Call: port.ToolCall{ID: "call_1", Name: "read_file", Args: json.RawMessage(`{}`)}},
		port.TokenUsage{Input: 10, Output: 5},
		port.StopMaxTokens,
	})
}

// TestGenerate_xSearch: xAI's X and web searches run on the provider and are
// kept as continuations, and the post the model cites comes back as a
// citation of its text.
func TestGenerate_xSearch(t *testing.T) {
	m, fake := newModel(t, port.ProviderXAI, memrepo.New(), fixture(t, "x_search.sse"))

	events, err := collect(t, m.Generate(t.Context(), port.ModelRequest{
		Model: grok, Transcript: []port.Message{userText("Did dalbang ship?")}, Search: port.SearchSources{Web: true, X: true},
	}))
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	if len(events) != 6 {
		t.Fatalf("got %#v, want a delta, two continuations, a TextPart, the usage and the stop", events)
	}

	for i, kind := range []string{"custom_tool_call", "web_search_call"} {
		c, ok := events[1+i].(port.Continuation)
		if !ok || c.Producer != grok || !strings.Contains(string(c.Data), `"type":"`+kind) {
			t.Errorf("event %d is %#v, want the %s item as a continuation of %v", 1+i, events[1+i], kind, grok)
		}
	}

	text, _ := events[3].(port.TextPart)
	if want := []port.Citation{{URL: "https://x.com/i/status/1", Title: "1"}}; fmt.Sprint(text.Citations) != fmt.Sprint(want) {
		t.Errorf("citations = %+v, want %+v", text.Citations, want)
	}

	checkItems(t, "tools", fake.only().Tools, []string{`{"type":"web_search"}`, `{"type":"x_search"}`})
}

// TestGenerate_replaysOnlyToTheProducer: what a model made goes back to that
// model byte for byte, and to any other model, of its provider or another,
// only as the call or text its other fields describe, with every
// continuation left out.
func TestGenerate_replaysOnlyToTheProducer(t *testing.T) {
	const (
		reasoning = `{"id":"rs_r","type":"reasoning","summary":[],"encrypted_content":"secret-of-gpt"}`
		call      = `{"id":"fc_r","type":"function_call","call_id":"call_r","name":"read_file","arguments":"{\"path\":\"a.md\"}","status":"completed"}`
		message   = `{"id":"msg_r","type":"message","role":"assistant","status":"completed","phase":"final_answer","content":[{"type":"output_text","text":"Done <ok> & saved","annotations":[]}]}`
	)

	transcript := []port.Message{
		userText("Read a.md."),
		{Role: port.MessageAssistant, Parts: []port.Part{
			native(gpt, reasoning),
			port.ToolCallPart{Call: port.ToolCall{ID: "call_r", Name: "read_file", Args: json.RawMessage(`{"path":"a.md"}`)}, Native: native(gpt, call)},
		}},
		{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: "call_r", Parts: []port.Part{port.TextPart{Text: "notes"}}}}},
		{Role: port.MessageAssistant, Parts: []port.Part{port.TextPart{Text: "Done <ok> & saved", Native: native(gpt, message)}}},
		userText("Thanks."),
	}

	user := func(text string) string {
		return `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}`
	}
	output := `{"type":"function_call_output","call_id":"call_r","output":[{"type":"input_text","text":"notes"}]}`

	m, fake := newModel(t, port.ProviderOpenAI, memrepo.New(), streamOf(completed()))
	if _, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Transcript: transcript})); err != nil {
		t.Fatalf("Generate to the producer failed: %v", err)
	}

	toProducer := fake.requests()[0].Body
	checkItems(t, "input to the producer", fake.only().Input, []string{user("Read a.md."), reasoning, call, output, message, user("Thanks.")})

	for _, item := range []string{reasoning, call, message} {
		if !bytes.Contains(toProducer, []byte(item)) {
			t.Errorf("the request to the producer does not carry %s byte for byte:\n%s", item, toProducer)
		}
	}

	others := []struct {
		model    port.ModelRef
		provider port.Provider
	}{{gptMini, port.ProviderOpenAI}, {grok, port.ProviderXAI}}

	for _, o := range others {
		m, fake := newModel(t, o.provider, memrepo.New(), streamOf(completed()))
		if _, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: o.model, Transcript: transcript})); err != nil {
			t.Fatalf("Generate to %v failed: %v", o.model, err)
		}

		checkItems(t, "input to "+o.model.ID, fake.only().Input, []string{
			user("Read a.md."),
			`{"type":"function_call","call_id":"call_r","name":"read_file","arguments":"{\"path\":\"a.md\"}"}`,
			output,
			`{"type":"message","role":"assistant","content":"Done <ok> & saved"}`,
			user("Thanks."),
		})

		if body := fake.requests()[0].Body; bytes.Contains(body, []byte("secret-of-gpt")) || bytes.Contains(body, []byte("msg_r")) {
			t.Errorf("the request to %v carries an item of %v:\n%s", o.model, gpt, body)
		}
	}
}

// TestGenerate_computerRoundTrip: a call of OpenAI's computer tool comes out
// as a call of the computer tool with its actions translated item by item,
// and the
// provider's call as its Native, and its screenshot goes back as the
// built-in tool's output.
func TestGenerate_computerRoundTrip(t *testing.T) {
	blobs := memrepo.New()
	m, fake := newModel(t, port.ProviderOpenAI, blobs, fixture(t, "computer_call.sse"))

	events, err := collect(t, m.Generate(t.Context(), port.ModelRequest{
		Model: gpt, Transcript: []port.Message{userText("Save my notes.")}, Computer: true,
	}))
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	call := port.ToolCallPart{
		Call: port.ToolCall{ID: "call_03", Name: port.ComputerToolName, Args: json.RawMessage(`{"actions":[` +
			`{"type":"click","at":{"x":0,"y":412},"button":"left"},` +
			`{"type":"type","text":"dalbang <docs> & notes"},` +
			`{"type":"key","keys":["CTRL","S"]},` +
			`{"type":"screenshot"}]}`)},
		Native: native(gpt, computerItem),
	}
	checkEvents(t, events, []port.ModelEvent{call, port.TokenUsage{Input: 3000, CachedInput: 2500, Output: 30}, port.StopToolUse})
	checkItems(t, "tools", fake.only().Tools, []string{`{"type":"computer"}`})

	got, _ := events[0].(port.ToolCallPart)
	ref, shot := screenshot(t, blobs)

	m, fake = newModel(t, port.ProviderOpenAI, blobs, streamOf(completed()))
	if _, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Computer: true, Transcript: []port.Message{
		userText("Save my notes."),
		{Role: port.MessageAssistant, Parts: []port.Part{got}},
		{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: "call_03", Parts: []port.Part{port.ImagePart{PNG: ref}}}}},
	}})); err != nil {
		t.Fatalf("Generate with the result failed: %v", err)
	}

	checkItems(t, "input", fake.only().Input, []string{
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"Save my notes."}]}`,
		computerItem,
		`{"type":"computer_call_output","call_id":"call_03","output":{"type":"computer_screenshot","image_url":"data:image/png;base64,` +
			base64.StdEncoding.EncodeToString(shot) + `"}}`,
	})

	if body := fake.requests()[0].Body; !bytes.Contains(body, got.Native.Data) {
		t.Errorf("the computer call did not go back byte for byte:\n%s", body)
	}
}

// TestGenerate_computerFailureKeepsRequestValid: the built-in tool's output
// is one screenshot, so a failed call is answered with its screenshot and its
// text follows in a user message, and a call that never ran and holds no
// image is answered with a blank screenshot. Either way every computer call
// of the next request has exactly one output, a PNG.
func TestGenerate_computerFailureKeepsRequestValid(t *testing.T) {
	blobs := memrepo.New()
	ref, shot := screenshot(t, blobs)
	call := port.ToolCallPart{
		Call:   port.ToolCall{ID: "call_03", Name: port.ComputerToolName, Args: json.RawMessage(`{"actions":[{"type":"screenshot"}]}`)},
		Native: native(gpt, computerItem),
	}
	shotURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(shot)

	cases := map[string]struct {
		parts   []port.Part
		wantURL string // "": a blank image
		note    string
	}{
		"failed": {
			parts:   []port.Part{port.TextPart{Text: "Action 2 (type) failed: a person took the screen."}, port.ImagePart{PNG: ref}},
			wantURL: shotURL,
			note:    "Computer call call_03: Action 2 (type) failed: a person took the screen.",
		},
		"denied without a screen": {
			parts: []port.Part{port.TextPart{Text: "the task was stopped"}},
			note:  "Computer call call_03: the task was stopped",
		},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			m, fake := newModel(t, port.ProviderOpenAI, blobs, streamOf(completed()))
			if _, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Computer: true, Transcript: []port.Message{
				userText("Save my notes."),
				{Role: port.MessageAssistant, Parts: []port.Part{call}},
				{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: "call_03", Failed: true, Parts: c.parts}}},
				userText("Go on."),
			}})); err != nil {
				t.Fatalf("Generate failed: %v", err)
			}

			input := fake.only().Input
			checkComputerOutputs(t, input)

			if len(input) != 5 {
				t.Fatalf("input has %d items, want the message, the call, its output, the note and the message:\n%s", len(input), input)
			}

			var out struct {
				Output struct {
					ImageURL string `json:"image_url"`
				} `json:"output"`
			}
			if err := json.Unmarshal(input[2], &out); err != nil {
				t.Fatal(err)
			}

			if c.wantURL != "" && out.Output.ImageURL != c.wantURL {
				t.Errorf("the output's screenshot is %.60s…, want the result's", out.Output.ImageURL)
			}

			want := `{"type":"message","role":"user","content":[{"type":"input_text","text":` + quote(t, c.note) + `}]}`
			if !jsonEqual(t, input[3], []byte(want)) {
				t.Errorf("the note is %s, want %s", input[3], want)
			}
		})
	}

	m, _ := newModel(t, port.ProviderOpenAI, blobs, refuse(t))
	_, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Computer: true, Transcript: []port.Message{
		userText("Click."),
		{Role: port.MessageAssistant, Parts: []port.Part{call}},
		{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: "call_03", Parts: []port.Part{port.ImagePart{PNG: ref}, port.ImagePart{PNG: ref}}}}},
	}}))
	checkInternal(t, err)
}

// computerInputItem is what checkComputerOutputs reads of an input item.
type computerInputItem struct {
	Type   string `json:"type"`
	CallID string `json:"call_id"`
	Output struct {
		Type     string `json:"type"`
		ImageURL string `json:"image_url"`
	} `json:"output"`
}

// checkComputerOutputs checks what the Responses API requires of the
// computer calls of an input: each is followed, before any message, by
// exactly one computer_call_output whose screenshot is a PNG data URL.
func checkComputerOutputs(t *testing.T, input []json.RawMessage) {
	t.Helper()

	open := map[string]bool{}

	for i, raw := range input {
		var it computerInputItem
		if err := json.Unmarshal(raw, &it); err != nil {
			t.Fatalf("item %d: %v", i, err)
		}

		switch it.Type {
		case "computer_call":
			open[it.CallID] = true
		case "computer_call_output":
			checkComputerOutput(t, it, open)
		case "message":
			checkNoneOpen(t, i, open)
		}
	}

	if len(open) > 0 {
		t.Errorf("computer calls %v have no output", open)
	}
}

func checkNoneOpen(t *testing.T, item int, open map[string]bool) {
	t.Helper()

	if len(open) > 0 {
		t.Errorf("item %d is a message while computer calls %v wait for their output", item, open)
	}
}

// checkComputerOutput checks that it answers an open call with a PNG
// screenshot, and closes the call.
func checkComputerOutput(t *testing.T, it computerInputItem, open map[string]bool) {
	t.Helper()

	if !open[it.CallID] {
		t.Errorf("an output answers %q, which no open computer call made", it.CallID)
	}

	delete(open, it.CallID)

	if it.Output.Type != "computer_screenshot" {
		t.Errorf("the output of %q is a %q, not a screenshot", it.CallID, it.Output.Type)
	}

	checkPNGURL(t, it.Output.ImageURL)
}

// checkPNGURL checks that url is a data URL of a PNG.
func checkPNGURL(t *testing.T, url string) {
	t.Helper()

	data, ok := strings.CutPrefix(url, "data:image/png;base64,")
	raw, err := base64.StdEncoding.DecodeString(data)

	if !ok || err != nil {
		t.Errorf("the screenshot %.60s… is not a base64 PNG data URL", url)

		return
	}

	if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
		t.Errorf("the screenshot is no PNG: %v", err)
	}
}

func quote(t *testing.T, s string) string {
	t.Helper()

	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

// TestGenerate_computerCalls: each action of a computer call is translated
// item by item into the computer tool's own, a call from before batched
// actions included; a call the adapter cannot translate whole, or one
// waiting on safety checks only a person may acknowledge, fails the answer.
// The items are hand-written after openai-go v4.3.0's ComputerActionUnion.
func TestGenerate_computerCalls(t *testing.T) {
	item := func(fields string) string {
		return `{"id":"cu_x","type":"computer_call","call_id":"call_x","status":"completed",` + fields + "}"
	}

	translations := map[string]struct{ actions, want string }{
		"one action from before batching": {
			`"action":{"type":"scroll","x":10,"y":20,"scroll_x":0,"scroll_y":-300}`,
			`[{"type":"scroll","at":{"x":10,"y":20},"down":-3}]`,
		},
		"every action type": {
			`"actions":[{"type":"click","button":"wheel","x":1,"y":2,"keys":["SHIFT"]},{"type":"double_click","x":3,"y":4,"keys":[]},` +
				`{"type":"drag","path":[{"x":5,"y":6},{"x":7,"y":8},{"x":9,"y":10}],"keys":null},{"type":"keypress","keys":["ENTER"]},` +
				`{"type":"move","x":11,"y":12},{"type":"screenshot"},{"type":"scroll","x":13,"y":14,"scroll_x":40,"scroll_y":260},` +
				`{"type":"type","text":"hi"},{"type":"wait"},{"type":"click","button":"back","x":0,"y":0}]`,
			`[{"type":"click","at":{"x":1,"y":2},"button":"middle","hold":["SHIFT"]},{"type":"click","at":{"x":3,"y":4},"count":2},` +
				`{"type":"drag","path":[{"x":5,"y":6},{"x":7,"y":8},{"x":9,"y":10}]},{"type":"key","keys":["ENTER"]},` +
				`{"type":"move","at":{"x":11,"y":12}},{"type":"screenshot"},{"type":"scroll","at":{"x":13,"y":14},"right":1,"down":3},` +
				`{"type":"type","text":"hi"},{"type":"wait"},{"type":"click","at":{"x":0,"y":0},"button":"back"}]`,
		},
	}

	for name, c := range translations {
		m, _ := newModel(t, port.ProviderOpenAI, memrepo.New(), streamOf(completed(item(`"pending_safety_checks":[],`+c.actions))))

		events, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Computer: true, Transcript: []port.Message{userText("Go.")}}))
		if err != nil {
			t.Fatalf("%s: Generate failed: %v", name, err)
		}

		want := `{"actions":` + c.want + "}"
		if call, ok := events[0].(port.ToolCallPart); !ok || !jsonEqual(t, call.Call.Args, []byte(want)) {
			t.Errorf("%s came out as %#v, want arguments %s", name, events[0], want)
		}
	}

	for name, fields := range map[string]string{
		"pending safety check":  `"pending_safety_checks":[{"id":"sc_1","code":"malicious_instructions","message":"Check the page."}],"actions":[{"type":"screenshot"}]`,
		"unknown action type":   `"pending_safety_checks":[],"actions":[{"type":"zoom","x":1,"y":2}]`,
		"unknown action field":  `"pending_safety_checks":[],"actions":[{"type":"click","button":"left","x":1,"y":2,"pressure":0.5}]`,
		"field of another type": `"pending_safety_checks":[],"actions":[{"type":"move","x":1,"y":2,"text":"hi"}]`,
		"no action":             `"pending_safety_checks":[],"actions":[]`,
	} {
		m, _ := newModel(t, port.ProviderOpenAI, memrepo.New(), streamOf(completed(item(fields))))

		events, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Computer: true, Transcript: []port.Message{userText("Go.")}}))
		if len(events) != 0 {
			t.Errorf("%s: yielded %#v before failing, want nothing", name, events)
		}

		checkInternal(t, err)
	}

	m, _ := newModel(t, port.ProviderOpenAI, memrepo.New(), streamOf(completed(item(`"pending_safety_checks":[],"actions":[{"type":"screenshot"}]`))))
	_, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Transcript: []port.Message{userText("Go.")}}))
	checkInternal(t, err)
}

// TestGenerate_unknownFails: an output item, an event or an annotation no
// part can hold fails the answer instead of being skipped.
func TestGenerate_unknownFails(t *testing.T) {
	cases := map[string]string{
		"item":             completed(`{"id":"ig_1","type":"image_generation_call","status":"completed","result":"aGk="}`),
		"file citation":    completed(`{"id":"m","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"x","annotations":[{"type":"file_citation","file_id":"f","filename":"a","index":0}]}]}`),
		"arguments":        completed(`{"id":"fc","type":"function_call","call_id":"c","name":"f","arguments":"{\"cut\":","status":"completed"}`),
		"custom tool call": completed(`{"id":"ct","type":"custom_tool_call","call_id":"c","name":"f","input":"x"}`),
		"event":            "event: response.audio.delta\ndata: {\"type\":\"response.audio.delta\",\"sequence_number\":1,\"delta\":\"AAAA\"}\n\n" + completed(),
	}

	for name, stream := range cases {
		m, _ := newModel(t, port.ProviderOpenAI, memrepo.New(), streamOf(stream))

		events, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Transcript: []port.Message{userText("Go.")}}))
		if len(events) != 0 {
			t.Errorf("%s: yielded %#v before failing, want nothing", name, events)
		}

		checkInternal(t, err)
	}
}

// TestGenerate_failures: a failure is the last value yielded, after what
// arrived before it; a provider that is down, overloaded, limiting the rate
// or cut off may be tried again, and any other failure is internal.
func TestGenerate_failures(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = fmt.Fprintf(w, `{"error":{"message":"status %d","type":"error","code":null,"param":null}}`, code)
		}
	}
	hangUp := func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}

		_ = conn.Close()
	}

	cases := []struct {
		name   string
		reply  http.HandlerFunc
		events []port.ModelEvent
		code   port.Code
	}{
		{"stream cut mid-answer", fixture(t, "cut.sse"), []port.ModelEvent{port.TextDelta{Text: "Half an "}}, port.CodeUnavailable},
		{"response failed on the server", fixture(t, "failed.sse"), []port.ModelEvent{port.TextDelta{Text: "Starting"}}, port.CodeUnavailable},
		{"error event", fixture(t, "error_event.sse"), nil, port.CodeInternal},
		{"rate limited", status(http.StatusTooManyRequests), nil, port.CodeUnavailable},
		{"server error", status(http.StatusInternalServerError), nil, port.CodeUnavailable},
		{"overloaded", status(http.StatusServiceUnavailable), nil, port.CodeUnavailable},
		{"bad request", status(http.StatusBadRequest), nil, port.CodeInternal},
		{"unauthorized", status(http.StatusUnauthorized), nil, port.CodeInternal},
		{"connection closed", hangUp, nil, port.CodeUnavailable},
	}

	for _, tc := range cases {
		m, _ := newModel(t, port.ProviderOpenAI, memrepo.New(), tc.reply)

		events, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Transcript: []port.Message{userText("Go.")}}))
		if fmt.Sprint(events) != fmt.Sprint(tc.events) {
			t.Errorf("%s: yielded %#v before failing, want %#v", tc.name, events, tc.events)
		}

		if code, _ := port.Classify(err); err == nil || code != tc.code {
			t.Errorf("%s: failed with %v (code %s), want code %s", tc.name, err, code, tc.code)
		}
	}
}

// TestGenerate_streamReset: a stream the provider resets over HTTP/2 after
// it began, as an edge does when it drops a connection, may be tried again.
func TestGenerate_streamReset(t *testing.T) {
	reset := func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("the request came over %s, want HTTP/2", r.Proto)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"item_id\":\"m\",\"output_index\":0,\"content_index\":0,\"delta\":\"Hel\"}\n\n"))
		_ = http.NewResponseController(w).Flush()

		panic(http.ErrAbortHandler)
	}

	fake := &provider{t: t, key: rand.Text(), reply: reset}
	srv := httptest.NewUnstartedServer(fake)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	m, err := responses.New(responses.Config{
		Provider: port.ProviderOpenAI, APIKey: fake.key, BaseURL: srv.URL + "/v1", HTTPClient: srv.Client(), Models: configOf(port.ProviderOpenAI),
	}, memrepo.New())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, err = collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Transcript: []port.Message{userText("Go.")}}))
	if code, _ := port.Classify(err); code != port.CodeUnavailable {
		t.Errorf("failed with %v (code %s), want code unavailable", err, code)
	}
}

// stall answers with one delta and holds the stream open until the client
// ends the request, then closes ended.
func stall(ended chan<- struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"item_id\":\"m\",\"output_index\":0,\"content_index\":0,\"delta\":\"Hel\"}\n\n"))
		_ = http.NewResponseController(w).Flush()

		<-r.Context().Done()
		close(ended)
	}
}

func waitEnded(t *testing.T, ended <-chan struct{}) {
	t.Helper()

	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the request still runs at the provider")
	}
}

// TestGenerate_contextEnds: when ctx ends mid-answer, the request ends and
// the answer fails with the cause of ctx.
func TestGenerate_contextEnds(t *testing.T) {
	ended := make(chan struct{})
	m, _ := newModel(t, port.ProviderOpenAI, memrepo.New(), stall(ended))

	errStopped := errors.New("the person stopped the task")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)

	var deltas int

	_, err := collect(t, func(yield func(port.ModelEvent, error) bool) {
		for e, err := range m.Generate(ctx, port.ModelRequest{Model: gpt, Transcript: []port.Message{userText("Go.")}}) {
			if _, ok := e.(port.TextDelta); ok {
				deltas++
				cancel(errStopped)
			}

			if !yield(e, err) {
				return
			}
		}
	})

	if deltas != 1 || !errors.Is(err, errStopped) {
		t.Errorf("got %d deltas and the failure %v, want 1 delta and the cause of ctx", deltas, err)
	}

	waitEnded(t, ended)
}

// TestGenerate_breakEndsRequest: breaking out of the loop ends the request
// at the provider.
func TestGenerate_breakEndsRequest(t *testing.T) {
	ended := make(chan struct{})
	m, _ := newModel(t, port.ProviderOpenAI, memrepo.New(), stall(ended))

	for e, err := range m.Generate(t.Context(), port.ModelRequest{Model: gpt, Transcript: []port.Message{userText("Go.")}}) {
		if err != nil || e != (port.TextDelta{Text: "Hel"}) {
			t.Fatalf("first value %#v, %v, want the delta", e, err)
		}

		break
	}

	waitEnded(t, ended)
}

// TestGenerate_userImage: an image of the transcript goes as an inline PNG
// read from the blob store, and one the store lacks fails the request
// without passing on the store's not_found.
func TestGenerate_userImage(t *testing.T) {
	blobs := memrepo.New()
	ref, png := screenshot(t, blobs)
	m, fake := newModel(t, port.ProviderOpenAI, blobs, streamOf(completed()))

	image := port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "What is red?"}, port.ImagePart{PNG: ref}}}
	if _, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Transcript: []port.Message{image}})); err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	checkItems(t, "input", fake.only().Input, []string{`{"type":"message","role":"user","content":[` +
		`{"type":"input_text","text":"What is red?"},` +
		`{"type":"input_image","image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(png) + `","detail":"high"}]}`})

	m, _ = newModel(t, port.ProviderOpenAI, memrepo.New(), refuse(t))
	_, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: gpt, Transcript: []port.Message{image}}))
	checkInternal(t, err)
}

// TestGenerate_emptyText: an empty text, such as an empty file a tool read,
// still goes with its text field, which the provider requires of every
// input_text.
func TestGenerate_emptyText(t *testing.T) {
	m, fake := newModel(t, port.ProviderXAI, memrepo.New(), streamOf(completed()))

	call := port.ToolCallPart{Call: port.ToolCall{ID: "call_e", Name: "read_file", Args: json.RawMessage(`{}`)}}
	transcript := []port.Message{
		userText(""),
		{Role: port.MessageAssistant, Parts: []port.Part{call}},
		{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: "call_e", Parts: []port.Part{port.TextPart{}}}}},
	}
	if _, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: grok, Transcript: transcript})); err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	checkItems(t, "input", fake.only().Input, []string{
		`{"type":"message","role":"user","content":[{"type":"input_text","text":""}]}`,
		`{"type":"function_call","call_id":"call_e","name":"read_file","arguments":"{}"}`,
		`{"type":"function_call_output","call_id":"call_e","output":[{"type":"input_text","text":""}]}`,
	})
}

// TestGenerate_requestWithinCapabilities: a request for a model not offered,
// for searches or a computer tool its model lacks, or offering the built-in
// computer tool beside a function of its name fails before any request.
func TestGenerate_requestWithinCapabilities(t *testing.T) {
	m, _ := newModel(t, port.ProviderOpenAI, memrepo.New(), refuse(t))
	computerFunction := port.ToolSpec{Name: port.ComputerToolName, Parameters: json.RawMessage(`{"type":"object"}`)}

	for name, req := range map[string]port.ModelRequest{
		"model not offered":         {Model: port.ModelRef{Provider: port.ProviderOpenAI, ID: "gpt-unknown"}},
		"model of another provider": {Model: grok},
		"X search":                  {Model: gpt, Search: port.SearchSources{X: true}},
		"web search":                {Model: gptMini, Search: port.SearchSources{Web: true}},
		"computer":                  {Model: gptMini, Computer: true},
		"computer twice":            {Model: gpt, Computer: true, Tools: []port.ToolSpec{computerFunction}},
	} {
		req.Transcript = []port.Message{userText("Go.")}

		_, err := collect(t, m.Generate(t.Context(), req))
		if code, _ := port.Classify(err); err == nil || code != port.CodeInternal {
			t.Errorf("%s: failed with %v (code %s), want an internal failure", name, err, code)
		}
	}
}

// TestNew_rejectsWhatTheProviderCannotDo: a configuration that offers what
// its provider lacks fails at start rather than at the first request.
func TestNew_rejectsWhatTheProviderCannotDo(t *testing.T) {
	limit := port.ScreenshotLimit{LongEdge: 1024, Pixels: 786_432}
	one := func(id string, c port.ModelCapabilities) []responses.ModelConfig {
		return []responses.ModelConfig{{ID: id, Capabilities: c}}
	}

	cases := map[string]responses.Config{
		"anthropic":             {Provider: port.ProviderAnthropic, APIKey: "k", Models: one("claude-opus-5-5", port.ModelCapabilities{})},
		"no key":                {Provider: port.ProviderOpenAI, Models: one("gpt-5.5", port.ModelCapabilities{})},
		"no models":             {Provider: port.ProviderOpenAI, APIKey: "k"},
		"model ID":              {Provider: port.ProviderOpenAI, APIKey: "k", Models: one("gpt 5", port.ModelCapabilities{})},
		"toolset":               {Provider: port.ProviderOpenAI, APIKey: "k", Models: one("gpt-5.5", port.ModelCapabilities{ImageInput: true, Screenshot: limit, Computer: port.ComputerToolset})},
		"xai built-in computer": {Provider: port.ProviderXAI, APIKey: "k", Models: one("grok-4.7", port.ModelCapabilities{ImageInput: true, Screenshot: limit, Computer: port.ComputerActions})},
		"openai X search":       {Provider: port.ProviderOpenAI, APIKey: "k", Models: one("gpt-5.5", port.ModelCapabilities{Search: port.SearchSources{X: true}})},
		"no screenshot limit":   {Provider: port.ProviderOpenAI, APIKey: "k", Models: one("gpt-5.5", port.ModelCapabilities{ImageInput: true})},
		"offered twice": {Provider: port.ProviderOpenAI, APIKey: "k", Models: []responses.ModelConfig{
			{ID: "gpt-5.5"}, {ID: "gpt-5.5"},
		}},
	}

	for name, cfg := range cases {
		if _, err := responses.New(cfg, memrepo.New()); err == nil {
			t.Errorf("%s: New accepted %+v", name, cfg)
		}
	}
}

// TestModel_offered: Offered lists the models in their configured order,
// and Capabilities knows only those, of this provider.
func TestModel_offered(t *testing.T) {
	m, _ := newModel(t, port.ProviderOpenAI, memrepo.New(), refuse(t))

	if got := m.Offered(); fmt.Sprint(got) != fmt.Sprint([]port.ModelRef{gpt, gptMini}) {
		t.Errorf("Offered = %v, want [%v %v]", got, gpt, gptMini)
	}

	if c, err := m.Capabilities(gpt); err != nil || c.Computer != port.ComputerActions || !c.Search.Web {
		t.Errorf("Capabilities(%v) = %+v, %v, want the configured ones", gpt, c, err)
	}

	for _, ref := range []port.ModelRef{grok, {Provider: port.ProviderXAI, ID: gpt.ID}, {Provider: port.ProviderOpenAI, ID: "gpt-unknown"}} {
		if _, err := m.Capabilities(ref); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("Capabilities(%v) failed with %v, want ErrNotFound", ref, err)
		}
	}
}
