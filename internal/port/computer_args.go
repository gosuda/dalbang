package port

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Bounds of the computer tool's arguments. They keep one call short enough
// that a person waiting for the screen is not held off for long.
const (
	maxComputerActions = 20
	maxClickCount      = 3
	maxScrollClicks    = 20
	maxKeyRepeat       = 20
	maxWaitSeconds     = 10
	maxDragPoints      = 32
	maxChordKeys       = 8
)

// ComputerArgs are the computer tool's arguments, whether a model calls the
// tool as a function or through its provider's built-in tool, whose calls
// the adapters translate into them. The agent loop runs the actions in
// order, stops at the first that fails, and answers with one screenshot
// taken once the screen settles after the last action it ran.
type ComputerArgs struct {
	Actions []ComputerAction
}

// ComputerAction is one action of a computer call: a ScreenshotAction,
// ClickAction, MoveAction, DragAction, KeyAction, TypeAction, ScrollAction
// or WaitAction. On the wire it is an object whose "type" names the action
// and whose other fields are the action's own, and no others.
type ComputerAction interface {
	actionType() string
	check() error
}

// ScreenPoint is a point on the last screenshot, in its pixels.
type ScreenPoint struct {
	X int64 `json:"x"`
	Y int64 `json:"y"`
}

// MouseButton is a button a click presses.
type MouseButton string

const (
	ButtonLeft   MouseButton = "left"
	ButtonMiddle MouseButton = "middle"
	ButtonRight  MouseButton = "right"
)

// ScreenshotAction does nothing: the call's screenshot is the look.
type ScreenshotAction struct{}

// ClickAction clicks Count times, once when Count is 0, with Button, the
// left one when empty, at At, or where the pointer is when At is nil,
// holding the keys of Hold.
type ClickAction struct {
	At     *ScreenPoint `json:"at,omitempty"`
	Button MouseButton  `json:"button,omitempty"`
	Count  int64        `json:"count,omitempty"`
	Hold   []string     `json:"hold,omitempty"`
}

// MoveAction moves the pointer to At, holding the keys of Hold.
type MoveAction struct {
	At   *ScreenPoint `json:"at"`
	Hold []string     `json:"hold,omitempty"`
}

// DragAction presses the left button at the first point of Path, moves
// through the others and lets go at the last, holding the keys of Hold.
type DragAction struct {
	Path []ScreenPoint `json:"path"`
	Hold []string      `json:"hold,omitempty"`
}

// KeyAction presses the chord Keys, such as ctrl, shift and t, Repeat
// times, once when Repeat is 0.
type KeyAction struct {
	Keys   []string `json:"keys"`
	Repeat int64    `json:"repeat,omitempty"`
}

// TypeAction types Text as a keyboard would.
type TypeAction struct {
	Text string `json:"text"`
}

// ScrollAction turns the wheel at At, or where the pointer is when At is
// nil, by Right clicks to the right and Down clicks down; a negative count
// turns it the other way.
type ScrollAction struct {
	At    *ScreenPoint `json:"at,omitempty"`
	Right int64        `json:"right,omitempty"`
	Down  int64        `json:"down,omitempty"`
	Hold  []string     `json:"hold,omitempty"`
}

// WaitAction pauses for Seconds, one second when Seconds is 0, for the
// screen to change by itself.
type WaitAction struct {
	Seconds int64 `json:"seconds,omitempty"`
}

// ScrollPixelsPerClick is how far one wheel click scrolls, for a provider
// that gives scroll distances in pixels.
const ScrollPixelsPerClick = 100

// ScrollClicks converts a scroll distance in pixels into wheel clicks,
// rounding to the nearest click and to at least one click for a distance
// other than 0.
func ScrollClicks(pixels int64) int64 {
	clicks := (abs(pixels) + ScrollPixelsPerClick/2) / ScrollPixelsPerClick
	if pixels != 0 {
		clicks = max(clicks, 1)
	}

	if pixels < 0 {
		return -clicks
	}

	return clicks
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}

	return n
}

func (ScreenshotAction) actionType() string { return "screenshot" }
func (ClickAction) actionType() string      { return "click" }
func (MoveAction) actionType() string       { return "move" }
func (DragAction) actionType() string       { return "drag" }
func (KeyAction) actionType() string        { return "key" }
func (TypeAction) actionType() string       { return "type" }
func (ScrollAction) actionType() string     { return "scroll" }
func (WaitAction) actionType() string       { return "wait" }

// decodeAction decodes each type of action from its fields, refusing a
// field the type does not have.
var decodeAction = map[string]func(fields []byte) (ComputerAction, error){
	"screenshot": decodeFields[ScreenshotAction],
	"click":      decodeFields[ClickAction],
	"move":       decodeFields[MoveAction],
	"drag":       decodeFields[DragAction],
	"key":        decodeFields[KeyAction],
	"type":       decodeFields[TypeAction],
	"scroll":     decodeFields[ScrollAction],
	"wait":       decodeFields[WaitAction],
}

func decodeFields[A ComputerAction](fields []byte) (ComputerAction, error) {
	var a A

	dec := json.NewDecoder(bytes.NewReader(fields))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&a); err != nil {
		return nil, err
	}

	return a, nil
}

// actionTypes lists the action types for messages.
func actionTypes() string {
	return fmt.Sprint(slices.Sorted(maps.Keys(decodeAction)))
}

// MarshalJSON writes args as {"actions": [...]}, each action an object with
// its type.
func (a ComputerArgs) MarshalJSON() ([]byte, error) {
	actions := make([]json.RawMessage, len(a.Actions))

	for i, act := range a.Actions {
		if act == nil {
			return nil, fmt.Errorf("computer action %d is nil", i)
		}

		fields, err := json.Marshal(act)
		if err != nil {
			return nil, err
		}

		typ, err := json.Marshal(act.actionType())
		if err != nil {
			return nil, err
		}

		// fields is an object; the type goes in as its first member.
		head := append([]byte(`{"type":`), typ...)
		if len(fields) > len("{}") {
			head = append(head, ',')
		}

		actions[i] = append(head, fields[1:]...)
	}

	return json.Marshal(struct {
		Actions []json.RawMessage `json:"actions"`
	}{actions})
}

// UntranslatedComputerArgs are the arguments of a call of a provider's
// built-in computer tool whose input the adapter cannot translate into
// actions, as a call cut short or a model's slip leaves it. They never
// decode: Decode refuses them with reason, so the call is answered Failed
// and the model reads why, while the task goes on.
func UntranslatedComputerArgs(reason string) json.RawMessage {
	out, err := json.Marshal(map[string]string{"untranslated": reason})
	if err != nil {
		panic(err) // a map of strings always encodes
	}

	return out
}

// UnmarshalJSON reads what MarshalJSON writes. An action of an unknown type,
// or with a field its type does not have, fails, and so do
// UntranslatedComputerArgs, with their reason.
func (a *ComputerArgs) UnmarshalJSON(data []byte) error {
	var wire struct {
		Actions      []map[string]json.RawMessage `json:"actions"`
		Untranslated *string                      `json:"untranslated"`
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&wire); err != nil {
		return err
	}

	if wire.Untranslated != nil {
		return errors.New(*wire.Untranslated)
	}

	actions := make([]ComputerAction, len(wire.Actions))

	for i, fields := range wire.Actions {
		var typ string
		if raw, ok := fields["type"]; !ok || json.Unmarshal(raw, &typ) != nil {
			return fmt.Errorf("action %d: needs a type, one of %s", i, actionTypes())
		}

		decode, ok := decodeAction[typ]
		if !ok {
			return fmt.Errorf("action %d: the type %q is none of %s", i, typ, actionTypes())
		}

		delete(fields, "type")

		rest, err := json.Marshal(fields)
		if err != nil {
			return err
		}

		if actions[i], err = decode(rest); err != nil {
			return fmt.Errorf("action %d (%s): %w", i, typ, err)
		}
	}

	a.Actions = actions

	return nil
}

// Validate checks each action's values against its bounds. Decoding has
// already refused unknown types and fields.
func (a ComputerArgs) Validate() error {
	if len(a.Actions) == 0 || len(a.Actions) > maxComputerActions {
		return &InvalidError{Field: "actions", Reason: fmt.Sprintf("must hold 1 to %d actions", maxComputerActions)}
	}

	for i, act := range a.Actions {
		if act == nil {
			return &InvalidError{Field: fmt.Sprintf("actions[%d]", i), Reason: "must be an action"}
		}

		var invalid *InvalidError
		if err := act.check(); errors.As(err, &invalid) {
			return &InvalidError{Field: fmt.Sprintf("actions[%d].%s", i, invalid.Field), Reason: invalid.Reason}
		} else if err != nil {
			return err
		}
	}

	return nil
}

func (ScreenshotAction) check() error { return nil }

func (c ClickAction) check() error {
	switch {
	case c.Button != "" && c.Button != ButtonLeft && c.Button != ButtonMiddle && c.Button != ButtonRight:
		return &InvalidError{Field: "button", Reason: "must be left, middle or right"}
	case c.Count < 0 || c.Count > maxClickCount:
		return &InvalidError{Field: "count", Reason: fmt.Sprintf("must be 1 to %d", maxClickCount)}
	default:
		return errors.Join(optionalPoint("at", c.At), checkChord("hold", c.Hold, false))
	}
}

func (m MoveAction) check() error {
	if m.At == nil {
		return &InvalidError{Field: "at", Reason: "is required"}
	}

	return errors.Join(optionalPoint("at", m.At), checkChord("hold", m.Hold, false))
}

func (d DragAction) check() error {
	if len(d.Path) < 2 || len(d.Path) > maxDragPoints {
		return &InvalidError{Field: "path", Reason: fmt.Sprintf("must hold 2 to %d points", maxDragPoints)}
	}

	for i, p := range d.Path {
		if err := optionalPoint(fmt.Sprintf("path[%d]", i), &p); err != nil {
			return err
		}
	}

	return checkChord("hold", d.Hold, false)
}

func (k KeyAction) check() error {
	if k.Repeat < 0 || k.Repeat > maxKeyRepeat {
		return &InvalidError{Field: "repeat", Reason: fmt.Sprintf("must be 1 to %d", maxKeyRepeat)}
	}

	return checkChord("keys", k.Keys, true)
}

func (t TypeAction) check() error {
	return TextInput(t).Validate()
}

func (s ScrollAction) check() error {
	inRange := func(n int64) bool { return n >= -maxScrollClicks && n <= maxScrollClicks }

	switch {
	case s.Right == 0 && s.Down == 0:
		return &InvalidError{Field: "down", Reason: "and right must not both be 0"}
	case !inRange(s.Right):
		return &InvalidError{Field: "right", Reason: fmt.Sprintf("must be -%d to %d", maxScrollClicks, maxScrollClicks)}
	case !inRange(s.Down):
		return &InvalidError{Field: "down", Reason: fmt.Sprintf("must be -%d to %d", maxScrollClicks, maxScrollClicks)}
	default:
		return errors.Join(optionalPoint("at", s.At), checkChord("hold", s.Hold, false))
	}
}

func (w WaitAction) check() error {
	if w.Seconds < 0 || w.Seconds > maxWaitSeconds {
		return &InvalidError{Field: "seconds", Reason: fmt.Sprintf("must be 1 to %d", maxWaitSeconds)}
	}

	return nil
}

func optionalPoint(field string, p *ScreenPoint) error {
	if p != nil && (p.X < 0 || p.Y < 0) {
		return &InvalidError{Field: field, Reason: "must have x and y of 0 or more"}
	}

	return nil
}

// checkChord checks a list of key names, which must hold one at least when
// required. Which names a key exists for is the desktop's business.
func checkChord(field string, keys []string, required bool) error {
	switch {
	case required && len(keys) == 0:
		return &InvalidError{Field: field, Reason: "must name a key"}
	case len(keys) > maxChordKeys:
		return &InvalidError{Field: field, Reason: fmt.Sprintf("must name at most %d keys", maxChordKeys)}
	case slices.Contains(keys, ""):
		return &InvalidError{Field: field, Reason: "must not hold an empty key name"}
	default:
		return nil
	}
}

// JSONSchema is the schema of the function form of the computer tool.
func (ComputerArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(computerSchema)
}

// computerSchema lists every action's fields in one object, each saying
// which types take it, as the other tools' flat schemas do: a provider that
// reads function schemas need not support oneOf. Decoding refuses a field
// the action's type does not take.
const computerSchema = `{
	"type": "object",
	"properties": {
		"actions": {
			"type": "array",
			"minItems": 1,
			"maxItems": 20,
			"description": "The actions to run in order. The call stops at the first that fails and answers with one screenshot taken after the last it ran.",
			"items": {
				"type": "object",
				"properties": {
					"type": {"type": "string", "enum": ["screenshot", "click", "move", "drag", "key", "type", "scroll", "wait"],
						"description": "screenshot only looks: every call answers with a screenshot. Each other field names the types that take it; a field another type takes is refused."},
					"at": {"$ref": "#/$defs/point", "description": "click, scroll: where, the pointer's place when left out; move: where to, required."},
					"button": {"type": "string", "enum": ["left", "middle", "right"], "description": "click: the button; left when left out."},
					"count": {"type": "integer", "minimum": 1, "maximum": 3, "description": "click: 2 double clicks, 3 triple clicks; 1 when left out."},
					"hold": {"$ref": "#/$defs/keys", "description": "click, move, drag, scroll: keys held meanwhile, such as [\"shift\"]."},
					"path": {"type": "array", "items": {"$ref": "#/$defs/point"}, "minItems": 2, "maxItems": 32,
						"description": "drag, required: press at the first point, move through the others, let go at the last."},
					"keys": {"$ref": "#/$defs/keys", "description": "key, required: a key or keys pressed together, such as [\"Return\"] or [\"ctrl\", \"shift\", \"t\"]."},
					"repeat": {"type": "integer", "minimum": 1, "maximum": 20, "description": "key: how often; once when left out."},
					"text": {"type": "string", "description": "type, required: the text to type, any language."},
					"down": {"type": "integer", "minimum": -20, "maximum": 20, "description": "scroll: wheel clicks down; negative scrolls up."},
					"right": {"type": "integer", "minimum": -20, "maximum": 20, "description": "scroll: wheel clicks right; negative scrolls left."},
					"seconds": {"type": "integer", "minimum": 1, "maximum": 10, "description": "wait: how long; 1 when left out."}
				},
				"required": ["type"],
				"additionalProperties": false
			}
		}
	},
	"required": ["actions"],
	"additionalProperties": false,
	"$defs": {
		"point": {
			"type": "object",
			"description": "A point in the pixels of the last screenshot.",
			"properties": {"x": {"type": "integer", "minimum": 0}, "y": {"type": "integer", "minimum": 0}},
			"required": ["x", "y"],
			"additionalProperties": false
		},
		"keys": {"type": "array", "items": {"type": "string", "minLength": 1}, "maxItems": 8}
	}
}`
