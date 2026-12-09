package responses

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

// computerCallItem is what this adapter reads of a computer_call item.
type computerCallItem struct {
	CallID  string            `json:"call_id"`
	Action  json.RawMessage   `json:"action"`
	Actions []json.RawMessage `json:"actions"`
	// PendingSafetyChecks need a person's acknowledgement, sent back in the
	// acknowledged_safety_checks of the call's output, which no part can
	// carry, so a call that has any fails the answer.
	PendingSafetyChecks []json.RawMessage `json:"pending_safety_checks"`
}

// openAIAction is one action of the built-in computer tool, in its own
// field names.
type openAIAction struct {
	Type    string        `json:"type"`
	Button  string        `json:"button"`
	X       int64         `json:"x"`
	Y       int64         `json:"y"`
	Keys    []string      `json:"keys"`
	Path    []openAIPoint `json:"path"`
	ScrollX int64         `json:"scroll_x"`
	ScrollY int64         `json:"scroll_y"`
	Text    string        `json:"text"`
}

type openAIPoint struct {
	X int64 `json:"x"`
	Y int64 `json:"y"`
}

// actionType is an action type of the built-in computer tool (openai-go v4
// responses.ComputerActionUnion): its fields, and the computer tool's action
// it is. An action with a field its type lacks fails, so an action the
// provider extends is noticed, not cut short.
type actionType struct {
	fields []string
	action func(a openAIAction, at *port.ScreenPoint) port.ComputerAction
}

var actionTypes = map[string]actionType{
	"click": {[]string{"button", "x", "y", "keys"}, func(a openAIAction, at *port.ScreenPoint) port.ComputerAction {
		return port.ClickAction{At: at, Button: buttonOf(a.Button), Hold: a.Keys}
	}},
	"double_click": {[]string{"x", "y", "keys"}, func(a openAIAction, at *port.ScreenPoint) port.ComputerAction {
		return port.ClickAction{At: at, Count: 2, Hold: a.Keys}
	}},
	"drag": {[]string{"path", "keys"}, func(a openAIAction, _ *port.ScreenPoint) port.ComputerAction {
		path := make([]port.ScreenPoint, len(a.Path))
		for i, p := range a.Path {
			path[i] = port.ScreenPoint(p)
		}

		return port.DragAction{Path: path, Hold: a.Keys}
	}},
	"keypress": {[]string{"keys"}, func(a openAIAction, _ *port.ScreenPoint) port.ComputerAction {
		return port.KeyAction{Keys: a.Keys}
	}},
	"move": {[]string{"x", "y", "keys"}, func(a openAIAction, at *port.ScreenPoint) port.ComputerAction {
		return port.MoveAction{At: at, Hold: a.Keys}
	}},
	"screenshot": {nil, func(openAIAction, *port.ScreenPoint) port.ComputerAction { return port.ScreenshotAction{} }},
	"scroll": {[]string{"x", "y", "scroll_x", "scroll_y", "keys"}, func(a openAIAction, at *port.ScreenPoint) port.ComputerAction {
		return port.ScrollAction{At: at, Right: port.ScrollClicks(a.ScrollX), Down: port.ScrollClicks(a.ScrollY), Hold: a.Keys}
	}},
	"type": {[]string{"text"}, func(a openAIAction, _ *port.ScreenPoint) port.ComputerAction {
		return port.TypeAction{Text: a.Text}
	}},
	"wait": {nil, func(openAIAction, *port.ScreenPoint) port.ComputerAction { return port.WaitAction{} }},
}

// computerCallOf translates a computer_call item into a call of the
// computer tool: its actions, item by item.
func computerCallOf(raw []byte) (port.ToolCall, error) {
	var item computerCallItem
	if err := json.Unmarshal(raw, &item); err != nil {
		return port.ToolCall{}, fmt.Errorf("%w: computer call: %w", errProtocol, err)
	}

	switch {
	case item.CallID == "":
		return port.ToolCall{}, fmt.Errorf("%w: a computer call without a call ID", errProtocol)
	case len(item.PendingSafetyChecks) > 0:
		return port.ToolCall{}, fmt.Errorf("%w: computer call %q has safety checks pending, which only a person may acknowledge", errProtocol, item.CallID)
	}

	args, err := item.args()
	if err != nil {
		return port.ToolCall{}, fmt.Errorf("computer call %q: %w", item.CallID, err)
	}

	encoded, err := json.Marshal(args)
	if err != nil {
		return port.ToolCall{}, err
	}

	return port.ToolCall{ID: port.ToolCallID(item.CallID), Name: port.ComputerToolName, Args: encoded}, nil
}

// args translates the item's batched actions, or the single action of an
// item from before batching.
func (item computerCallItem) args() (port.ComputerArgs, error) {
	actions := item.Actions
	if len(actions) == 0 && len(item.Action) > 0 && !bytes.Equal(item.Action, []byte("null")) {
		actions = []json.RawMessage{item.Action}
	}

	if len(actions) == 0 {
		return port.ComputerArgs{}, fmt.Errorf("%w: no action", errProtocol)
	}

	args := port.ComputerArgs{Actions: make([]port.ComputerAction, len(actions))}

	for i, raw := range actions {
		a, err := actionOf(raw)
		if err != nil {
			return port.ComputerArgs{}, fmt.Errorf("%w: action %d: %w", errProtocol, i, err)
		}

		args.Actions[i] = a
	}

	return args, nil
}

func actionOf(raw json.RawMessage) (port.ComputerAction, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}

	var a openAIAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}

	typ, ok := actionTypes[a.Type]
	if !ok {
		return nil, fmt.Errorf("the unknown type %q", a.Type)
	}

	for name := range maps.Keys(fields) {
		if name != "type" && !slices.Contains(typ.fields, name) {
			return nil, fmt.Errorf("a %s with the field %q", a.Type, name)
		}
	}

	return typ.action(a, &port.ScreenPoint{X: a.X, Y: a.Y}), nil
}

// buttonOf names a button of the built-in tool as the computer tool does.
// The tool calls the middle button the wheel; back and forward keep their
// names, which the computer tool's Validate refuses, so the model is told.
func buttonOf(b string) port.MouseButton {
	if b == "wheel" {
		return port.ButtonMiddle
	}

	return port.MouseButton(b)
}
