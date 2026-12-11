package cdp

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"time"

	cdproto "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"

	"gosuda.org/dalbang/internal/port"
)

// joining is a join in progress: the meeting tab and its platform's page.
type joining struct {
	t *tab
	p *meetingPage
}

// join loads address in the tab and takes the page from its pre-join screen into
// the call, then turns captions on.
func (j *joining) join(ctx context.Context, address, name string) error {
	if err := j.t.load(ctx, address); err != nil {
		return err
	}

	first, err := j.firstState(ctx)
	if err != nil {
		return err
	}

	switch first {
	case stateRefused:
		return fmt.Errorf("cdp: the meeting refused the bot before it asked to join: %w", port.ErrMeetingNotAdmitted)
	case statePrejoin:
	default:
		return fmt.Errorf("%w: the page did not show the pre-join screen", ErrMeetingPage)
	}

	if err := j.prepare(ctx, name); err != nil {
		return err
	}

	if err := j.admitted(ctx); err != nil {
		return err
	}

	return j.captionsOn(ctx)
}

// firstState waits, at most settleTimeout, for the page to show a state its
// table knows.
func (j *joining) firstState(ctx context.Context) (pageState, error) {
	var first pageState

	shown, err := j.awaitState(ctx, settleTimeout, func(s pageState) (bool, error) {
		first = s

		return true, nil
	})

	switch {
	case err != nil:
		return stateUnknown, err
	case !shown:
		return stateUnknown, fmt.Errorf("%w: it showed no state its platform's table knows", ErrMeetingPage)
	default:
		return first, nil
	}
}

// admitted waits, at most admitTimeout, for the page to show the call.
func (j *joining) admitted(ctx context.Context) error {
	admitted, err := j.awaitState(ctx, admitTimeout, func(s pageState) (bool, error) {
		switch s {
		case stateInCall:
			return true, nil
		case stateRefused:
			return false, fmt.Errorf("cdp: the meeting refused the bot: %w", port.ErrMeetingNotAdmitted)
		default:
			return false, nil
		}
	})

	switch {
	case err != nil:
		return err
	case !admitted:
		return fmt.Errorf("cdp: the meeting kept the bot waiting for %v: %w", admitTimeout, port.ErrMeetingNotAdmitted)
	default:
		return nil
	}
}

// prepare closes the dialogs, writes the name, turns the camera and the
// microphone off and asks to join.
func (j *joining) prepare(ctx context.Context, name string) error {
	for _, d := range j.p.dismiss {
		if n, err := j.press(ctx, d); err != nil || n > 1 {
			return errors.Join(err, oneControl(n, "the dialog to close"))
		}
	}

	if err := j.writeName(ctx, name); err != nil {
		return err
	}

	if err := j.turnOff(ctx, j.p.camera, "camera"); err != nil {
		return err
	}

	if err := j.turnOff(ctx, j.p.mic, "microphone"); err != nil {
		return err
	}

	n, err := j.press(ctx, j.p.join...)
	if err != nil {
		return err
	}

	return oneControl(n, "the join control")
}

// controlRead is what the name and read steps return: how many elements
// the markers show, and the value of the one when there is one.
type controlRead struct {
	Count int     `json:"count"`
	Value *string `json:"value"`
}

func (j *joining) writeName(ctx context.Context, name string) error {
	var written controlRead
	if err := j.step(ctx, scriptRequest{Op: "name", At: []marker{j.p.name}, Name: name}, &written); err != nil {
		return err
	}

	switch {
	case written.Count != 1:
		return oneControl(written.Count, "the name field")
	case written.Value == nil || *written.Value != name:
		return fmt.Errorf("%w: the name field did not keep the name", ErrMeetingPage)
	default:
		return nil
	}
}

// turnOff clicks dev's control only when it reads on, and checks that it
// reads off after.
func (j *joining) turnOff(ctx context.Context, dev toggle, label string) error {
	on, err := j.isOn(ctx, dev, label)
	if err != nil || !on {
		return err
	}

	n, err := j.press(ctx, dev.at)
	if err != nil {
		return err
	}

	if err := oneControl(n, "the "+label+" control"); err != nil {
		return err
	}

	if on, err = j.isOn(ctx, dev, label); err == nil && on {
		return fmt.Errorf("%w: the %s stayed on", ErrMeetingPage, label)
	}

	return err
}

func (j *joining) isOn(ctx context.Context, dev toggle, label string) (bool, error) {
	var read controlRead
	if err := j.step(ctx, scriptRequest{Op: "read", At: []marker{dev.at}, Attr: dev.attr}, &read); err != nil {
		return false, err
	}

	switch {
	case read.Count != 1:
		return false, oneControl(read.Count, "the "+label+" control")
	case read.Value != nil && slices.Contains(dev.on, *read.Value):
		return true, nil
	case read.Value != nil && slices.Contains(dev.off, *read.Value):
		return false, nil
	default:
		return false, fmt.Errorf("%w: the %s control reads neither on nor off", ErrMeetingPage, label)
	}
}

// captionsOn clicks the platform's controls in turn, each once it shows,
// unless captions are on, and waits until they are.
func (j *joining) captionsOn(ctx context.Context) error {
	v, err := j.probe(ctx)
	if err != nil || v.Captions {
		return err
	}

	for i := range j.p.captionsOn {
		clicked, err := poll(ctx, settleTimeout, func() (bool, error) {
			return j.pressStep(ctx, i)
		})

		switch {
		case err != nil:
			return err
		case !clicked:
			return fmt.Errorf("%w: captions control %d of %d never showed", ErrMeetingPage, i+1, len(j.p.captionsOn))
		}
	}

	on, err := poll(ctx, settleTimeout, func() (bool, error) {
		v, err := j.probe(ctx)

		return v.Captions, err
	})

	switch {
	case err != nil:
		return err
	case !on:
		return fmt.Errorf("%w: captions did not show", ErrMeetingPage)
	default:
		return nil
	}
}

// pressStep clicks captions control i, unless the one after it already
// shows, and reports whether the step is done.
func (j *joining) pressStep(ctx context.Context, i int) (bool, error) {
	if i+1 < len(j.p.captionsOn) {
		var next controlRead
		if err := j.step(ctx, scriptRequest{Op: "read", At: j.p.captionsOn[i+1 : i+2]}, &next); err != nil || next.Count == 1 {
			return next.Count == 1, err
		}
	}

	n, err := j.press(ctx, j.p.captionsOn[i])
	if err == nil && n > 1 {
		err = oneControl(n, "a captions control")
	}

	return n == 1, err
}

// oneControl reports a control that n elements show, unless n is 1.
func oneControl(n int, what string) error {
	if n == 1 {
		return nil
	}

	return fmt.Errorf("%w: %d elements show %s", ErrMeetingPage, n, what)
}

// press clicks the one element at shows and returns how many it shows.
func (j *joining) press(ctx context.Context, at ...marker) (int, error) {
	var n int
	err := j.step(ctx, scriptRequest{Op: "click", At: at}, &n)

	return n, err
}

// pageView is which of the page's markers show.
type pageView struct {
	Refused  bool `json:"refused"`
	InCall   bool `json:"inCall"`
	Lobby    bool `json:"lobby"`
	Prejoin  bool `json:"prejoin"`
	Captions bool `json:"captions"`
}

// pageState is the step of a join the page shows.
type pageState int

const (
	stateUnknown pageState = iota
	statePrejoin
	stateLobby
	stateInCall
	stateRefused
)

// state reads v, a refusal first: a page that refused can still show the
// controls of the screen before.
func (v pageView) state() pageState {
	switch {
	case v.Refused:
		return stateRefused
	case v.InCall:
		return stateInCall
	case v.Lobby:
		return stateLobby
	case v.Prejoin:
		return statePrejoin
	default:
		return stateUnknown
	}
}

func (j *joining) probe(ctx context.Context) (pageView, error) {
	var v pageView
	err := j.step(ctx, scriptRequest{Op: "probe"}, &v)

	return v, err
}

// awaitState reads the page's state until accept takes it, for at most
// limit; it reports false when limit passed first. A page that shows no
// state its table knows for settleTimeout fails with ErrMeetingPage; so
// does one the browser cannot run a step in for that long.
func (j *joining) awaitState(ctx context.Context, limit time.Duration, accept func(pageState) (bool, error)) (bool, error) {
	var unknownSince time.Time

	return poll(ctx, limit, func() (bool, error) {
		v, err := j.probe(ctx)
		if _, refused := errors.AsType[*commandError](err); refused {
			// The document the world was made in went away between the two
			// commands of the step: the page is between documents.
			v, err = pageView{}, nil
		}

		if err != nil {
			return false, err
		}

		if s := v.state(); s != stateUnknown {
			unknownSince = time.Time{}

			return accept(s)
		}

		if unknownSince.IsZero() {
			unknownSince = time.Now()
		} else if time.Since(unknownSince) >= settleTimeout {
			return false, fmt.Errorf("%w: it showed no state its platform's table knows for %v", ErrMeetingPage, settleTimeout)
		}

		return false, nil
	})
}

// poll calls try every pollInterval until it reports done or fails; it
// reports false once limit has passed without.
func poll(ctx context.Context, limit time.Duration, try func() (bool, error)) (bool, error) {
	deadline := time.Now().Add(limit)
	tick := time.NewTicker(pollInterval)

	defer tick.Stop()

	for {
		done, err := try()
		if done || err != nil || !time.Now().Before(deadline) {
			return done, err
		}

		select {
		case <-ctx.Done():
			return false, context.Cause(ctx)
		case <-tick.C:
		}
	}
}

// scriptRequest is the argument of meetingScript.
type scriptRequest struct {
	Op         string    `json:"op"`
	Signs      pageSigns `json:"page"`
	At         []marker  `json:"at,omitzero"`
	Attr       string    `json:"attr,omitzero"`
	Name       string    `json:"name,omitzero"`
	After      int       `json:"after"`
	Max        int       `json:"max"`
	Keep       int       `json:"keep"`
	MaxSpeaker int       `json:"maxSpeaker"`
	MaxText    int       `json:"maxText"`
	Budget     int       `json:"budget"`
}

// step runs req, with the platform's signs, in the meeting world of the
// document the tab shows now, made on first use: a page can move to
// another document while a join runs, and each document has a world of its
// own.
func (j *joining) step(ctx context.Context, req scriptRequest, v any) error {
	world, err := cdproto.Call(ctx, j.t.session, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{
		FrameID:   cdproto.FrameID(j.t.id),
		WorldName: meetingWorld,
	})
	if err != nil {
		return err
	}

	j.t.world = world.ExecutionContextID
	req.Signs = j.p.signs

	return j.t.run(ctx, req, v)
}

// run calls meetingScript with req in t's world and decodes its value into
// v. What the page threw is not reported.
func (t *tab) run(ctx context.Context, req scriptRequest, v any) error {
	req.Keep, req.MaxSpeaker, req.MaxText, req.Budget = keptCaptions, port.MaxCaptionReadBytes, port.MaxCaptionReadBytes, captionReadBudget

	arg, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("cdp: encode the meeting step: %w", err)
	}

	res, err := cdproto.Call(ctx, t.session, runtime.CallFunctionOn, runtime.CallFunctionOnParams{
		FunctionDeclaration: meetingScript,
		ExecutionContextID:  t.world,
		Arguments:           []*runtime.CallArgument{{Value: arg}},
		ReturnByValue:       new(true),
	})

	switch {
	case err != nil:
		return err
	case res.ExceptionDetails != nil:
		return fmt.Errorf("%w: the meeting step %s threw", ErrMeetingPage, req.Op)
	case res.Result == nil:
		return fmt.Errorf("%w: Runtime.callFunctionOn has no result", ErrProtocol)
	}

	if err := json.Unmarshal(res.Result.Value, v, decodeOptions); err != nil {
		return fmt.Errorf("%w: the value of the meeting step %s: %w", ErrProtocol, req.Op, err)
	}

	return nil
}
