package port_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

var computerTool = port.Tool[port.ComputerArgs]{Name: port.ComputerToolName}

// TestComputerArgs_roundTrip: every action type decodes from its wire form
// into its own type with its fields, and encodes back to the same JSON.
func TestComputerArgs_roundTrip(t *testing.T) {
	wire := `{"actions":[
		{"type":"screenshot"},
		{"type":"click","at":{"x":1,"y":2},"button":"right","count":2,"hold":["shift"]},
		{"type":"click"},
		{"type":"move","at":{"x":3,"y":4}},
		{"type":"drag","path":[{"x":5,"y":6},{"x":7,"y":8}],"hold":["alt"]},
		{"type":"key","keys":["ctrl","s"],"repeat":3},
		{"type":"type","text":"안녕 <b> & c"},
		{"type":"scroll","at":{"x":9,"y":10},"right":-1,"down":2},
		{"type":"wait","seconds":4}
	]}`
	want := port.ComputerArgs{Actions: []port.ComputerAction{
		port.ScreenshotAction{},
		port.ClickAction{At: &port.ScreenPoint{X: 1, Y: 2}, Button: port.ButtonRight, Count: 2, Hold: []string{"shift"}},
		port.ClickAction{},
		port.MoveAction{At: &port.ScreenPoint{X: 3, Y: 4}},
		port.DragAction{Path: []port.ScreenPoint{{X: 5, Y: 6}, {X: 7, Y: 8}}, Hold: []string{"alt"}},
		port.KeyAction{Keys: []string{"ctrl", "s"}, Repeat: 3},
		port.TypeAction{Text: "안녕 <b> & c"},
		port.ScrollAction{At: &port.ScreenPoint{X: 9, Y: 10}, Right: -1, Down: 2},
		port.WaitAction{Seconds: 4},
	}}

	got, err := computerTool.Decode(json.RawMessage(wire))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("decoded %#v\nwant %#v", got, want)
	}

	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var a, b any
	if json.Unmarshal(encoded, &a) != nil || json.Unmarshal([]byte(wire), &b) != nil || !reflect.DeepEqual(a, b) {
		t.Errorf("encoded %s, want %s", encoded, wire)
	}
}

// TestComputerArgs_decodeRefuses: an action of no known type, with a field
// its type lacks, or without a type does not decode.
func TestComputerArgs_decodeRefuses(t *testing.T) {
	for name, wire := range map[string]string{
		"unknown type":          `{"actions":[{"type":"zoom"}]}`,
		"no type":               `{"actions":[{"at":{"x":1,"y":1}}]}`,
		"field of another type": `{"actions":[{"type":"click","text":"hi"}]}`,
		"unknown point field":   `{"actions":[{"type":"move","at":{"x":1,"y":1,"z":1}}]}`,
		"unknown top field":     `{"actions":[{"type":"screenshot"}],"action":"click"}`,
		"not an object":         `{"actions":["screenshot"]}`,
	} {
		_, err := computerTool.Decode(json.RawMessage(wire))
		if invalid, ok := errors.AsType[*port.InvalidError](err); !ok || invalid.Field != "arguments" {
			t.Errorf("%s: Decode = %v, want an invalid arguments error", name, err)
		}
	}
}

// TestComputerArgs_validateRejects: each value outside its action's bounds
// is refused, naming the action and its field.
func TestComputerArgs_validateRejects(t *testing.T) {
	at := &port.ScreenPoint{X: 1, Y: 1}
	tooMany := slices.Repeat([]port.ComputerAction{port.ScreenshotAction{}}, 21)

	cases := []struct {
		name    string
		actions []port.ComputerAction
		field   string
	}{
		{"no actions", nil, "actions"},
		{"too many actions", tooMany, "actions"},
		{"nil action", []port.ComputerAction{nil}, "actions[0]"},
		{"back button", []port.ComputerAction{port.ScreenshotAction{}, port.ClickAction{At: at, Button: "back"}}, "actions[1].button"},
		{"quadruple click", []port.ComputerAction{port.ClickAction{At: at, Count: 4}}, "actions[0].count"},
		{"negative point", []port.ComputerAction{port.ClickAction{At: &port.ScreenPoint{X: -1, Y: 0}}}, "actions[0].at"},
		{"move nowhere", []port.ComputerAction{port.MoveAction{}}, "actions[0].at"},
		{"one-point drag", []port.ComputerAction{port.DragAction{Path: []port.ScreenPoint{{X: 1, Y: 1}}}}, "actions[0].path"},
		{"drag off screen", []port.ComputerAction{port.DragAction{Path: []port.ScreenPoint{{X: 1, Y: 1}, {X: 2, Y: -2}}}}, "actions[0].path[1]"},
		{"no keys", []port.ComputerAction{port.KeyAction{}}, "actions[0].keys"},
		{"empty key", []port.ComputerAction{port.KeyAction{Keys: []string{"ctrl", ""}}}, "actions[0].keys"},
		{"nine keys", []port.ComputerAction{port.KeyAction{Keys: strings.Split("abcdefghi", "")}}, "actions[0].keys"},
		{"repeat too often", []port.ComputerAction{port.KeyAction{Keys: []string{"a"}, Repeat: 21}}, "actions[0].repeat"},
		{"empty hold", []port.ComputerAction{port.ClickAction{At: at, Hold: []string{""}}}, "actions[0].hold"},
		{"empty text", []port.ComputerAction{port.TypeAction{}}, "actions[0].text"},
		{"still scroll", []port.ComputerAction{port.ScrollAction{At: at}}, "actions[0].down"},
		{"long scroll", []port.ComputerAction{port.ScrollAction{Right: -21}}, "actions[0].right"},
		{"long wait", []port.ComputerAction{port.WaitAction{Seconds: 11}}, "actions[0].seconds"},
		{"negative wait", []port.ComputerAction{port.WaitAction{Seconds: -1}}, "actions[0].seconds"},
	}

	for _, c := range cases {
		err := port.ComputerArgs{Actions: c.actions}.Validate()
		if invalid, ok := errors.AsType[*port.InvalidError](err); !ok || invalid.Field != c.field {
			t.Errorf("%s: Validate = %v, want an invalid %s", c.name, err, c.field)
		}
	}
}

// TestComputerArgs_schemaNamesWhatDecodes: the function form's schema offers
// exactly the action types that decode, so a model is shown no action the
// tool refuses and none it accepts is hidden.
func TestComputerArgs_schemaNamesWhatDecodes(t *testing.T) {
	var schema struct {
		Properties struct {
			Actions struct {
				Items struct {
					OneOf []struct {
						Properties struct {
							Type struct {
								Const string `json:"const"`
							} `json:"type"`
						} `json:"properties"`
					} `json:"oneOf"`
				} `json:"items"`
			} `json:"actions"`
		} `json:"properties"`
	}

	if err := json.Unmarshal(computerTool.Spec().Parameters, &schema); err != nil {
		t.Fatalf("the schema is not JSON: %v", err)
	}

	var offered []string
	for _, v := range schema.Properties.Actions.Items.OneOf {
		offered = append(offered, v.Properties.Type.Const)
	}

	slices.Sort(offered)

	want := []string{"click", "drag", "key", "move", "screenshot", "scroll", "type", "wait"}
	if !slices.Equal(offered, want) {
		t.Errorf("the schema offers %v, want %v", offered, want)
	}

	for _, typ := range want {
		_, err := computerTool.Decode(json.RawMessage(`{"actions":[{"type":"` + typ + `"}]}`))
		if invalid, ok := errors.AsType[*port.InvalidError](err); ok && invalid.Field == "arguments" {
			t.Errorf("%s: does not decode: %v", typ, err)
		}
	}
}

// TestScrollClicks: a distance in pixels rounds to the nearest wheel click,
// and to one at least when it is not 0, keeping its sign.
func TestScrollClicks(t *testing.T) {
	for pixels, want := range map[int64]int64{0: 0, 1: 1, -1: -1, 49: 1, 149: 1, 150: 2, -260: -3, 2000: 20} {
		if got := port.ScrollClicks(pixels); got != want {
			t.Errorf("ScrollClicks(%d) = %d, want %d", pixels, got, want)
		}
	}
}
