package anthropic_test

import (
	"encoding/base64"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestGenerate_computerToolsetRoundTrip: a member call comes out as a call
// of the computer tool with the member as action, and going back it is the
// member's own tool_use, answered by a tool_result that names the toolset
// and carries the screenshot.
func TestGenerate_computerToolsetRoundTrip(t *testing.T) {
	t.Parallel()

	m, _, _ := newModel(t, fixture(t, "computer.sse"))

	req := request(opus, userText("click it"))
	req.Computer = true

	events, err := collect(t.Context(), m, req)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	call, ok := events[1].(port.ToolCallPart)
	if !ok {
		t.Fatalf("event 1 = %#v, want a call", events[1])
	}

	if call.Call.ID != "toolu_c1" || call.Call.Name != port.ComputerToolName ||
		compact(t, call.Call.Args) != `{"action":"left_click","coordinate":[10,20],"text":"shift"}` {
		t.Errorf("call = %+v args %s", call.Call, call.Call.Args)
	}

	if !call.Native.ReplaysTo(opus) {
		t.Fatalf("the call's Native %+v does not replay to opus", call.Native)
	}

	screenshot := []byte("\x89PNG fake screenshot")
	answer := port.Message{Role: port.MessageAssistant, Parts: []port.Part{call}}
	result := port.Message{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{
		CallID: "toolu_c1", Parts: []port.Part{port.ImagePart{PNG: port.BlobRefOf(screenshot)}},
	}}}

	t.Run("to its model", func(t *testing.T) {
		t.Parallel()

		next := request(opus, userText("click it"), answer, result)
		next.Computer = true

		sent := sendWithBlob(t, next, screenshot)

		if got, want := compact(t, sent.Messages[1].Content[0]), compact(t, call.Native.Data); got != want {
			t.Errorf("the call went back as %s, want %s", got, want)
		}

		r := block(t, sent.Messages[2].Content[0])
		if r.Type != "tool_result" || r.ToolUseID != "toolu_c1" || r.ToolsetName != "computer" {
			t.Errorf("result = %+v, want a tool_result for the computer member", r)
		}

		checkImage(t, r.Content, screenshot)

		if len(sent.Tools) != 1 || sent.Tools[0].Type != "computer_toolset_20260801" {
			t.Errorf("tools = %+v, want the computer toolset alone", sent.Tools)
		}
	})

	t.Run("to another model", func(t *testing.T) {
		t.Parallel()

		sent := sendWithBlob(t, request(sonnet, userText("click it"), answer, result), screenshot)

		c := block(t, sent.Messages[1].Content[0])
		if c.Type != "tool_use" || c.Name != "computer" || c.ToolsetName != "" ||
			compact(t, c.Input) != `{"action":"left_click","coordinate":[10,20],"text":"shift"}` {
			t.Errorf("the call went to sonnet as %+v", c)
		}

		if r := block(t, sent.Messages[2].Content[0]); r.ToolsetName != "" {
			t.Errorf("the result names toolset %q for a call sent as a function", r.ToolsetName)
		}
	})
}

// TestGenerate_imagesAndFailedResults: a user's image goes as a base64 PNG
// from the blob store, and a failed result is marked is_error.
func TestGenerate_imagesAndFailedResults(t *testing.T) {
	t.Parallel()

	photo := []byte("\x89PNG fake photo")
	call := port.ToolCallPart{Call: port.ToolCall{ID: "toolu_f", Name: "read_page", Args: []byte(`{}`)}}

	sent := sendWithBlob(t, request(opus,
		port.Message{Role: port.MessageUser, Parts: []port.Part{port.ImagePart{PNG: port.BlobRefOf(photo)}}},
		port.Message{Role: port.MessageAssistant, Parts: []port.Part{call}},
		port.Message{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: "toolu_f", Failed: true, Parts: []port.Part{port.TextPart{Text: "no such page"}}}}},
	), photo)

	checkImage(t, []sentBlock{block(t, sent.Messages[0].Content[0])}, photo)

	if r := block(t, sent.Messages[2].Content[0]); r.Type != "tool_result" || !r.IsError || len(r.Content) != 1 || r.Content[0].Text != "no such page" {
		t.Errorf("result = %+v, want a failed tool_result with its text", r)
	}
}

// TestGenerate_unknownComputerMember: a member this toolset version lacks
// fails the stream instead of reaching the agent loop.
func TestGenerate_unknownComputerMember(t *testing.T) {
	t.Parallel()

	m, _, _ := newModel(t, fixture(t, "unknown_member.sse"))

	req := request(opus, userText("hi"))
	req.Computer = true

	if _, err := collect(t.Context(), m, req); err == nil {
		t.Fatal("Generate took a call of the member teleport")
	} else if code, _ := port.Classify(err); code != port.CodeInternal {
		t.Errorf("code = %s, want internal", code)
	}
}

func sendWithBlob(t *testing.T, req port.ModelRequest, png []byte) sentRequest {
	t.Helper()

	m, api, blobs := newModel(t, fixture(t, "refusal.sse"))
	if _, err := blobs.PutBlob(t.Context(), png); err != nil {
		t.Fatal(err)
	}

	if _, err := collect(t.Context(), m, req); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	return api.requests(t)[0]
}

func checkImage(t *testing.T, content []sentBlock, png []byte) {
	t.Helper()

	if len(content) != 1 || content[0].Type != "image" || content[0].Source == nil {
		t.Fatalf("content = %+v, want one image", content)
	}

	src := content[0].Source
	if src.Type != "base64" || src.MediaType != "image/png" || src.Data != base64.StdEncoding.EncodeToString(png) {
		t.Errorf("image source = %+v, want the blob as base64 PNG", src)
	}
}
