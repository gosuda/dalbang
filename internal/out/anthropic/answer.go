package anthropic

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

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

// memberInput is the input of a computer toolset member, in its own field
// names (anthropic-sdk-go v2 Computer*Input).
type memberInput struct {
	Coordinate      []int64 `json:"coordinate"`
	StartCoordinate []int64 `json:"start_coordinate"`
	Text            string  `json:"text"`
	Repeat          int64   `json:"repeat"`
	Duration        int64   `json:"duration"`
	ScrollAmount    int64   `json:"scroll_amount"`
	ScrollDirection string  `json:"scroll_direction"`
}

// member is a computer toolset member a request offers (see tools): the
// fields of its input, and the action a call of it is.
type member struct {
	fields []string
	action func(in memberInput, at *port.ScreenPoint, hold []string) (port.ComputerAction, error)
}

func click(button port.MouseButton, count int64) member {
	return member{[]string{"coordinate", "text"}, func(_ memberInput, at *port.ScreenPoint, hold []string) (port.ComputerAction, error) {
		return port.ClickAction{At: at, Button: button, Count: count, Hold: hold}, nil
	}}
}

// members are the members a request offers. A call of another member, or
// with a field its member lacks, fails rather than being cut short.
var members = map[string]member{
	"key": {[]string{"text", "repeat"}, func(in memberInput, _ *port.ScreenPoint, _ []string) (port.ComputerAction, error) {
		return port.KeyAction{Keys: strings.Split(in.Text, "+"), Repeat: in.Repeat}, nil
	}},
	"type": {[]string{"text"}, func(in memberInput, _ *port.ScreenPoint, _ []string) (port.ComputerAction, error) {
		return port.TypeAction{Text: in.Text}, nil
	}},
	"mouse_move": {[]string{"coordinate"}, func(_ memberInput, at *port.ScreenPoint, _ []string) (port.ComputerAction, error) {
		return port.MoveAction{At: at}, nil
	}},
	"left_click":      click(port.ButtonLeft, 0),
	"right_click":     click(port.ButtonRight, 0),
	"middle_click":    click(port.ButtonMiddle, 0),
	"double_click":    click(port.ButtonLeft, 2),
	"triple_click":    click(port.ButtonLeft, 3),
	"left_click_drag": {[]string{"start_coordinate", "coordinate", "text"}, dragOf},
	"scroll":          {[]string{"scroll_amount", "scroll_direction", "coordinate", "text"}, scrollOf},
	"wait": {[]string{"duration"}, func(in memberInput, _ *port.ScreenPoint, _ []string) (port.ComputerAction, error) {
		return port.WaitAction{Seconds: in.Duration}, nil
	}},
	"screenshot": {nil, func(memberInput, *port.ScreenPoint, []string) (port.ComputerAction, error) {
		return port.ScreenshotAction{}, nil
	}},
}

// computerArgsOf translates a call of the member named name into the
// computer tool's arguments: one action. A member no request offers, or a
// field it lacks, is the toolset changing under the adapter and fails the
// answer. Input whose values make no action, such as the {} the SDK leaves
// of a call cut short, becomes arguments the agent loop refuses with why,
// so the call is answered Failed and the task goes on.
func computerArgsOf(name string, input json.RawMessage) (json.RawMessage, error) {
	action, err := actionOf(name, input)

	switch {
	case errors.Is(err, errProtocol):
		return nil, fmt.Errorf("%w: computer member %q with input %s", err, name, input)
	case err != nil:
		return port.UntranslatedComputerArgs(fmt.Sprintf("the %s call with input %s makes no action: %v", name, input, err)), nil
	}

	out, err := json.Marshal(port.ComputerArgs{Actions: []port.ComputerAction{action}})
	if err != nil {
		return nil, fmt.Errorf("anthropic: encode computer arguments: %w", err)
	}

	return out, nil
}

func actionOf(name string, input json.RawMessage) (port.ComputerAction, error) {
	m, ok := members[name]
	if !ok {
		return nil, fmt.Errorf("%w: no request offers this member", errProtocol)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(input, &fields); err != nil {
		return nil, err
	}

	for field := range maps.Keys(fields) {
		if !slices.Contains(m.fields, field) {
			return nil, fmt.Errorf("%w: the member takes no field %q", errProtocol, field)
		}
	}

	var in memberInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, err
	}

	at, err := pointOf(in.Coordinate)
	if err != nil {
		return nil, err
	}

	var hold []string
	if in.Text != "" {
		hold = strings.Split(in.Text, "+")
	}

	return m.action(in, at, hold)
}

// pointOf reads an (x, y) coordinate, nil when there is none.
func pointOf(c []int64) (*port.ScreenPoint, error) {
	switch len(c) {
	case 0:
		return nil, nil
	case 2:
		return &port.ScreenPoint{X: c[0], Y: c[1]}, nil
	default:
		return nil, fmt.Errorf("a coordinate of %d numbers, not 2", len(c))
	}
}

func dragOf(in memberInput, _ *port.ScreenPoint, hold []string) (port.ComputerAction, error) {
	start, err := pointOf(in.StartCoordinate)
	if err != nil || start == nil {
		return nil, errors.Join(errors.New("a drag needs a start and an end"), err)
	}

	end, err := pointOf(in.Coordinate)
	if err != nil || end == nil {
		return nil, errors.Join(errors.New("a drag needs a start and an end"), err)
	}

	return port.DragAction{Path: []port.ScreenPoint{*start, *end}, Hold: hold}, nil
}

func scrollOf(in memberInput, at *port.ScreenPoint, hold []string) (port.ComputerAction, error) {
	s := port.ScrollAction{At: at, Hold: hold}

	switch in.ScrollDirection {
	case "up":
		s.Down = -in.ScrollAmount
	case "down":
		s.Down = in.ScrollAmount
	case "left":
		s.Right = -in.ScrollAmount
	case "right":
		s.Right = in.ScrollAmount
	default:
		return nil, fmt.Errorf("the scroll direction %q", in.ScrollDirection)
	}

	return s, nil
}
