package port_test

import (
	"crypto/rand"
	"encoding/json"
	"reflect"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

var opus = port.ModelRef{Provider: port.ProviderAnthropic, ID: "claude-opus-5-5"}

// TestContinuation_replaysOnlyToItsProducer: encrypted reasoning and
// thinking signatures must never reach a model that did not make them, so
// a differing provider and a differing model each refuse the replay on
// their own.
func TestContinuation_replaysOnlyToItsProducer(t *testing.T) {
	made := port.Continuation{Producer: opus, Data: []byte(rand.Text())}

	cases := []struct {
		name  string
		c     port.Continuation
		to    port.ModelRef
		wants bool
	}{
		{"the model that made it", made, opus, true},
		{"the same model ID at another provider", made, port.ModelRef{Provider: port.ProviderOpenAI, ID: opus.ID}, false},
		{"another model of the same provider", made, port.ModelRef{Provider: opus.Provider, ID: "claude-sonnet-5-5"}, false},
		{"no continuation", port.Continuation{}, opus, false},
		{"no continuation to no model", port.Continuation{}, port.ModelRef{}, false},
	}

	for _, tc := range cases {
		if got := tc.c.ReplaysTo(tc.to); got != tc.wants {
			t.Errorf("%s: ReplaysTo = %t, want %t", tc.name, got, tc.wants)
		}
	}
}

// TestMessage_jsonKeepsEveryPart: a provider rejects a continuation or a
// call whose bytes changed, and a CallDigest covers the exact argument
// bytes, so storage must give back every part as it was, whitespace and
// HTML-sensitive characters in arguments included.
func TestMessage_jsonKeepsEveryPart(t *testing.T) {
	args := json.RawMessage(`{ "url" : "https://example.com/?a=1&b=<2>" }`)
	native := port.Continuation{Producer: opus, Data: []byte(rand.Text())}

	transcript := []port.Message{
		{Role: port.MessageUser, Parts: []port.Part{
			port.TextPart{Text: "open example.com and tell me the heading"},
			port.ImagePart{PNG: "blob-1"},
		}},
		{Role: port.MessageAssistant, Parts: []port.Part{
			port.Continuation{Producer: opus, Data: []byte(rand.Text())},
			port.TextPart{Text: "Opening it.", Native: native},
			port.TextPart{Text: "Grok 5 shipped today.", Citations: []port.Citation{
				{URL: "https://x.ai/news?a=1&b=<2>", Title: "News"},
				{URL: "https://x.com/xai/status/1"},
			}},
			port.ToolCallPart{Call: port.ToolCall{ID: "call-1", Name: "browser", Args: args}, Native: native},
		}, Searched: true},
		{Role: port.MessageTool, Parts: []port.Part{
			port.ToolResultPart{
				CallID:    "call-1",
				Parts:     []port.Part{port.TextPart{Text: "Example Domain"}, port.ImagePart{PNG: "blob-2"}},
				Untrusted: true,
			},
			port.ToolResultPart{CallID: "call-2", Parts: []port.Part{port.TextPart{Text: "timed out"}}, Failed: true},
		}},
	}

	for _, msg := range transcript {
		stored, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("Marshal(%+v): %v", msg, err)
		}

		var got port.Message
		if err := json.Unmarshal(stored, &got); err != nil {
			t.Fatalf("Unmarshal(%s): %v", stored, err)
		}

		if !reflect.DeepEqual(got, msg) {
			t.Errorf("%s restores to %#v, want %#v", stored, got, msg)
		}
	}
}

// TestMessage_jsonRefusesMalformed: an adapter maps each role to the
// provider's shape, so a part in the wrong role, a part of two kinds or of
// none, or arguments that are not JSON must fail at storage rather than as
// a provider error turns later.
func TestMessage_jsonRefusesMalformed(t *testing.T) {
	inMemory := []struct {
		name string
		msg  port.Message
	}{
		{"unknown role", port.Message{Role: "system", Parts: []port.Part{port.TextPart{Text: "hi"}}}},
		{"image from the assistant", port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.ImagePart{PNG: "blob-1"}}}},
		{"tool call from the user", port.Message{Role: port.MessageUser, Parts: []port.Part{port.ToolCallPart{Call: port.ToolCall{ID: "c", Name: "browser", Args: json.RawMessage("{}")}}}}},
		{"text in a tool message", port.Message{Role: port.MessageTool, Parts: []port.Part{port.TextPart{Text: "hi"}}}},
		{"result holding a call", port.Message{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{
			CallID: "c", Parts: []port.Part{port.ToolCallPart{Call: port.ToolCall{ID: "d", Name: "browser", Args: json.RawMessage("{}")}}},
		}}}},
		{"arguments not JSON", port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.ToolCallPart{Call: port.ToolCall{ID: "c", Name: "browser", Args: json.RawMessage("{")}}}}},
		{"empty continuation", port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.Continuation{Producer: opus}}}},
		{"citation from the user", port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "hi", Citations: []port.Citation{{URL: "https://x.ai"}}}}}},
		{"citation in a tool result", port.Message{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{
			CallID: "c", Parts: []port.Part{port.TextPart{Text: "hi", Citations: []port.Citation{{URL: "https://x.ai"}}}},
		}}}},
		{"citation without a URL", port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.TextPart{Text: "hi", Citations: []port.Citation{{Title: "News"}}}}}},
		{"a searched user message", port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "hi"}}, Searched: true}},
	}

	for _, tc := range inMemory {
		if stored, err := json.Marshal(tc.msg); err == nil {
			t.Errorf("%s: Marshal = %s, want an error", tc.name, stored)
		}
	}

	stored := []struct {
		name string
		json string
	}{
		{"unknown role", `{"role":"system","parts":[{"text":{"text":"hi"}}]}`},
		{"part of two kinds", `{"role":"user","parts":[{"text":{"text":"hi"},"image":{"png":"blob-1"}}]}`},
		{"part of no kind", `{"role":"user","parts":[{}]}`},
		{"image from the assistant", `{"role":"assistant","parts":[{"image":{"png":"blob-1"}}]}`},
		{"arguments not JSON", `{"role":"assistant","parts":[{"tool_call":{"id":"c","name":"browser","args":"{"}}]}`},
		{"result holding a result", `{"role":"tool","parts":[{"tool_result":{"call_id":"c","parts":[{"tool_result":{"call_id":"d","parts":[]}}]}}]}`},
		{"empty continuation", `{"role":"assistant","parts":[{"continuation":{"producer":{"provider":"anthropic","id":"claude-opus-5-5"},"data":""}}]}`},
		{"citation from the user", `{"role":"user","parts":[{"text":{"text":"hi","citations":[{"url":"https://x.ai"}]}}]}`},
		{"citation without a URL", `{"role":"assistant","parts":[{"text":{"text":"hi","citations":[{"title":"News"}]}}]}`},
	}

	for _, tc := range stored {
		var got port.Message
		if err := json.Unmarshal([]byte(tc.json), &got); err == nil {
			t.Errorf("%s: Unmarshal = %#v, want an error", tc.name, got)
		}
	}
}
