package anthropic_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestGenerate_computerToolsetRoundTrip: a member call comes out as a call
// of the computer tool holding the one action the member is, and going back
// it is the member's own tool_use, answered by a tool_result that names the
// toolset and carries the screenshot.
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
		compact(t, call.Call.Args) != `{"actions":[{"type":"click","at":{"x":10,"y":20},"button":"left","hold":["shift"]}]}` {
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
			t.Fatalf("tools = %+v, want the computer toolset alone", sent.Tools)
		}

		// The members the computer tool has no action for are withheld.
		want := `{"cursor_position":{"enabled":false},"hold_key":{"enabled":false},"left_mouse_down":{"enabled":false},` +
			`"left_mouse_up":{"enabled":false},"zoom":{"enabled":false}}`
		if got := compact(t, sent.Tools[0].Configs); got != compact(t, []byte(want)) {
			t.Errorf("toolset configs = %s, want %s", got, want)
		}
	})

	t.Run("to another model", func(t *testing.T) {
		t.Parallel()

		sent := sendWithBlob(t, request(sonnet, userText("click it"), answer, result), screenshot)

		c := block(t, sent.Messages[1].Content[0])
		if c.Type != "tool_use" || c.Name != "computer" || c.ToolsetName != "" ||
			compact(t, c.Input) != `{"actions":[{"type":"click","at":{"x":10,"y":20},"button":"left","hold":["shift"]}]}` {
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

// TestGenerate_computerFailedResult: a failed computer call goes back as an
// error tool_result of its member holding the failure's text and the
// screenshot, so the next request stays valid.
func TestGenerate_computerFailedResult(t *testing.T) {
	t.Parallel()

	m, _, _ := newModel(t, fixture(t, "computer.sse"))

	req := request(opus, userText("click it"))
	req.Computer = true

	events, err := collect(t.Context(), m, req)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	call, _ := events[1].(port.ToolCallPart)
	screenshot := []byte("\x89PNG fake screenshot")
	next := request(opus, userText("click it"),
		port.Message{Role: port.MessageAssistant, Parts: []port.Part{call}},
		port.Message{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{CallID: "toolu_c1", Failed: true, Parts: []port.Part{
			port.TextPart{Text: "Action 1 (click) failed: a person took the screen."}, port.ImagePart{PNG: port.BlobRefOf(screenshot)},
		}}}},
		userText("go on"),
	)
	next.Computer = true

	sent := sendWithBlob(t, next, screenshot)

	if len(sent.Messages) != 3 || len(sent.Messages[2].Content) != 2 {
		t.Fatalf("messages = %+v, want the result and the next text in one user message", sent.Messages)
	}

	r := block(t, sent.Messages[2].Content[0])
	if got := fmt.Sprintf("%s %s %s error=%t parts=%d", r.Type, r.ToolUseID, r.ToolsetName, r.IsError, len(r.Content)); got != "tool_result toolu_c1 computer error=true parts=2" {
		t.Fatalf("result = %s, want an error tool_result of the member with the text and the screenshot", got)
	}

	if r.Content[0].Text != "Action 1 (click) failed: a person took the screen." {
		t.Errorf("the result says %q, want the failure", r.Content[0].Text)
	}

	checkImage(t, r.Content[1:], screenshot)
}

// TestGenerate_computerMembers: each member a request offers comes out as
// the one action it is, a member or field the toolset lacks fails the
// answer, and input whose values make no action comes out as a call the
// computer tool refuses, saying why. The streams are hand-written after
// anthropic-sdk-go v2.19.0's Computer*Input types.
func TestGenerate_computerMembers(t *testing.T) {
	t.Parallel()

	translations := []struct{ member, input, want string }{
		{"key", `{"text":"ctrl+shift+t","repeat":2}`, `{"type":"key","keys":["ctrl","shift","t"],"repeat":2}`},
		{"type", `{"text":"안녕"}`, `{"type":"type","text":"안녕"}`},
		{"mouse_move", `{"coordinate":[1,2]}`, `{"type":"move","at":{"x":1,"y":2}}`},
		{"left_click", `{}`, `{"type":"click","button":"left"}`},
		{"right_click", `{"coordinate":[3,4]}`, `{"type":"click","at":{"x":3,"y":4},"button":"right"}`},
		{"middle_click", `{"coordinate":[3,4]}`, `{"type":"click","at":{"x":3,"y":4},"button":"middle"}`},
		{"double_click", `{"coordinate":[5,6],"text":"alt"}`, `{"type":"click","at":{"x":5,"y":6},"button":"left","count":2,"hold":["alt"]}`},
		{"triple_click", `{"coordinate":[5,6]}`, `{"type":"click","at":{"x":5,"y":6},"button":"left","count":3}`},
		{"left_click_drag", `{"start_coordinate":[1,1],"coordinate":[9,9]}`, `{"type":"drag","path":[{"x":1,"y":1},{"x":9,"y":9}]}`},
		{"scroll", `{"scroll_amount":4,"scroll_direction":"up"}`, `{"type":"scroll","down":-4}`},
		{"scroll", `{"scroll_amount":2,"scroll_direction":"right","coordinate":[7,8]}`, `{"type":"scroll","at":{"x":7,"y":8},"right":2}`},
		{"wait", `{"duration":3}`, `{"type":"wait","seconds":3}`},
		{"screenshot", `{}`, `{"type":"screenshot"}`},
	}

	for _, c := range translations {
		m, _, _ := newModel(t, memberStream(c.member, c.input, "tool_use"))

		req := request(opus, userText("go"))
		req.Computer = true

		events, err := collect(t.Context(), m, req)
		if err != nil {
			t.Errorf("%s %s: Generate: %v", c.member, c.input, err)

			continue
		}

		call, _ := events[1].(port.ToolCallPart)
		if want := `{"actions":[` + c.want + "]}"; compact(t, call.Call.Args) != compact(t, []byte(want)) {
			t.Errorf("%s %s came out as %s, want %s", c.member, c.input, call.Call.Args, want)
		}
	}

	for _, c := range []struct{ member, input string }{
		{"zoom", `{"region":[0,0,10,10]}`},
		{"hold_key", `{"text":"shift","duration":1}`},
		{"mouse_move", `{"coordinate":[1,2],"text":"x"}`},
	} {
		m, _, _ := newModel(t, memberStream(c.member, c.input, "tool_use"))

		req := request(opus, userText("go"))
		req.Computer = true

		if _, err := collect(t.Context(), m, req); err == nil {
			t.Errorf("Generate took %s %s", c.member, c.input)
		} else if code, _ := port.Classify(err); code != port.CodeInternal {
			t.Errorf("%s %s: code = %s, want internal", c.member, c.input, code)
		}
	}
}

// TestGenerate_computerInputThatMakesNoAction: a member call whose values
// make no action, by a model's slip or because the output cap cut it and
// the SDK left {} of its input, keeps the answer: the call comes out with
// arguments the computer tool refuses, naming the member's problem, so the
// agent loop answers it Failed instead of failing the task.
func TestGenerate_computerInputThatMakesNoAction(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ member, input, stop, says string }{
		{"mouse_move", `{"coordinate":[1,2,3]}`, "tool_use", "a coordinate of 3 numbers"},
		{"mouse_move", `{"coordinate":"top"}`, "tool_use", "coordinate"},
		{"left_click_drag", `{"coordinate":[9,9]}`, "tool_use", "a drag needs a start and an end"},
		{"scroll", `{"scroll_amount":1,"scroll_direction":"sideways"}`, "tool_use", "sideways"},
		{"scroll", `{"scroll_amount":3,"scroll_dir`, "max_tokens", "scroll direction"},
		{"left_click_drag", `{"start_coordinate":[1,`, "max_tokens", "a drag needs a start and an end"},
	} {
		m, _, _ := newModel(t, memberStream(c.member, c.input, c.stop))

		req := request(opus, userText("go"))
		req.Computer = true

		events, err := collect(t.Context(), m, req)
		if err != nil {
			t.Errorf("%s %s: Generate: %v", c.member, c.input, err)

			continue
		}

		if last, want := events[len(events)-1], map[string]port.StopReason{"tool_use": port.StopToolUse, "max_tokens": port.StopMaxTokens}[c.stop]; last != want {
			t.Errorf("%s %s: the answer ends with %v, want %s", c.member, c.input, last, want)
		}

		call, _ := events[1].(port.ToolCallPart)

		_, err = port.Tool[port.ComputerArgs]{Name: port.ComputerToolName}.Decode(call.Call.Args)
		if invalid, ok := errors.AsType[*port.InvalidError](err); !ok || !strings.Contains(invalid.Reason, c.says) {
			t.Errorf("%s %s came out as %s, which decodes with %v; want a refusal that says %q", c.member, c.input, call.Call.Args, err, c.says)
		}
	}
}

// memberStream replies with a stream holding one call of the computer
// member with input, shaped as testdata/computer.sse, which stops for stop.
func memberStream(member, input, stop string) http.HandlerFunc {
	block, _ := json.Marshal(map[string]any{"type": "tool_use", "id": "toolu_m", "name": member, "toolset_name": "computer", "input": map[string]any{}})
	delta, _ := json.Marshal(map[string]any{"type": "input_json_delta", "partial_json": input})
	stream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_m\",\"type\":\"message\",\"role\":\"assistant\"," +
		"\"model\":\"claude-opus-5-5\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":" + string(block) + "}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":" + string(delta) + "}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"" + stop + "\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":9}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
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
