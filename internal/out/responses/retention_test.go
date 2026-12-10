package responses_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

// TestGenerate_afterRetentionDroppedAPrefix: for OpenAI and xAI alike, a
// transcript whose old turns a retention sweep dropped, as
// port.TranscriptCut allows, goes out starting with the kept user message,
// with the kept answer's reasoning and call items byte for byte and the
// call's output after them, and nothing of the dropped turns. Whether the
// live APIs take such a request with its continuations is checked only
// against the fixture.
func TestGenerate_afterRetentionDroppedAPrefix(t *testing.T) {
	const (
		oldReasoning = `{"id":"rs_old","type":"reasoning","summary":[],"encrypted_content":"dropped-reasoning"}`
		reasoning    = `{"id":"rs_kept","type":"reasoning","summary":[],"encrypted_content":"kept-reasoning"}`
		call         = `{"id":"fc_kept","type":"function_call","call_id":"call_kept","name":"read_file","arguments":"{\"path\":\"kept.md\"}","status":"completed"}`
	)

	for _, model := range []port.ModelRef{gpt, grok} {
		t.Run(string(model.Provider), func(t *testing.T) {
			result := func(id port.ToolCallID, text string) port.Message {
				return port.Message{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: id, Parts: []port.Part{port.TextPart{Text: text}}}}}
			}
			oldCall := port.ToolCall{ID: "call_old", Name: "read_file", Args: json.RawMessage(`{"path":"dropped.md"}`)}
			keptCall := port.ToolCall{ID: "call_kept", Name: "read_file", Args: json.RawMessage(`{"path":"kept.md"}`)}

			transcript := []port.Message{
				userText("dropped question"),
				{Role: port.MessageAssistant, Parts: []port.Part{native(model, oldReasoning), port.ToolCallPart{Call: oldCall}}},
				result(oldCall.ID, "dropped notes"),
				{Role: port.MessageAssistant, Parts: []port.Part{port.TextPart{Text: "dropped answer"}}},
				userText("kept question"),
				{Role: port.MessageAssistant, Parts: []port.Part{native(model, reasoning), port.ToolCallPart{Call: keptCall, Native: native(model, call)}}},
				result(keptCall.ID, "kept notes"),
			}

			// Every message up to the kept answer is older than the
			// cutoff; its result is not, so the cut falls at the kept
			// question.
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

			m, fake := newModel(t, model.Provider, memrepo.New(), fixture(t, "text.sse"))
			if _, err := collect(t, m.Generate(t.Context(), port.ModelRequest{Model: model, Transcript: transcript[cut:]})); err != nil {
				t.Fatalf("Generate on the cut transcript: %v", err)
			}

			checkItems(t, "input", fake.only().Input, []string{
				`{"type":"message","role":"user","content":[{"type":"input_text","text":"kept question"}]}`,
				reasoning,
				call,
				`{"type":"function_call_output","call_id":"call_kept","output":[{"type":"input_text","text":"kept notes"}]}`,
			})

			body := fake.requests()[0].Body
			for _, dropped := range []string{"dropped question", "dropped-reasoning", "call_old", "dropped notes", "dropped answer"} {
				if bytes.Contains(body, []byte(dropped)) {
					t.Errorf("the request carries %q, which retention dropped", dropped)
				}
			}
		})
	}
}
