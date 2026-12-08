package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

const (
	// The settle rule of a screenshot: it waits for the screen to rest for
	// settleQuiet after the action, at most settleLimit.
	settleQuiet = 300 * time.Millisecond
	settleLimit = 3 * time.Second
	// maxScrollClicks bounds one scroll, a few screens' worth.
	maxScrollClicks = 20
)

// The computer tool's actions.
type computerAction string

const (
	actionScreenshot  computerAction = "screenshot"
	actionClick       computerAction = "click"
	actionDoubleClick computerAction = "double_click"
	actionType        computerAction = "type"
	actionKey         computerAction = "key"
	actionScroll      computerAction = "scroll"
	actionDrag        computerAction = "drag"
)

// screenPoint is a point on the last screenshot, in its pixels.
type screenPoint struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// computerArgs are the computer tool's arguments. A provider's built-in
// computer tool has its calls translated into them.
type computerArgs struct {
	Action computerAction `json:"action"`
	// At is where a click, double click or scroll happens and where a drag
	// starts.
	At *screenPoint `json:"at,omitempty"`
	// To is where a drag ends.
	To *screenPoint `json:"to,omitempty"`
	// Button is the button a click presses: left, middle or right; left when
	// empty.
	Button string `json:"button,omitempty"`
	// Text is what type types.
	Text string `json:"text,omitempty"`
	// Keys is the key or chord key presses, such as Return or ctrl+shift+t.
	Keys string `json:"keys,omitempty"`
	// Direction and Clicks say how a scroll turns the wheel.
	Direction string `json:"direction,omitempty"`
	Clicks    int    `json:"clicks,omitempty"`
}

func (computerArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"action": {"type": "string", "enum": ["screenshot", "click", "double_click", "type", "key", "scroll", "drag"]},
			"at": {"$ref": "#/$defs/point", "description": "click, double_click and scroll: where; drag: where it starts."},
			"to": {"$ref": "#/$defs/point", "description": "drag: where it ends."},
			"button": {"type": "string", "enum": ["left", "middle", "right"], "description": "click: the button; left when left out."},
			"text": {"type": "string", "description": "type: the text to type, any language."},
			"keys": {"type": "string", "description": "key: a key or chord such as Return, Escape or ctrl+shift+t."},
			"direction": {"type": "string", "enum": ["up", "down", "left", "right"], "description": "scroll: which way."},
			"clicks": {"type": "integer", "minimum": 1, "maximum": 20, "description": "scroll: how far, in wheel clicks; 3 when left out."}
		},
		"required": ["action"],
		"additionalProperties": false,
		"$defs": {
			"point": {
				"type": "object",
				"properties": {"x": {"type": "integer", "minimum": 0}, "y": {"type": "integer", "minimum": 0}},
				"required": ["x", "y"],
				"additionalProperties": false
			}
		}
	}`)
}

// Validate checks that each action has what it needs and nothing another
// action takes.
func (a computerArgs) Validate() error {
	rule, ok := actionRules[a.Action]
	if !ok {
		return &port.InvalidError{Field: "action", Reason: "must be screenshot, click, double_click, type, key, scroll or drag"}
	}

	given := []struct {
		field string
		set   bool
	}{
		{"at", a.At != nil},
		{"to", a.To != nil},
		{"button", a.Button != ""},
		{"text", a.Text != ""},
		{"keys", a.Keys != ""},
		{"direction", a.Direction != ""},
		{"clicks", a.Clicks != 0},
	}
	for _, g := range given {
		if g.set && !slices.Contains(rule.fields, g.field) {
			return &port.InvalidError{Field: g.field, Reason: fmt.Sprintf("is not for %s", a.Action)}
		}
	}

	if rule.check == nil {
		return nil
	}

	return rule.check(a)
}

// actionRule is what one action takes, and what its values must be.
type actionRule struct {
	fields []string
	check  func(a computerArgs) error
}

var actionRules = map[computerAction]actionRule{
	actionScreenshot: {},
	actionClick: {[]string{"at", "button"}, func(a computerArgs) error {
		if a.Button != "" && buttonMask(a.Button) == 0 {
			return &port.InvalidError{Field: "button", Reason: "must be left, middle or right"}
		}

		return needPoint("at", a.At)
	}},
	actionDoubleClick: {[]string{"at"}, func(a computerArgs) error { return needPoint("at", a.At) }},
	actionType:        {[]string{"text"}, func(a computerArgs) error { return port.TextInput{Text: a.Text}.Validate() }},
	actionKey: {[]string{"keys"}, func(a computerArgs) error {
		_, err := chord(a.Keys)

		return err
	}},
	actionScroll: {[]string{"at", "direction", "clicks"}, func(a computerArgs) error {
		if wheelMask(a.Direction) == 0 {
			return &port.InvalidError{Field: "direction", Reason: "must be up, down, left or right"}
		}

		if a.Clicks < 0 || a.Clicks > maxScrollClicks {
			return &port.InvalidError{Field: "clicks", Reason: fmt.Sprintf("must be 1 to %d", maxScrollClicks)}
		}

		return needPoint("at", a.At)
	}},
	actionDrag: {[]string{"at", "to"}, func(a computerArgs) error {
		return errors.Join(needPoint("at", a.At), needPoint("to", a.To))
	}},
}

func needPoint(field string, p *screenPoint) error {
	if p == nil || p.X < 0 || p.Y < 0 {
		return &port.InvalidError{Field: field, Reason: "must be a point with x and y of 0 or more"}
	}

	return nil
}

var computerTool = typedTool[computerArgs]{
	Name: port.ComputerToolName,
	Description: "See and use the computer's screen: take a screenshot, click, double click, type text, press keys, " +
		"scroll and drag. Points are in the pixels of the last screenshot. Look before you act: an action after a " +
		"person used the screen returns a fresh screenshot instead of acting.",
	Effect:    port.EffectWrite,
	Untrusted: true,
	run: func(ctx context.Context, env *taskEnv, a computerArgs) (toolResult, error) {
		return env.useScreen(ctx, a)
	},
}

// view is what the agent last saw of the screen: the scale from desktop
// pixels to the screenshot's, and the count of people's leases that had
// ended by then.
type view struct {
	looked bool
	scaleX float64
	scaleY float64
	seen   uint64
}

// toDesktop maps p from the last screenshot's pixels to the desktop's.
func (v view) toDesktop(p screenPoint) image.Point {
	return image.Pt(int(math.Round(float64(p.X)*v.scaleX)), int(math.Round(float64(p.Y)*v.scaleY)))
}

// useScreen runs a; an action that needs the screen waits while a person
// holds it. An action that would act on a screen the agent has not seen
// since a person used it takes a fresh screenshot instead.
func (env *taskEnv) useScreen(ctx context.Context, a computerArgs) (toolResult, error) {
	for {
		m, r, err := env.computer(ctx)
		if err != nil {
			return toolResult{}, err
		}

		if a.Action == actionScreenshot {
			return env.screenshot(ctx, m, r)
		}

		if !env.view.looked || m.humanChanges.Load() != env.view.seen {
			return env.lookAgain(ctx, m, r)
		}

		acted, err := env.act(ctx, m, r, a)
		if err != nil {
			return toolResult{}, err
		}

		if !acted {
			continue
		}

		if env.caps.Computer == port.ComputerToolset {
			return textResult("done"), nil
		}

		return env.screenshot(ctx, m, r)
	}
}

// lookAgain answers an action on a screen the agent has not seen as it is
// with a fresh screenshot, and does nothing else.
func (env *taskEnv) lookAgain(ctx context.Context, m *machine, r *running) (toolResult, error) {
	shot, err := env.screenshot(ctx, m, r)
	if err != nil {
		return toolResult{}, err
	}

	note := "Nothing was done: you have not seen the screen since a person used it, or at all. Here it is now; act on it."

	return toolResult{parts: append([]port.Part{port.TextPart{Text: note}}, shot.parts...), bytes: shot.bytes + int64(len(note))}, nil
}

// act sends a's inputs under the agent's lease. It reports false when it
// did not act and the caller goes again: the computer left Ready, or the
// screen was held and has been freed.
func (env *taskEnv) act(ctx context.Context, m *machine, r *running, a computerArgs) (bool, error) {
	err := m.agentInput(ctx, r, env.r.bot, env.inputs(a)...)

	var held *screenHeld

	switch {
	case errors.Is(err, errNotReady):
		return false, nil
	case errors.As(err, &held):
		// Whoever held the screen may have changed it.
		env.view.looked = false

		return false, env.waitScreen(ctx, held.freed)
	default:
		return err == nil, err
	}
}

// waitScreen waits in Waiting until the lease another holder has ends.
func (env *taskEnv) waitScreen(ctx context.Context, freed <-chan struct{}) error {
	if err := env.r.move(ctx, port.TaskStatus{State: port.TaskWaiting}, botStream(env.r.bot)); err != nil {
		return err
	}

	select {
	case <-freed:
	case <-ctx.Done():
		return context.Cause(ctx)
	}

	return env.r.move(ctx, port.TaskStatus{State: port.TaskWorking}, botStream(env.r.bot))
}

// inputs turns a, which Validate accepted, into screen inputs on the
// desktop.
func (env *taskEnv) inputs(a computerArgs) []port.ScreenInput {
	switch a.Action {
	case actionClick, actionDoubleClick:
		at := env.view.toDesktop(*a.At)
		mask := buttonMask(a.Button)
		if a.Button == "" {
			mask = buttonMask("left")
		}

		click := []port.ScreenInput{pointer(0, at), pointer(mask, at), pointer(0, at)}
		if a.Action == actionDoubleClick {
			click = append(click, pointer(mask, at), pointer(0, at))
		}

		return click
	case actionType:
		return []port.ScreenInput{port.TextInput{Text: a.Text}}
	case actionKey:
		keys, _ := chord(a.Keys)

		return pressChord(keys)
	case actionScroll:
		return scroll(env.view.toDesktop(*a.At), wheelMask(a.Direction), max(a.Clicks, 1))
	default:
		from, to := env.view.toDesktop(*a.At), env.view.toDesktop(*a.To)

		return []port.ScreenInput{pointer(0, from), pointer(1, from), pointer(1, to), pointer(0, to)}
	}
}

func pointer(buttons uint8, at image.Point) port.ScreenInput {
	return port.PointerInput{Buttons: buttons, X: min(max(at.X, 0), math.MaxUint16), Y: min(max(at.Y, 0), math.MaxUint16)}
}

func scroll(at image.Point, wheel uint8, clicks int) []port.ScreenInput {
	inputs := []port.ScreenInput{pointer(0, at)}
	for range clicks {
		inputs = append(inputs, pointer(wheel, at), pointer(0, at))
	}

	return inputs
}

// buttonMask is the RFB button mask of a button name, 0 for none.
func buttonMask(name string) uint8 {
	switch name {
	case "left":
		return 1
	case "middle":
		return 2
	case "right":
		return 4
	default:
		return 0
	}
}

// wheelMask is the RFB button of a wheel direction: buttons 4 to 7.
func wheelMask(direction string) uint8 {
	switch direction {
	case "up":
		return 1 << 3
	case "down":
		return 1 << 4
	case "left":
		return 1 << 5
	case "right":
		return 1 << 6
	default:
		return 0
	}
}

// namedKeys are the X11 keysyms (keysymdef.h) of the keys a chord names
// beyond single characters.
var namedKeys = map[string]uint32{
	"ctrl": 0xffe3, "control": 0xffe3, "shift": 0xffe1, "alt": 0xffe9, "super": 0xffeb, "meta": 0xffeb,
	"return": keysymReturn, "enter": keysymReturn, "tab": keysymTab, "escape": 0xff1b, "esc": 0xff1b,
	"backspace": 0xff08, "delete": 0xffff, "insert": 0xff63, "home": 0xff50, "end": 0xff57,
	"pageup": 0xff55, "pagedown": 0xff56, "left": 0xff51, "up": 0xff52, "right": 0xff53, "down": 0xff54,
	"space": 0x20, "f1": 0xffbe, "f2": 0xffbf, "f3": 0xffc0, "f4": 0xffc1, "f5": 0xffc2, "f6": 0xffc3,
	"f7": 0xffc4, "f8": 0xffc5, "f9": 0xffc6, "f10": 0xffc7, "f11": 0xffc8, "f12": 0xffc9,
}

// chord parses keys, names or single characters joined by +, such as
// ctrl+shift+t, into keysyms in the order they are pressed.
func chord(keys string) ([]uint32, error) {
	var syms []uint32

	for name := range strings.SplitSeq(keys, "+") {
		if sym, ok := namedKeys[strings.ToLower(name)]; ok {
			syms = append(syms, sym)

			continue
		}

		if r, size := utf8.DecodeRuneInString(name); size == len(name) && r != utf8.RuneError && r > ' ' {
			syms = append(syms, textKeysym(r))

			continue
		}

		return nil, &port.InvalidError{Field: "keys", Reason: fmt.Sprintf("%q names no key; use a character or a key such as Return, Escape or ctrl", name)}
	}

	return syms, nil
}

// pressChord presses keys in order and releases them the other way round.
func pressChord(keys []uint32) []port.ScreenInput {
	inputs := make([]port.ScreenInput, 0, 2*len(keys))
	for _, k := range keys {
		inputs = append(inputs, port.KeyInput{Keysym: k, Down: true})
	}

	for _, k := range slices.Backward(keys) {
		inputs = append(inputs, port.KeyInput{Keysym: k, Down: false})
	}

	return inputs
}

// screenshot waits for the screen to settle, scales it to what the model
// reads, and stores it as a PNG blob. It remembers the scale, so the points
// of the next action map back to the desktop.
func (env *taskEnv) screenshot(ctx context.Context, m *machine, r *running) (toolResult, error) {
	seen := m.humanChanges.Load()

	screen, err := r.screenFor(ctx)
	if err != nil {
		return toolResult{}, err
	}

	img, err := settle(ctx, screen)
	if err != nil {
		return toolResult{}, err
	}

	scaled := fit(img, env.caps.Screenshot)

	var buf bytes.Buffer
	if err := png.Encode(&buf, scaled); err != nil {
		return toolResult{}, fmt.Errorf("encode the screenshot: %w", err)
	}

	ref, err := env.r.a.repo.PutBlob(ctx, buf.Bytes())
	if err != nil {
		return toolResult{}, fmt.Errorf("store the screenshot: %w", err)
	}

	src, dst := img.Rect.Size(), scaled.Rect.Size()
	env.view = view{
		looked: true,
		scaleX: float64(src.X) / float64(dst.X),
		scaleY: float64(src.Y) / float64(dst.Y),
		seen:   seen,
	}
	m.used()

	return toolResult{parts: []port.Part{port.ImagePart{PNG: ref}}, bytes: int64(buf.Len())}, nil
}

// settle returns the screen once it rests after the last action, by the
// settle rule.
func settle(ctx context.Context, screen port.Screen) (*image.RGBA, error) {
	img, err := screen.Settle(ctx, settleQuiet, settleLimit)
	if err != nil {
		return nil, fmt.Errorf("the screen did not answer: %w: %w", port.ErrUnavailable, err)
	}

	return img, nil
}

// fit scales img down, keeping its shape, to the largest size within limit,
// averaging the pixels each new pixel covers. A zero bound does not limit.
func fit(img *image.RGBA, limit port.ScreenshotLimit) *image.RGBA {
	size := img.Rect.Size()
	f := 1.0

	if long := max(size.X, size.Y); limit.LongEdge > 0 && long > limit.LongEdge {
		f = float64(limit.LongEdge) / float64(long)
	}

	if area := float64(size.X) * float64(size.Y) * f * f; limit.Pixels > 0 && area > float64(limit.Pixels) {
		f = math.Sqrt(float64(limit.Pixels) / (float64(size.X) * float64(size.Y)))
	}

	w, h := max(1, int(float64(size.X)*f)), max(1, int(float64(size.Y)*f))
	if w == size.X && h == size.Y {
		return img
	}

	out := image.NewRGBA(image.Rect(0, 0, w, h))

	for y := range h {
		y0, y1 := y*size.Y/h, max((y+1)*size.Y/h, y*size.Y/h+1)
		for x := range w {
			x0, x1 := x*size.X/w, max((x+1)*size.X/w, x*size.X/w+1)
			average(out, img, image.Pt(x, y), image.Rect(x0, y0, x1, y1).Add(img.Rect.Min))
		}
	}

	return out
}

// average sets dst's pixel at p to the mean of src's pixels in r.
func average(dst, src *image.RGBA, p image.Point, r image.Rectangle) {
	var sum [4]int

	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			o := src.PixOffset(x, y)
			for i := range sum {
				sum[i] += int(src.Pix[o+i])
			}
		}
	}

	n := r.Dx() * r.Dy()
	o := dst.PixOffset(p.X, p.Y)

	for i, s := range sum {
		v := s / n
		if v < 0 || v > math.MaxUint8 {
			v = math.MaxUint8
		}

		dst.Pix[o+i] = uint8(v)
	}
}
