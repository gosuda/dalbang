package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"

	"gosuda.org/dalbang/internal/port"
)

// computerToolset is the toolset_name of the computer toolset's members.
const computerToolset = "computer"

// webSearch is the name of the web search server tool.
const webSearch = "web_search"

// answer follows the events of one streamed answer and turns them into
// model events. The SDK's accumulator keeps each block as the API sent it,
// with its deltas applied, so a finished block holds the exact JSON a
// continuation must send back.
type answer struct {
	model port.ModelRef
	acc   sdk.Message
	// finished marks each block whose content_block_stop has come, so each
	// yields its part once and none is left out.
	finished []bool
	stopped  bool
}

func (a *answer) read(ev sdk.MessageStreamEventUnion) ([]port.ModelEvent, error) {
	if a.stopped {
		return nil, fmt.Errorf("%w: event %q after message_stop", errProtocol, ev.Type)
	}

	switch ev.Type {
	case "message_start", "message_delta":
		if err := a.accumulate(ev); err != nil {
			return nil, err
		}

		return []port.ModelEvent{a.usage()}, nil
	case "content_block_start":
		a.finished = append(a.finished, false)

		return nil, a.accumulate(ev)
	case "content_block_delta":
		return a.delta(ev)
	case "content_block_stop":
		return a.finish(ev)
	case "message_stop":
		return a.stop(ev)
	default:
		return nil, fmt.Errorf("%w: event %q", errProtocol, ev.Type)
	}
}

func (a *answer) accumulate(ev sdk.MessageStreamEventUnion) error {
	if err := a.acc.Accumulate(ev); err != nil {
		return fmt.Errorf("%w: %w", errProtocol, err)
	}

	return nil
}

func (a *answer) delta(ev sdk.MessageStreamEventUnion) ([]port.ModelEvent, error) {
	switch ev.Delta.Type {
	case "text_delta":
		if err := a.accumulate(ev); err != nil {
			return nil, err
		}

		return []port.ModelEvent{port.TextDelta{Text: ev.Delta.Text}}, nil
	case "input_json_delta", "thinking_delta", "signature_delta", "citations_delta":
		return nil, a.accumulate(ev)
	default:
		return nil, fmt.Errorf("%w: delta %q", errProtocol, ev.Delta.Type)
	}
}

func (a *answer) finish(ev sdk.MessageStreamEventUnion) ([]port.ModelEvent, error) {
	if err := a.accumulate(ev); err != nil {
		return nil, err
	}

	if a.finished[ev.Index] {
		return nil, fmt.Errorf("%w: block %d stopped twice", errProtocol, ev.Index)
	}

	a.finished[ev.Index] = true

	part, err := partOf(a.model, a.acc.Content[ev.Index])
	if err != nil {
		return nil, err
	}

	return []port.ModelEvent{part}, nil
}

func (a *answer) stop(ev sdk.MessageStreamEventUnion) ([]port.ModelEvent, error) {
	if err := a.accumulate(ev); err != nil {
		return nil, err
	}

	for i, done := range a.finished {
		if !done {
			return nil, fmt.Errorf("%w: block %d never stopped", errProtocol, i)
		}
	}

	reason, err := stopReason(a.acc.StopReason)
	if err != nil {
		return nil, err
	}

	a.stopped = true

	return []port.ModelEvent{reason}, nil
}

// usage counts the answer so far. The API counts cache reads and writes
// apart from input_tokens; port.TokenUsage counts them in Input.
func (a *answer) usage() port.TokenUsage {
	u := a.acc.Usage

	return port.TokenUsage{
		Input:       u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens,
		CachedInput: u.CacheReadInputTokens,
		Output:      u.OutputTokens,
	}
}

func stopReason(r sdk.StopReason) (port.StopReason, error) {
	switch r {
	case sdk.StopReasonEndTurn:
		return port.StopEndTurn, nil
	case sdk.StopReasonToolUse:
		return port.StopToolUse, nil
	case sdk.StopReasonMaxTokens, sdk.StopReasonModelContextWindowExceeded:
		return port.StopMaxTokens, nil
	case sdk.StopReasonRefusal:
		return port.StopRefusal, nil
	case sdk.StopReasonPauseTurn:
		return port.StopPaused, nil
	default:
		// Requests set no stop sequences, so stop_sequence is as unexpected as
		// a reason this package does not know.
		return "", fmt.Errorf("%w: stop reason %q", errProtocol, r)
	}
}

// partOf turns a finished block into the part the transcript keeps.
func partOf(model port.ModelRef, block sdk.ContentBlockUnion) (port.ModelEvent, error) {
	native := port.Continuation{Producer: model, Data: []byte(block.RawJSON())}

	switch block.Type {
	case "text":
		return textPart(block, native)
	case "thinking", "redacted_thinking", "web_search_tool_result":
		return native, nil
	case "server_tool_use":
		if block.Name != webSearch {
			return nil, fmt.Errorf("%w: server tool %q, which no request offers", errProtocol, block.Name)
		}

		return native, nil
	case "tool_use":
		return toolCallPart(block, native)
	default:
		return nil, fmt.Errorf("%w: content block %q", errProtocol, block.Type)
	}
}

func textPart(block sdk.ContentBlockUnion, native port.Continuation) (port.TextPart, error) {
	part := port.TextPart{Text: block.Text}
	if len(block.Citations) == 0 {
		return part, nil
	}

	part.Native = native

	for i, c := range block.Citations {
		if c.Type != "web_search_result_location" || c.URL == "" {
			return port.TextPart{}, fmt.Errorf("%w: citation %d is a %q with URL %q, not a web search result", errProtocol, i, c.Type, c.URL)
		}

		part.Citations = append(part.Citations, port.Citation{
			URL:   port.UntrustedText(c.URL),
			Title: port.UntrustedText(c.Title),
		})
	}

	return part, nil
}

func toolCallPart(block sdk.ContentBlockUnion, native port.Continuation) (port.ToolCallPart, error) {
	switch block.ToolsetName {
	case "":
		return port.ToolCallPart{Call: port.ToolCall{
			ID: port.ToolCallID(block.ID), Name: port.ToolName(block.Name), Args: bytes.Clone(block.Input),
		}}, nil
	case computerToolset:
		args, err := computerArgsOf(block.Name, block.Input)
		if err != nil {
			return port.ToolCallPart{}, err
		}

		return port.ToolCallPart{
			Call:   port.ToolCall{ID: port.ToolCallID(block.ID), Name: port.ComputerToolName, Args: args},
			Native: native,
		}, nil
	default:
		return port.ToolCallPart{}, fmt.Errorf("%w: a call from toolset %q, which no request offers", errProtocol, block.ToolsetName)
	}
}

// computerArgs is a call of a computer toolset member as the arguments of
// the computer tool: the member's input with its name as Action. Pointers
// keep an argument the model sent as zero apart from one it left out.
type computerArgs struct {
	Action          string  `json:"action"`
	Coordinate      []int64 `json:"coordinate,omitempty"`
	StartCoordinate []int64 `json:"start_coordinate,omitempty"`
	Region          []int64 `json:"region,omitempty"`
	Text            *string `json:"text,omitempty"`
	Repeat          *int64  `json:"repeat,omitempty"`
	Duration        *int64  `json:"duration,omitempty"`
	ScrollAmount    *int64  `json:"scroll_amount,omitempty"`
	ScrollDirection *string `json:"scroll_direction,omitempty"`
}

// computerArgsOf translates the input of the member named member. A member
// the toolset version does not have, or an input field no member takes,
// fails rather than being dropped.
func computerArgsOf(member string, input json.RawMessage) (json.RawMessage, error) {
	if (sdk.ComputerToolUseBlockUnion{Name: member}).AsAny() == nil {
		return nil, fmt.Errorf("%w: computer member %q", errProtocol, member)
	}

	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()

	var args computerArgs
	if err := dec.Decode(&args); err != nil || args.Action != "" {
		return nil, fmt.Errorf("%w: input of computer member %q: %s", errProtocol, member, input)
	}

	args.Action = member

	out, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("anthropic: encode computer arguments: %w", err)
	}

	return out, nil
}
