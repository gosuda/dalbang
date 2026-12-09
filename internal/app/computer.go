package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

const (
	// The settle rule of a screenshot: it waits for the screen to rest for
	// settleQuiet after the last action, at most settleLimit.
	settleQuiet = 300 * time.Millisecond
	settleLimit = 3 * time.Second
	// defaultWait is the pause of a wait action that names none.
	defaultWait = time.Second
)

// errPersonUsed refuses input to a screen a person changed after the agent
// last looked (see agentInput).
var errPersonUsed = errors.New("a person used the screen")

var computerTool = typedTool[port.ComputerArgs]{
	Name: port.ComputerToolName,
	Description: "See and use the computer's screen: click, move the pointer, drag, press keys, type text, scroll " +
		"and wait, as a list of actions run in order. Every call answers with a screenshot taken after its last " +
		"action; a call stops at the first action that fails and says which. Points are in the pixels of the last " +
		"screenshot. Look before you act: a call after a person used the screen, or after the computer restarted, " +
		"returns a fresh screenshot instead of acting.",
	Effect:    port.EffectExternal,
	Untrusted: true,
	runGranted: func(ctx context.Context, env *taskEnv, a port.ComputerArgs, g granted) (toolResult, error) {
		return env.useComputer(ctx, a, g.grant.ByPerson())
	},
	describe: func(a port.ComputerArgs) (string, string) { return "Use the computer", computerActions(a) },
	// Input can drive the browser or a terminal to open a connection, and
	// type out what the screen showed; a call that only looks cannot.
	effect: func(a port.ComputerArgs) port.EffectClass {
		for _, act := range a.Actions {
			switch act.(type) {
			case port.ScreenshotAction, port.WaitAction:
			default:
				return port.EffectExternal
			}
		}

		return port.EffectRead
	},
}

// view is what the agent last saw of the screen: the Ready computer it
// looked at, nil when it must look again, the screenshot itself, the scale
// from desktop pixels to the screenshot's, the count of people's leases that
// had ended by then, and where the agent left the pointer, in desktop pixels.
// A reset, a recovery or a wake makes a new Ready computer, whose screen the
// agent has not seen.
type view struct {
	frame   *image.RGBA
	run     *running
	scaleX  float64
	scaleY  float64
	seen    uint64
	pointer image.Point
	pointed bool
}

// toDesktop maps p from the last screenshot's pixels to the desktop's.
func (v view) toDesktop(p port.ScreenPoint) image.Point {
	return image.Pt(int(math.Round(float64(p.X)*v.scaleX)), int(math.Round(float64(p.Y)*v.scaleY)))
}

// screenStep is one action resolved into what the screen gets: inputs, or a pause.
type screenStep struct {
	name   string
	inputs []port.ScreenInput
	pause  time.Duration
	// pointer is where the step leaves the pointer, when it moves it.
	pointer *image.Point
}

// useComputer runs a's actions in order and answers with a screenshot taken
// once the screen settles after the last. Actions on a screen the agent has
// not seen since a person used it, or on a computer it has not looked at, are
// not run: a fresh screenshot answers instead. Nothing runs before every
// action has resolved, so a call fails whole on an action the desktop cannot
// perform.
//
// A call a person allowed on a card waited while the screen went on
// changing, so it runs only if the screen still shows, where the call acts,
// what the screenshot it was planned on showed; otherwise a fresh
// screenshot answers, for the model to plan again (Invariant 3).
func (env *taskEnv) useComputer(ctx context.Context, a port.ComputerArgs, allowedLate bool) (toolResult, error) {
	if allowedLate && acts(a) {
		if res, changed, err := env.screenMoved(ctx, a); changed || err != nil {
			return res, err
		}
	}

	for {
		res, again, err := env.tryComputer(ctx, a)
		if !again {
			return res, err
		}
	}
}

// tryComputer runs a once. It reports again when a stopped before its first
// action changed anything, so the call starts over: on a screen it must look
// at first, or once the computer is Ready again.
func (env *taskEnv) tryComputer(ctx context.Context, a port.ComputerArgs) (toolResult, bool, error) {
	m, r, err := env.shownComputer(ctx)
	if err != nil {
		return toolResult{}, false, err
	}

	if acts(a) && !env.seesScreen(m, r) {
		res, err := env.lookAgain(ctx, m, r)

		return res, false, err
	}

	steps, err := env.plan(a)
	if err != nil {
		return toolResult{}, false, err
	}

	ran, cause := env.perform(ctx, m, r, steps)
	if cause == nil {
		res, err := env.screenshot(ctx, m, r)

		return res, false, err
	}

	if err := env.yieldScreen(ctx, cause); err != nil {
		return toolResult{}, false, err
	}

	if ran == 0 && interrupted(cause) {
		return toolResult{}, true, nil
	}

	res, err := env.stopped(ctx, steps, ran, cause)

	return res, false, err
}

// shownComputer returns the computer for a computer call, which neither
// shows nor acts while a fill holds the screen.
func (env *taskEnv) shownComputer(ctx context.Context) (*machine, *running, error) {
	m, r, err := env.computer(ctx)
	if err != nil {
		return nil, nil, err
	}

	return m, r, env.screenHeld(ctx, m, r)
}

// seesScreen reports whether the agent has seen the screen of r, m's Ready
// computer, since a person last used it.
func (env *taskEnv) seesScreen(m *machine, r *running) bool {
	return env.view.run == r && m.humanChanges.Load() == env.view.seen
}

// interrupted reports whether cause stopped a call from outside it, so the
// call may start over if it changed nothing yet.
func interrupted(cause error) bool {
	return errors.Is(cause, errNotReady) || errors.Is(cause, errPersonUsed) || errors.As(cause, new(*screenHeld))
}

// yieldScreen follows a call stopped by cause: it fails with the cause of
// ctx when ctx ended, and waits while a person holds the screen, which they
// may have changed.
func (env *taskEnv) yieldScreen(ctx context.Context, cause error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	held, ok := errors.AsType[*screenHeld](cause)
	if !ok {
		return nil
	}

	env.view.run = nil

	return env.waitScreen(ctx, held.freed)
}

// acts reports whether a holds an action that changes the screen.
func acts(a port.ComputerArgs) bool {
	return slices.ContainsFunc(a.Actions, func(act port.ComputerAction) bool {
		switch act.(type) {
		case port.ScreenshotAction, port.WaitAction:
			return false
		default:
			return true
		}
	})
}

// perform runs steps in order and returns how many ran. It stops at the
// first that fails, which a step that sends input does when a person used
// the screen since the agent last looked; a look or a pause changes nothing
// a person did, so it runs. After a step that sends input, the next waits
// for the screen to settle, as a person waits to see a click land: the
// desktop takes input as it comes, so keys typed right after a click reach
// whatever had the focus before the click.
func (env *taskEnv) perform(ctx context.Context, m *machine, r *running, steps []screenStep) (int, error) {
	for i, s := range steps {
		if i > 0 && len(steps[i-1].inputs) > 0 {
			if err := settleAfter(ctx, r); err != nil {
				return i, err
			}
		}

		if err := env.runStep(ctx, m, s); err != nil {
			return i, err
		}
	}

	return len(steps), nil
}

// settleAfter waits for r's screen to settle after the last input.
func settleAfter(ctx context.Context, r *running) error {
	screen, err := r.screenFor(ctx)
	if err != nil {
		return err
	}

	_, err = settle(ctx, screen)

	return err
}

func (env *taskEnv) runStep(ctx context.Context, m *machine, s screenStep) error {
	if s.pause > 0 {
		return pause(ctx, s.pause)
	}

	if len(s.inputs) > 0 {
		if err := m.agentInput(ctx, env.r.bot, env.view, s.inputs...); err != nil {
			return err
		}
	}

	if s.pointer != nil {
		env.view.pointer, env.view.pointed = *s.pointer, true
	}

	return nil
}

func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// stopped answers a call that stopped at steps[ran], which failed with
// cause: the screen as it is now, after a note of which actions ran.
func (env *taskEnv) stopped(ctx context.Context, steps []screenStep, ran int, cause error) (toolResult, error) {
	var reason string

	switch {
	case errors.Is(cause, errNotReady):
		reason = "the computer stopped being ready"
	case errors.As(cause, new(*screenHeld)):
		reason = "a person took the screen"
	default:
		reason = cause.Error()
	}

	note := fmt.Sprintf("Action %d (%s) failed: %s. ", ran+1, steps[ran].name, reason)
	if ran == 0 {
		note += "No action ran."
	} else {
		note += fmt.Sprintf("Actions 1 to %d ran; none after it did. The screenshot shows the screen now.", ran)
	}

	m, r, err := env.computer(ctx)
	if err != nil {
		return toolResult{}, fmt.Errorf("%s %w", note, err)
	}

	shot, err := env.screenshot(ctx, m, r)
	if err != nil {
		return toolResult{}, fmt.Errorf("%s %w", note, err)
	}

	return toolResult{
		parts:  append([]port.Part{port.TextPart{Text: note}}, shot.parts...),
		bytes:  shot.bytes + int64(len(note)),
		failed: true,
	}, nil
}

// needsScreen reports whether the result of call must hold a screenshot:
// the model's built-in computer tool takes nothing else as an answer
// (port.ComputerActions), so a call that failed or never ran is answered
// with the screen too.
func (r *runner) needsScreen(call port.ToolCall) bool {
	return call.Name == port.ComputerToolName && r.env != nil && r.env.screenAnswers
}

// screenForUnanswered returns the screen for the calls a task that ends
// leaves without results, when one of them needs it.
func (r *runner) screenForUnanswered(ctx context.Context) []port.Part {
	var transcript []port.Message

	err := r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		transcript, err = tx.Transcript(ctx, r.bot)

		return err
	})
	if err != nil || !slices.ContainsFunc(unanswered(transcript), r.needsScreen) {
		return nil
	}

	return r.screenNow(ctx)
}

// withScreen adds the screen as it is now to res, the result of call, when
// call needs one and res holds no image.
func (r *runner) withScreen(ctx context.Context, call port.ToolCall, res port.ToolResultPart) port.ToolResultPart {
	isImage := func(p port.Part) bool { _, ok := p.(port.ImagePart); return ok }
	if !r.needsScreen(call) || slices.ContainsFunc(res.Parts, isImage) {
		return res
	}

	return showScreen(res, r.screenNow(ctx))
}

// showScreen adds screen to res. The screen shows pages, mail and files, so
// a result that holds it carries outside content (Invariant 5), whatever
// the call's own result was.
func showScreen(res port.ToolResultPart, screen []port.Part) port.ToolResultPart {
	if len(screen) == 0 {
		return res
	}

	res.Parts = append(slices.Clone(res.Parts), screen...)
	res.Untrusted = true

	return res
}

// screenNow returns a screenshot of a Ready computer, and nothing for one
// that is not Ready, which it does not wake: the model adapter answers a
// result without an image as port.ComputerActions says.
func (r *runner) screenNow(ctx context.Context) []port.Part {
	m := r.a.computers.machine(r.env.owner)

	m.mu.Lock()
	run := m.run
	m.mu.Unlock()

	if run == nil {
		return nil
	}

	shot, err := r.env.screenshot(ctx, m, run)
	if err != nil {
		slog.WarnContext(ctx, "no screenshot answers a computer call that did not run", "bot", r.bot, "err", err)

		return nil
	}

	return shot.parts
}

// lookAgain answers an action on a screen the agent has not seen as it is
// with a fresh screenshot, and does nothing else.
func (env *taskEnv) lookAgain(ctx context.Context, m *machine, r *running) (toolResult, error) {
	shot, err := env.screenshot(ctx, m, r)
	if err != nil {
		return toolResult{}, err
	}

	note := "Nothing was done: you have not seen the screen since a person used it or the computer restarted, or at all. " +
		"Here it is now; act on it."

	return toolResult{parts: append([]port.Part{port.TextPart{Text: note}}, shot.parts...), bytes: shot.bytes + int64(len(note))}, nil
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

// plan resolves a's actions, which Validate accepted, into steps on the
// desktop, following the pointer from action to action. It fails with an
// *InvalidError on a key the desktop has no keysym for, or an action that
// needs the pointer before the agent has placed it.
func (env *taskEnv) plan(a port.ComputerArgs) ([]screenStep, error) {
	pl := planner{view: env.view}
	steps := make([]screenStep, len(a.Actions))

	for i, act := range a.Actions {
		s, err := pl.step(act)

		if invalid, ok := errors.AsType[*port.InvalidError](err); ok {
			return nil, &port.InvalidError{Field: fmt.Sprintf("actions[%d].%s", i, invalid.Field), Reason: invalid.Reason}
		}

		if err != nil {
			return nil, err
		}

		steps[i] = s
	}

	return steps, nil
}

// planner follows the pointer through the actions it resolves.
type planner struct {
	view view
}

func (pl *planner) step(act port.ComputerAction) (screenStep, error) {
	switch act := act.(type) {
	case port.ScreenshotAction:
		return screenStep{name: "screenshot"}, nil
	case port.WaitAction:
		return screenStep{name: "wait", pause: max(time.Duration(act.Seconds)*time.Second, defaultWait)}, nil
	case port.TypeAction:
		return screenStep{name: "type", inputs: []port.ScreenInput{port.TextInput(act)}}, nil
	case port.KeyAction:
		keys, err := chord("keys", act.Keys)
		if err != nil {
			return screenStep{}, err
		}

		var inputs []port.ScreenInput
		for range max(act.Repeat, 1) {
			inputs = append(inputs, pressChord(keys)...)
		}

		return screenStep{name: "key", inputs: inputs}, nil
	default:
		return pl.pointerAction(act)
	}
}

// pointerAction resolves an action that uses the pointer.
func (pl *planner) pointerAction(act port.ComputerAction) (screenStep, error) {
	switch act := act.(type) {
	case port.ClickAction:
		return pl.click(act)
	case port.MoveAction:
		return pl.pointerStep("move", act.At, act.Hold, func(at image.Point) []port.ScreenInput {
			return []port.ScreenInput{pointer(0, at)}
		})
	case port.DragAction:
		return pl.drag(act)
	case port.ScrollAction:
		return pl.pointerStep("scroll", act.At, act.Hold, func(at image.Point) []port.ScreenInput {
			return scroll(at, act.Right, act.Down)
		})
	default:
		return screenStep{}, fmt.Errorf("the computer tool has no action %T", act)
	}
}

func (pl *planner) click(c port.ClickAction) (screenStep, error) {
	mask := buttonMask(c.Button)

	return pl.pointerStep("click", c.At, c.Hold, func(at image.Point) []port.ScreenInput {
		inputs := []port.ScreenInput{pointer(0, at)}
		for range max(c.Count, 1) {
			inputs = append(inputs, pointer(mask, at), pointer(0, at))
		}

		return inputs
	})
}

func (pl *planner) drag(d port.DragAction) (screenStep, error) {
	path := make([]image.Point, len(d.Path))
	for i, p := range d.Path {
		path[i] = pl.view.toDesktop(p)
	}

	start := &port.ScreenPoint{X: d.Path[0].X, Y: d.Path[0].Y}

	return pl.pointerStep("drag", start, d.Hold, func(image.Point) []port.ScreenInput {
		inputs := []port.ScreenInput{pointer(0, path[0])}
		for _, p := range path {
			inputs = append(inputs, pointer(1, p))
		}

		end := path[len(path)-1]
		pl.view.pointer = end

		return append(inputs, pointer(0, end))
	})
}

// pointerStep resolves an action at at, or where the pointer is when at is
// nil, into the inputs of act with the keys of hold held around them.
func (pl *planner) pointerStep(name string, at *port.ScreenPoint, hold []string, act func(image.Point) []port.ScreenInput) (screenStep, error) {
	held, err := chord("hold", hold)
	if err != nil {
		return screenStep{}, err
	}

	var p image.Point

	switch {
	case at != nil:
		p = pl.view.toDesktop(*at)
	case pl.view.pointed:
		p = pl.view.pointer
	default:
		return screenStep{}, &port.InvalidError{Field: "at", Reason: "is needed: the pointer has not been placed since you last saw the screen"}
	}

	pl.view.pointer, pl.view.pointed = p, true

	inputs := make([]port.ScreenInput, 0, len(held))
	for _, k := range held {
		inputs = append(inputs, port.KeyInput{Keysym: k, Down: true})
	}

	inputs = append(inputs, act(p)...)

	for _, k := range slices.Backward(held) {
		inputs = append(inputs, port.KeyInput{Keysym: k, Down: false})
	}

	end := pl.view.pointer

	return screenStep{name: name, inputs: inputs, pointer: &end}, nil
}

func pointer(buttons uint8, at image.Point) port.ScreenInput {
	return port.PointerInput{Buttons: buttons, X: min(max(at.X, 0), math.MaxUint16), Y: min(max(at.Y, 0), math.MaxUint16)}
}

// scroll turns the wheel at at by right clicks to the right and down clicks
// down, RFB buttons 4 to 7.
func scroll(at image.Point, right, down int64) []port.ScreenInput {
	inputs := []port.ScreenInput{pointer(0, at)}

	turn := func(clicks int64, forward, back uint8) {
		wheel := forward
		if clicks < 0 {
			wheel = back
		}

		for range max(clicks, -clicks) {
			inputs = append(inputs, pointer(wheel, at), pointer(0, at))
		}
	}

	turn(down, 1<<4, 1<<3)
	turn(right, 1<<6, 1<<5)

	return inputs
}

// buttonMask is the RFB button mask of a button, the left one when empty.
func buttonMask(b port.MouseButton) uint8 {
	switch b {
	case port.ButtonMiddle:
		return 2
	case port.ButtonRight:
		return 4
	default:
		return 1
	}
}

// namedKeys are the X11 keysyms (keysymdef.h) of the keys a chord names
// beyond single characters, by their names in lower case without
// underscores. The names cover those the providers' built-in computer tools
// use, such as Page_Down and ARROWLEFT.
var namedKeys = map[string]uint32{
	"ctrl": 0xffe3, "control": 0xffe3, "shift": 0xffe1, "alt": 0xffe9, "option": 0xffe9,
	"super": 0xffeb, "meta": 0xffeb, "cmd": 0xffeb, "win": 0xffeb,
	"return": keysymReturn, "enter": keysymReturn, "tab": keysymTab, "escape": 0xff1b, "esc": 0xff1b,
	"backspace": 0xff08, "delete": 0xffff, "insert": 0xff63, "home": 0xff50, "end": 0xff57, "capslock": 0xffe5,
	"pageup": 0xff55, "pagedown": 0xff56, "left": 0xff51, "up": 0xff52, "right": 0xff53, "down": 0xff54,
	"arrowleft": 0xff51, "arrowup": 0xff52, "arrowright": 0xff53, "arrowdown": 0xff54,
	"space": 0x20, "f1": 0xffbe, "f2": 0xffbf, "f3": 0xffc0, "f4": 0xffc1, "f5": 0xffc2, "f6": 0xffc3,
	"f7": 0xffc4, "f8": 0xffc5, "f9": 0xffc6, "f10": 0xffc7, "f11": 0xffc8, "f12": 0xffc9,
}

// chord resolves key names or single characters into keysyms in the order
// they are pressed. field names the list in an error. A letter pressed with
// other keys is the key's own, lower-case keysym, as ctrl+S is ctrl+s: an
// upper-case keysym would press shift too.
func chord(field string, keys []string) ([]uint32, error) {
	syms := make([]uint32, 0, len(keys))

	for _, name := range keys {
		if sym, ok := namedKeys[strings.ReplaceAll(strings.ToLower(name), "_", "")]; ok {
			syms = append(syms, sym)

			continue
		}

		if r, size := utf8.DecodeRuneInString(name); size == len(name) && r != utf8.RuneError && r > ' ' {
			if len(keys) > 1 {
				r = unicode.ToLower(r)
			}

			syms = append(syms, textKeysym(r))

			continue
		}

		return nil, &port.InvalidError{Field: field, Reason: fmt.Sprintf("%q names no key; use a character or a key such as Return, Escape or ctrl", name)}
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
// of the next action map back to the desktop. While a fill holds the screen
// it takes none: the hold is checked before the capture and again after it,
// so a page a fill wrote into that came to the front during it is caught.
func (env *taskEnv) screenshot(ctx context.Context, m *machine, r *running) (toolResult, error) {
	seen := m.humanChanges.Load()

	if err := env.screenHeld(ctx, m, r); err != nil {
		return toolResult{}, err
	}

	screen, err := r.screenFor(ctx)
	if err != nil {
		return toolResult{}, err
	}

	img, err := settle(ctx, screen)
	if err != nil {
		return toolResult{}, err
	}

	if err := env.screenHeld(ctx, m, r); err != nil {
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
	// A person who used the screen since the agent last looked may have
	// moved the pointer, and another computer has a pointer of its own.
	pointed := env.view.pointed && env.view.seen == seen && env.view.run == r
	env.view = view{
		frame:   scaled,
		run:     r,
		scaleX:  float64(src.X) / float64(dst.X),
		scaleY:  float64(src.Y) / float64(dst.Y),
		seen:    seen,
		pointer: env.view.pointer,
		pointed: pointed,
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
