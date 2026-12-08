package responses

import (
	"bytes"
	"encoding/json"
	"fmt"

	"gosuda.org/dalbang/internal/port"
)

// The arguments a call of OpenAI's built-in computer tool is translated
// into: {"actions": [...]}, each action in the tool's own vocabulary with
// its fields in their own names. Decoding refuses a field this adapter does
// not know, so an action the provider extends is noticed, not cut short.
type (
	computerCallItem struct {
		CallID  string            `json:"call_id"`
		Action  json.RawMessage   `json:"action"`
		Actions []json.RawMessage `json:"actions"`
		// PendingSafetyChecks need a person's acknowledgement, which no part
		// can carry, so a call that has any fails the answer.
		PendingSafetyChecks []json.RawMessage `json:"pending_safety_checks"`
	}

	computerArgs struct {
		Actions []computerAction `json:"actions"`
	}

	computerAction struct {
		Type    string        `json:"type"`
		X       *int64        `json:"x,omitempty"`
		Y       *int64        `json:"y,omitempty"`
		Button  string        `json:"button,omitempty"`
		Keys    []string      `json:"keys,omitempty"`
		Path    []screenPoint `json:"path,omitempty"`
		ScrollX *int64        `json:"scroll_x,omitempty"`
		ScrollY *int64        `json:"scroll_y,omitempty"`
		Text    *string       `json:"text,omitempty"`
	}

	screenPoint struct {
		X int64 `json:"x"`
		Y int64 `json:"y"`
	}
)

// computerActionTypes are the actions of the built-in computer tool.
var computerActionTypes = map[string]bool{
	"click": true, "double_click": true, "drag": true, "keypress": true, "move": true,
	"screenshot": true, "scroll": true, "type": true, "wait": true,
}

// computerCallOf translates a computer_call item into a call of the
// computer tool.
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

// args decodes the item's batched actions, or the single action of an
// item from before batching.
func (item computerCallItem) args() (computerArgs, error) {
	actions := item.Actions
	if len(actions) == 0 && len(item.Action) > 0 && !bytes.Equal(item.Action, []byte("null")) {
		actions = []json.RawMessage{item.Action}
	}

	if len(actions) == 0 {
		return computerArgs{}, fmt.Errorf("%w: no action", errProtocol)
	}

	args := computerArgs{Actions: make([]computerAction, len(actions))}

	for i, raw := range actions {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()

		if err := dec.Decode(&args.Actions[i]); err != nil {
			return computerArgs{}, fmt.Errorf("%w: action %d: %w", errProtocol, i, err)
		}

		if !computerActionTypes[args.Actions[i].Type] {
			return computerArgs{}, fmt.Errorf("%w: action %d has the unknown type %q", errProtocol, i, args.Actions[i].Type)
		}
	}

	return args, nil
}
