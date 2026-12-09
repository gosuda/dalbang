package app

import (
	"cmp"
	"context"
	"fmt"
	"image"
	"slices"
	"strings"

	"gosuda.org/dalbang/internal/port"
)

// A computer call that asks first shows on its card what it does, action by
// action, and runs on a person's allow only on the screen it was planned on
// (Invariant 3).

// computerTarget says on a card what a computer call does, action by
// action, with each point in the pixels of the screenshot the call was
// planned on and typed text with vault values masked.
func computerTarget(ctx context.Context, env *taskEnv, a port.ComputerArgs) (string, error) {
	lines := make([]string, len(a.Actions))
	for i, act := range a.Actions {
		lines[i] = actionText(act)
	}

	text := strings.Join(lines, "\n")

	s, err := env.scrubber(ctx)
	if err != nil {
		return "", err
	}

	masked, _ := s.scrub([]byte(text), len(text))

	return string(masked), nil
}

// actionText says what act does, in words for a person.
func actionText(act port.ComputerAction) string {
	at := func(p *port.ScreenPoint) string {
		if p == nil {
			return "where the pointer is"
		}

		return fmt.Sprintf("at (%d, %d)", p.X, p.Y)
	}
	holding := func(keys []string) string {
		if len(keys) == 0 {
			return ""
		}

		return " holding " + strings.Join(keys, "+")
	}

	switch act := act.(type) {
	case port.ClickAction:
		return fmt.Sprintf("%s click %s, %d times%s", cmp.Or(string(act.Button), "left"), at(act.At), max(act.Count, 1), holding(act.Hold))
	case port.MoveAction:
		return "move the pointer " + at(act.At) + holding(act.Hold)
	case port.DragAction:
		points := make([]string, len(act.Path))
		for i, p := range act.Path {
			points[i] = fmt.Sprintf("(%d, %d)", p.X, p.Y)
		}

		return "drag through " + strings.Join(points, ", ") + holding(act.Hold)
	case port.ScrollAction:
		return fmt.Sprintf("scroll %d down and %d right %s%s", act.Down, act.Right, at(act.At), holding(act.Hold))
	case port.TypeAction:
		return fmt.Sprintf("type %q", act.Text)
	case port.KeyAction:
		return fmt.Sprintf("press %s, %d times", strings.Join(act.Keys, "+"), max(act.Repeat, 1))
	case port.WaitAction:
		return fmt.Sprintf("wait %d s", act.Seconds)
	default:
		return "take a screenshot"
	}
}

// screenMoved settles the screen and reports whether it changed, where a's
// actions act, from env.view.frame, the screenshot a was planned on. When it
// did, the result answers a with a fresh screenshot and nothing runs.
func (env *taskEnv) screenMoved(ctx context.Context, a port.ComputerArgs) (toolResult, bool, error) {
	planned := env.view.frame

	m, r, err := env.computer(ctx)
	if err != nil || planned == nil {
		return toolResult{}, false, err
	}

	screen, err := r.screenFor(ctx)
	if err != nil {
		return toolResult{}, false, err
	}

	img, err := settle(ctx, screen)
	if err != nil || !changedWhere(planned, fit(img, env.caps.Screenshot), actionPoints(a)) {
		return toolResult{}, false, err
	}

	shot, err := env.screenshot(ctx, m, r)
	if err != nil {
		return toolResult{}, true, err
	}

	note := "Nothing was done: while the owner decided, the screen changed where this call acts. Here it is now; plan again."

	return toolResult{parts: append([]port.Part{port.TextPart{Text: note}}, shot.parts...), bytes: shot.bytes + int64(len(note))}, true, nil
}

// actionPoints returns the points a's actions name, in screenshot pixels.
func actionPoints(a port.ComputerArgs) []port.ScreenPoint {
	var points []port.ScreenPoint

	for _, act := range a.Actions {
		switch act := act.(type) {
		case port.ClickAction:
			points = append(points, ptrPoint(act.At)...)
		case port.MoveAction:
			points = append(points, ptrPoint(act.At)...)
		case port.ScrollAction:
			points = append(points, ptrPoint(act.At)...)
		case port.DragAction:
			points = append(points, act.Path...)
		}
	}

	return points
}

func ptrPoint(p *port.ScreenPoint) []port.ScreenPoint {
	if p == nil {
		return nil
	}

	return []port.ScreenPoint{*p}
}

const (
	// pointReach is how far around a point, in screenshot pixels, the
	// screen must not have changed for a late call to act there: the size
	// of a button.
	pointReach = 24
	// changedShare is the share of pixels around a point that must differ
	// for it to count as changed, so a blinking caret there does not.
	changedShare = 0.02
	// frameBudget is how many pixels may differ anywhere on the screen: a
	// clock's digits or a caret, never a sentence or a dialog, whose text
	// can change what a button under an unchanged point does.
	frameBudget = 400
	// pixelTolerance is how far a channel may move and the pixel still
	// count as the same, as scaling noise moves it.
	pixelTolerance = 24
)

// changedWhere reports whether now differs from planned by more than
// frameBudget pixels anywhere, or by more than changedShare around any of
// points. A screen of another size has changed.
func changedWhere(planned, now *image.RGBA, points []port.ScreenPoint) bool {
	if planned.Rect != now.Rect || differing(planned, now, planned.Rect) > frameBudget {
		return true
	}

	return slices.ContainsFunc(points, func(p port.ScreenPoint) bool {
		at := image.Pt(int(p.X), int(p.Y))
		around := image.Rectangle{Min: at.Sub(image.Pt(pointReach, pointReach)), Max: at.Add(image.Pt(pointReach+1, pointReach+1))}.Intersect(planned.Rect)

		return float64(differing(planned, now, around)) > changedShare*float64(around.Dx()*around.Dy())
	})
}

// differing counts the pixels of r that differ between a and b.
func differing(a, b *image.RGBA, r image.Rectangle) int {
	n := 0

	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			pa, pb := a.Pix[a.PixOffset(x, y):][:4], b.Pix[b.PixOffset(x, y):][:4]
			if slices.ContainsFunc([]int{0, 1, 2}, func(i int) bool { return max(pa[i], pb[i])-min(pa[i], pb[i]) > pixelTolerance }) {
				n++
			}
		}
	}

	return n
}
