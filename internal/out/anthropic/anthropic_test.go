package anthropic_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

func request(model port.ModelRef, transcript ...port.Message) port.ModelRequest {
	return port.ModelRequest{Model: model, MaxOutputTokens: 4096, Transcript: transcript}
}

func userText(text string) port.Message {
	return port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: text}}}
}

// TestGenerate_answer: every event kind of a streamed answer, in the order
// the model wrote it. Thinking goes into continuations as the finished
// block, text deltas come before their whole text, and usage adds cache
// reads and writes into Input.
func TestGenerate_answer(t *testing.T) {
	t.Parallel()

	m, _, _ := newModel(t, fixture(t, "answer.sse"))

	events, err := collect(t.Context(), m, request(opus, userText("hi")))
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	want := []port.ModelEvent{
		// 10 input + 20 cache writes + 30 cache reads.
		port.TokenUsage{Input: 60, CachedInput: 30, Output: 1},
		port.Continuation{Producer: opus, Data: []byte(`{"type":"thinking","thinking":"Plan the reply.","signature":"sig-thinking-1"}`)},
		port.Continuation{Producer: opus, Data: []byte(`{"type":"redacted_thinking","data":"redacted-1"}`)},
		port.TextDelta{Text: "Hello, "},
		port.TextDelta{Text: "world."},
		port.TextPart{Text: "Hello, world."},
		port.ToolCallPart{Call: port.ToolCall{ID: "toolu_1", Name: "read_page", Args: []byte(`{"url":"https://a.example/"}`)}},
		port.TokenUsage{Input: 60, CachedInput: 30, Output: 42},
		port.StopToolUse,
	}

	if got := normalize(t, events); !reflect.DeepEqual(got, want) {
		t.Errorf("events =\n%#v\nwant\n%#v", got, want)
	}
}

// normalize compacts the JSON events hold, so they compare with
// hand-written JSON.
func normalize(t *testing.T, events []port.ModelEvent) []port.ModelEvent {
	t.Helper()

	out := make([]port.ModelEvent, len(events))

	for i, e := range events {
		switch e := e.(type) {
		case port.Continuation:
			out[i] = compactNative(t, e)
		case port.TextPart:
			e.Native = compactNative(t, e.Native)
			out[i] = e
		case port.ToolCallPart:
			e.Call.Args = []byte(compact(t, e.Call.Args))
			e.Native = compactNative(t, e.Native)
			out[i] = e
		default:
			out[i] = e
		}
	}

	return out
}

func compactNative(t *testing.T, c port.Continuation) port.Continuation {
	t.Helper()

	if c.Data == nil {
		return c
	}

	return port.Continuation{Producer: c.Producer, Data: []byte(compact(t, c.Data))}
}

// TestGenerate_stopReasons: each stop reason ends the answer, after
// everything else; a full context window counts as the output cap.
func TestGenerate_stopReasons(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]port.StopReason{
		"end_turn.sse":       port.StopEndTurn,
		"max_tokens.sse":     port.StopMaxTokens,
		"context_window.sse": port.StopMaxTokens,
		"refusal.sse":        port.StopRefusal,
		"search.sse":         port.StopPaused,
	} {
		m, _, _ := newModel(t, fixture(t, name))

		events, err := collect(t.Context(), m, request(opus, userText("hi")))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if got := events[len(events)-1]; got != want {
			t.Errorf("%s ends with %#v, want %v", name, got, want)
		}

		for _, e := range events[:len(events)-1] {
			if _, ok := e.(port.StopReason); ok {
				t.Errorf("%s: a stop reason before the last event", name)
			}
		}
	}
}

// TestGenerate_cutToolInput: a call whose input max_tokens cut off still
// has JSON arguments, so the answer can be stored and its call answered
// with a failed result.
func TestGenerate_cutToolInput(t *testing.T) {
	t.Parallel()

	m, _, _ := newModel(t, fixture(t, "max_tokens.sse"))

	events, err := collect(t.Context(), m, request(opus, userText("hi")))
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	call, ok := events[1].(port.ToolCallPart)
	if !ok || !json.Valid(call.Call.Args) {
		t.Fatalf("event 1 = %#v, want a call with JSON arguments", events[1])
	}

	if _, err := json.Marshal(port.Message{Role: port.MessageAssistant, Parts: []port.Part{call}}); err != nil {
		t.Errorf("the cut answer cannot be stored: %v", err)
	}
}

// replayTranscript holds an answer of opus and one of sonnet, each with its
// own thinking, so a request to either must carry only its own.
func replayTranscript(t *testing.T) []port.Message {
	t.Helper()

	opusThinking := port.Continuation{Producer: opus, Data: []byte(`{"type":"thinking","thinking":"opus thinks","signature":"sig-opus"}`)}
	sonnetThinking := port.Continuation{Producer: sonnet, Data: []byte(`{"type":"thinking","thinking":"sonnet thinks","signature":"sig-sonnet"}`)}
	sonnetText := port.Continuation{Producer: sonnet, Data: []byte(`{"type":"text","text":"cited by sonnet","citations":[{"type":"web_search_result_location","url":"https://s.example/","title":"S","cited_text":"c","encrypted_index":"enc-s"}]}`)}
	opusCall := port.Continuation{Producer: opus, Data: []byte(`{"type":"tool_use","id":"toolu_o","name":"read_page","input":{"url":"https://o.example/"}}`)}

	return []port.Message{
		userText("first"),
		{Role: port.MessageAssistant, Parts: []port.Part{
			opusThinking,
			port.ToolCallPart{Call: port.ToolCall{ID: "toolu_o", Name: "read_page", Args: json.RawMessage(`{"url":"https://o.example/"}`)}, Native: opusCall},
		}},
		{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: "toolu_o", Parts: []port.Part{port.TextPart{Text: "page"}}, Untrusted: true}}},
		{Role: port.MessageAssistant, Parts: []port.Part{
			sonnetThinking,
			port.TextPart{Text: "cited by sonnet", Native: sonnetText, Citations: []port.Citation{{URL: "https://s.example/", Title: "S"}}},
		}},
		userText("second"),
	}
}

// TestGenerate_replaysContinuationsOnlyToProducer: each model gets back its
// own thinking and stored blocks byte for byte and in their place, never the
// other model's, and gets the other model's text and calls from their fields.
func TestGenerate_replaysContinuationsOnlyToProducer(t *testing.T) {
	t.Parallel()

	transcript := replayTranscript(t)
	stored := func(msg, part int) string {
		switch p := transcript[msg].Parts[part].(type) {
		case port.Continuation:
			return compact(t, p.Data)
		case port.ToolCallPart:
			return compact(t, p.Native.Data)
		case port.TextPart:
			return compact(t, p.Native.Data)
		default:
			t.Fatalf("part %d of message %d holds nothing stored", part, msg)
			return ""
		}
	}

	t.Run("to opus", func(t *testing.T) {
		t.Parallel()

		sent, body := send(t, request(opus, transcript...))
		checkRoles(t, sent, "user", "assistant", "user", "assistant", "user")

		if got, want := compactAll(t, sent.Messages[1].Content), []string{stored(1, 0), stored(1, 1)}; !slices.Equal(got, want) {
			t.Errorf("opus's own answer went back as\n%v\nwant\n%v", got, want)
		}

		if got := sent.Messages[3].Content; len(got) != 1 || block(t, got[0]).Text != "cited by sonnet" || bytes.Contains(got[0], []byte("citations")) {
			t.Errorf("sonnet's answer went to opus as %s, want its text alone", got)
		}

		checkLeaves(t, body, "sig-sonnet", "sonnet thinks", "enc-s")
	})

	t.Run("to sonnet", func(t *testing.T) {
		t.Parallel()

		sent, body := send(t, request(sonnet, transcript...))
		checkRoles(t, sent, "user", "assistant", "user", "assistant", "user")

		if got := sent.Messages[1].Content; len(got) != 1 || describeCall(t, got[0]) != `tool_use toolu_o read_page {"url":"https://o.example/"} toolset=""` {
			t.Errorf("opus's answer went to sonnet as %s, want its call alone, from its fields", got)
		}

		if got, want := compactAll(t, sent.Messages[3].Content), []string{stored(3, 0), stored(3, 1)}; !slices.Equal(got, want) {
			t.Errorf("sonnet's own answer went back as\n%v\nwant\n%v", got, want)
		}

		checkLeaves(t, body, "sig-opus", "opus thinks")
	})
}

// TestGenerate_dropsEmptiedMessage: an answer made only of another model's
// thinking sends nothing, and the user messages around it merge into one,
// as the API takes no two messages of one role in a row.
func TestGenerate_dropsEmptiedMessage(t *testing.T) {
	t.Parallel()

	thinking := port.Continuation{Producer: opus, Data: []byte(`{"type":"thinking","thinking":"t","signature":"s"}`)}

	sent, _ := send(t, request(sonnet,
		userText("one"),
		port.Message{Role: port.MessageAssistant, Parts: []port.Part{thinking}},
		userText("two"),
	))

	checkRoles(t, sent, "user")

	if got := sent.Messages[0].Content; len(got) != 2 || block(t, got[0]).Text != "one" || block(t, got[1]).Text != "two" {
		t.Errorf("sent %s, want one user message with both texts", got)
	}
}

// TestGenerate_dropsBlankText: the API refuses a text block of whitespace
// alone, so such text goes to no block, whether the model wrote it before a
// call or a tool returned it.
func TestGenerate_dropsBlankText(t *testing.T) {
	t.Parallel()

	blank := port.Continuation{Producer: opus, Data: []byte(`{"type":"text","text":"\n\n"}`)}
	call := port.ToolCallPart{Call: port.ToolCall{ID: "toolu_b", Name: "read_file", Args: json.RawMessage(`{}`)}}

	sent, _ := send(t, request(opus,
		userText("read it"),
		port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.TextPart{Text: "\n\n", Native: blank}, call}},
		port.Message{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: "toolu_b", Parts: []port.Part{
			port.TextPart{Text: " \n"}, port.TextPart{Text: "the file"},
		}}}},
	))

	checkRoles(t, sent, "user", "assistant", "user")

	var blocks []sentBlock
	for _, m := range sent.Messages {
		for _, raw := range m.Content {
			b := block(t, raw)
			blocks = append(blocks, b)
			blocks = append(blocks, b.Content...)
		}
	}

	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) == "" {
			t.Errorf("sent the blank text block %+v", b)
		}
	}

	if got := sent.Messages[2].Content; len(got) != 1 || len(block(t, got[0]).Content) != 1 || block(t, got[0]).Content[0].Text != "the file" {
		t.Errorf("the result went as %s, want only its text that is not blank", got)
	}
}

// TestGenerate_mergesResumedAnswer: a paused answer ending in its search
// call and the resumed answer opening with the search's result go as one
// assistant message, so the call and its result stay together.
func TestGenerate_mergesResumedAnswer(t *testing.T) {
	t.Parallel()

	call := port.Continuation{Producer: opus, Data: []byte(`{"type":"server_tool_use","id":"srvtoolu_2","name":"web_search","input":{"query":"q"}}`)}
	result := port.Continuation{Producer: opus, Data: []byte(`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_2","content":[]}`)}

	sent, _ := send(t, request(opus,
		userText("search"),
		port.Message{Role: port.MessageAssistant, Parts: []port.Part{call}},
		port.Message{Role: port.MessageAssistant, Parts: []port.Part{result, port.TextPart{Text: "found"}}},
	))

	checkRoles(t, sent, "user", "assistant")

	got := compactAll(t, sent.Messages[1].Content)
	if len(got) != 3 || got[0] != string(call.Data) || got[1] != string(result.Data) || block(t, sent.Messages[1].Content[2]).Text != "found" {
		t.Errorf("sent %v, want the call, its result and the text in one message", got)
	}
}

// send makes req to a fake API and returns the request it got, decoded and
// raw.
func send(t *testing.T, req port.ModelRequest) (sentRequest, []byte) {
	t.Helper()

	m, api, _ := newModel(t, fixture(t, "refusal.sse"))

	if _, err := collect(t.Context(), m, req); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	return api.requests(t)[0], api.body(0)
}

func checkRoles(t *testing.T, sent sentRequest, roles ...string) {
	t.Helper()

	got := make([]string, len(sent.Messages))
	for i, m := range sent.Messages {
		got[i] = m.Role
	}

	if !slices.Equal(got, roles) {
		t.Fatalf("message roles = %v, want %v", got, roles)
	}
}

func compactAll(t *testing.T, blocks []json.RawMessage) []string {
	t.Helper()

	out := make([]string, len(blocks))
	for i, b := range blocks {
		out[i] = compact(t, b)
	}

	return out
}

// describeCall writes a tool_use block as "type id name input toolset=".
func describeCall(t *testing.T, raw json.RawMessage) string {
	t.Helper()

	b := block(t, raw)

	return fmt.Sprintf("%s %s %s %s toolset=%q", b.Type, b.ID, b.Name, compact(t, b.Input), b.ToolsetName)
}

// checkLeaves fails when the request body holds any of the strings.
func checkLeaves(t *testing.T, body []byte, leaked ...string) {
	t.Helper()

	for _, s := range leaked {
		if bytes.Contains(body, []byte(s)) {
			t.Errorf("the request carries %q, which another model made", s)
		}
	}
}
