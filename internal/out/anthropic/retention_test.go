package anthropic_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestGenerate_afterRetentionDroppedAPrefix: a transcript whose old turns a
// retention sweep dropped, as port.TranscriptCut allows, goes out starting
// with the kept user message, with the kept answer's thinking and call
// byte for byte and the result after them, and nothing of the dropped
// turns. Whether the live API takes such a request with its continuations
// is checked only against the fixture.
func TestGenerate_afterRetentionDroppedAPrefix(t *testing.T) {
	t.Parallel()

	oldThinking := port.Continuation{Producer: opus, Data: []byte(`{"type":"thinking","thinking":"dropped thought","signature":"sig-dropped"}`)}
	thinking := port.Continuation{Producer: opus, Data: []byte(`{"type":"thinking","thinking":"kept thought","signature":"sig-kept"}`)}
	oldCall := port.ToolCall{ID: "toolu_old", Name: "read_page", Args: json.RawMessage(`{"url":"https://old.example/"}`)}
	call := port.ToolCall{ID: "toolu_kept", Name: "read_page", Args: json.RawMessage(`{"url":"https://kept.example/"}`)}
	callBlock := port.Continuation{Producer: opus, Data: []byte(`{"type":"tool_use","id":"toolu_kept","name":"read_page","input":{"url":"https://kept.example/"}}`)}
	result := func(id port.ToolCallID, text string) port.Message {
		return port.Message{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: id, Parts: []port.Part{port.TextPart{Text: text}}}}}
	}

	transcript := []port.Message{
		userText("dropped question"),
		{Role: port.MessageAssistant, Parts: []port.Part{oldThinking, port.ToolCallPart{Call: oldCall}}},
		result(oldCall.ID, "dropped page"),
		{Role: port.MessageAssistant, Parts: []port.Part{port.TextPart{Text: "dropped answer"}}},
		userText("kept question"),
		{Role: port.MessageAssistant, Parts: []port.Part{thinking, port.ToolCallPart{Call: call, Native: callBlock}}},
		result(call.ID, "kept page"),
	}

	// Every message up to the kept answer is older than the cutoff; its
	// result is not, so the cut falls at the kept question.
	cutoff := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	appended := make([]time.Time, len(transcript))
	for i := range appended {
		appended[i] = cutoff.Add(-time.Hour)
	}
	appended[6] = cutoff

	cut := port.TranscriptCut(transcript, appended, cutoff)
	if cut != 4 {
		t.Fatalf("TranscriptCut = %d, want 4: at the kept question", cut)
	}

	m, api, _ := newModel(t, fixture(t, "answer.sse"))
	if _, err := collect(t.Context(), m, request(opus, transcript[cut:]...)); err != nil {
		t.Fatalf("Generate on the cut transcript: %v", err)
	}

	sent := api.requests(t)[0]
	checkRoles(t, sent, "user", "assistant", "user")

	if got, want := compactAll(t, sent.Messages[1].Content), []string{compact(t, thinking.Data), compact(t, callBlock.Data)}; !slices.Equal(got, want) {
		t.Errorf("the kept answer went as\n%v\nwant its thinking and call byte for byte\n%v", got, want)
	}

	if b := block(t, sent.Messages[2].Content[0]); b.Type != "tool_result" || b.ToolUseID != string(call.ID) {
		t.Errorf("the last message opens with a %s for %q, want the tool_result for %s", b.Type, b.ToolUseID, call.ID)
	}

	checkLeaves(t, api.body(0), "dropped question", "sig-dropped", "dropped thought", "toolu_old", "dropped page", "dropped answer")
}
