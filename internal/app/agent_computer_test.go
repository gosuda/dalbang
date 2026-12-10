package app_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

func click(id string, x, y int) port.ToolCall {
	return model.Call(port.ToolCallID(id), port.ComputerToolName, map[string]any{"actions": []map[string]any{{"type": "click", "at": map[string]int{"x": x, "y": y}}}})
}

func computerCall(id string, actions ...map[string]any) port.ToolCall {
	return model.Call(port.ToolCallID(id), port.ComputerToolName, map[string]any{"actions": actions})
}

func clickAt(x, y int) map[string]any {
	return map[string]any{"type": "click", "at": map[string]int{"x": x, "y": y}}
}

var look = map[string]any{"type": "screenshot"}

type pointerEvent struct {
	buttons uint8
	x, y    int
}

func pointerEvents(msgs [][]byte) []pointerEvent {
	var out []pointerEvent

	for _, msg := range msgs {
		if msg[0] == 5 {
			out = append(out, pointerEvent{msg[1], int(binary.BigEndian.Uint16(msg[2:4])), int(binary.BigEndian.Uint16(msg[4:6]))})
		}
	}

	return out
}

// TestComputer_lateAllowActsOnlyOnThePlannedScreen: a computer call that
// asks first says on its card what it does and where; once allowed, it runs
// only if the screen still shows where it acts what the call was planned
// on. A screen that changed while the card waited gets a fresh screenshot
// and no input, and the call planned again on it runs.
func TestComputer_lateAllowActsOnlyOnThePlannedScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)

		if _, err := b.app.CreateRule(t.Context(), b.p, port.RuleInput{Kind: port.RuleAskFirst, Scope: port.RuleScope{Tool: port.ComputerToolName}}); err != nil {
			t.Fatal(err)
		}

		b.model.Script(
			model.Calls(computerCall("call-1", look)),
			model.Calls(click("call-2", 10, 10)),
			model.Calls(click("call-3", 10, 10)),
			model.Text("Done."),
		)

		b.post("Press the button")
		time.Sleep(time.Minute)
		b.allow(b.cards()[0])
		time.Sleep(time.Minute)

		cards := b.cards()
		if len(cards) != 2 || cards[1].Target != "left click at (10, 10), 1 times" {
			t.Fatalf("cards %+v, want the click's card to say where it clicks", cards)
		}

		if err := b.running(b.p).SetDesktop(picture(64, 48, 99)); err != nil {
			t.Fatal(err)
		}

		b.allow(cards[1])
		time.Sleep(time.Minute)

		if got := pointerEvents(b.running(b.p).Inputs()); len(got) != 0 {
			t.Fatalf("the click allowed on a screen that changed since sent %v", got)
		}

		if res, _ := lastResult(b.transcript(), "call-2"); !strings.Contains(resultText(res), "the screen changed") {
			t.Errorf("call-2 answered %q, want it to say the screen changed", resultText(res))
		}

		b.allow(b.cards()[2])
		time.Sleep(time.Minute)

		if got := pointerEvents(b.running(b.p).Inputs()); len(got) == 0 {
			t.Error("the click planned again on the screen as it is did not run")
		}
	})
}

// TestChangedWhere_tellsAClockFromADialog: on a screen of a real size, a
// clock's tick far from the point does not stop a late call, but a sentence
// that changed anywhere does, and so does a small change at the point.
func TestChangedWhere_tellsAClockFromADialog(t *testing.T) {
	planned := picture(1024, 640, 1)
	point := []port.ScreenPoint{{X: 500, Y: 300}}
	changed := func(r image.Rectangle) *image.RGBA {
		now := picture(1024, 640, 1)
		draw.Draw(now, r, image.NewUniform(color.Black), image.Point{}, draw.Src)

		return now
	}

	for _, c := range []struct {
		name string
		r    image.Rectangle
		want bool
	}{
		{"a clock's digits", image.Rect(980, 620, 1000, 634), false},
		{"nothing", image.Rectangle{}, false},
		{"a sentence away from the point", image.Rect(100, 100, 400, 116), true},
		{"a label at the point", image.Rect(495, 295, 505, 305), true},
	} {
		if got := app.ChangedWhere(planned, changed(c.r), point); got != c.want {
			t.Errorf("%s: changed %v, want %v", c.name, got, c.want)
		}

		if got := app.ChangedWhere(planned, changed(c.r), nil); c.name == "a sentence away from the point" && !got {
			t.Errorf("%s: a call that only types ran", c.name)
		}
	}
}

// TestComputer_looksBeforeItActsAndYieldsToAPerson: the agent's first action
// on a screen it has not seen only takes a screenshot, scaled to the model's
// limit; while a person holds the screen the task waits; once the person
// lets go, the next action again only looks; and an action on a screen the
// agent has seen clicks where the scaled screenshot showed it.
func TestComputer_looksBeforeItActsAndYieldsToAPerson(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)
		b.allowComputerCards()

		lease, err := b.app.AcquireScreen(t.Context(), b.p)
		if err != nil {
			t.Fatalf("AcquireScreen: %v", err)
		}

		b.model.Script(
			model.Calls(click("call-1", 1, 1)),
			model.Calls(click("call-2", 16, 12)),
			model.Calls(click("call-3", 16, 12)),
			model.Text("Clicked."),
		)

		// Each screenshot waits up to 3 seconds for the screen to settle; the
		// lease lasts 15 seconds without a heartbeat.
		task := b.post("Click the middle")
		time.Sleep(10 * time.Second)

		if got := b.status(task).State; got != port.TaskWaiting {
			t.Fatalf("the task is %s while Ada holds the screen, want waiting", got)
		}

		if err := b.app.ReleaseScreen(t.Context(), b.p, lease.ID); err != nil {
			t.Fatalf("ReleaseScreen: %v", err)
		}

		time.Sleep(time.Minute)

		if got := b.status(task).State; got != port.TaskDone {
			t.Fatalf("the task is %s, want done", got)
		}

		msgs := b.transcript()
		for _, id := range []port.ToolCallID{"call-1", "call-2"} {
			res, _ := lastResult(msgs, id)
			if !strings.Contains(resultText(res), "Nothing was done") {
				t.Errorf("%s answered %q, want only a fresh look", id, resultText(res))
			}
		}

		// The desktop is 64x48 and the model reads at most 32 pixels a side,
		// so (16, 12) on the screenshot is (32, 24) on the desktop.
		want := []pointerEvent{{0, 32, 24}, {1, 32, 24}, {0, 32, 24}}
		if got := pointerEvents(b.running(b.p).Inputs()); !slices.Equal(got, want) {
			t.Errorf("the screen got pointer events %v, want only the third call's click %v", got, want)
		}

		res, _ := lastResult(msgs, "call-3")
		wantScreenshot(t, b, res)
	})
}

// TestComputer_looksAfterAPersonUsedTheScreen: a call that only looks or
// waits acts on nothing a person did, so after a person used the screen it
// runs and answers with the screen as it is.
func TestComputer_looksAfterAPersonUsedTheScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)

		lease, err := b.app.AcquireScreen(t.Context(), b.p)
		if err != nil {
			t.Fatalf("AcquireScreen: %v", err)
		}

		if err := b.app.ReleaseScreen(t.Context(), b.p, lease.ID); err != nil {
			t.Fatalf("ReleaseScreen: %v", err)
		}

		b.model.Script(
			model.Calls(computerCall("call-1", look)),
			model.Calls(computerCall("call-2", map[string]any{"type": "wait", "seconds": 1})),
			model.Text("Seen."),
		)

		task := b.post("Look")
		time.Sleep(time.Minute)

		if got := b.status(task).State; got != port.TaskDone {
			t.Fatalf("the task is %s, want done", got)
		}

		msgs := b.transcript()
		for _, id := range []port.ToolCallID{"call-1", "call-2"} {
			res, _ := lastResult(msgs, id)
			if res.Failed {
				t.Errorf("%s failed: %s", id, resultText(res))
			}

			wantScreenshot(t, b, res)
		}
	})
}

// TestComputer_looksAgainOnAReplacedComputer: a reset or a hibernation
// between the agent's click and its next action replaces the computer, whose
// screen the agent has not seen and whose pointer it has not placed, so that
// action only looks, a click without a point after it runs nothing, and the
// click after that lands where the new screenshot showed.
func TestComputer_looksAgainOnAReplacedComputer(t *testing.T) {
	replacements := map[string]func(b *bots){
		"reset": func(b *bots) {
			if _, err := b.app.ResetComputer(b.t.Context(), b.p); err != nil {
				b.t.Fatalf("ResetComputer: %v", err)
			}
		},
		"hibernation": func(b *bots) { b.hibernate(b.p) },
	}

	for name, replace := range replacements {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBots(t, nil, 0)
				b.wake(b.p)
				b.allowComputerCards()

				b.model.Script(
					model.Calls(computerCall("call-1", look)),
					model.Calls(click("call-2", 8, 6)),
					// The card of the gated call holds the task while the
					// computer is replaced.
					model.Calls(model.Call("call-3", "send", map[string]string{"to": "bob"})),
					model.Calls(click("call-4", 16, 12)),
					model.Calls(computerCall("call-5", map[string]any{"type": "click"})),
					model.Calls(click("call-6", 16, 12)),
					model.Text("Clicked."),
				)

				task := b.post("Click the middle")
				time.Sleep(10 * time.Second)

				replace(b)

				cards := b.cards()
				send := cards[slices.IndexFunc(cards, func(c port.ApprovalCard) bool { return c.Tool == "send" })]

				if err := b.app.DecideApproval(t.Context(), b.p, send.ID, port.ApprovalDecision{Verdict: port.VerdictDeny}); err != nil {
					t.Fatalf("DecideApproval: %v", err)
				}

				time.Sleep(time.Minute)

				if got := b.status(task).State; got != port.TaskDone {
					t.Fatalf("the task is %s, want done", got)
				}

				msgs := b.transcript()

				res, _ := lastResult(msgs, "call-4")
				if !strings.Contains(resultText(res), "Nothing was done") {
					t.Errorf("call-4 answered %q, want only a fresh look", resultText(res))
				}

				res, _ = lastResult(msgs, "call-5")
				wantFailedCall(t, res, "the pointer has not been placed")

				want := []pointerEvent{{0, 32, 24}, {1, 32, 24}, {0, 32, 24}}
				if got := pointerEvents(b.running(b.p).Inputs()); !slices.Equal(got, want) {
					t.Errorf("the new computer got pointer events %v, want only call-6's click %v", got, want)
				}
			})
		})
	}
}

// wantScreenshot checks that res holds a PNG screenshot of the 64x48
// desktop scaled to the model's 32 pixels a side.
func wantScreenshot(t *testing.T, b *bots, res port.ToolResultPart) {
	t.Helper()

	i := slices.IndexFunc(res.Parts, func(p port.Part) bool { _, ok := p.(port.ImagePart); return ok })
	if i < 0 {
		t.Fatalf("the result %+v holds no screenshot", res)
	}

	data, err := b.repo.Blob(context.Background(), res.Parts[i].(port.ImagePart).PNG)
	if err != nil {
		t.Fatalf("Blob: %v", err)
	}

	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode the screenshot: %v", err)
	}

	if size := img.Bounds().Size(); size.X != 32 || size.Y != 24 {
		t.Errorf("the screenshot is %v, want 32x24", size)
	}
}

// TestComputer_screenIsOutsideContent: the screen shows pages, mail and
// files, so what the computer tool returns is untrusted (Invariant 5).
func TestComputer_screenIsOutsideContent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)

		b.model.Script(
			model.Calls(model.Call("call-1", port.ComputerToolName, map[string]any{"actions": []map[string]any{{"type": "screenshot"}}})),
			model.Text("Seen."),
		)

		task := b.post("Look at the screen")
		time.Sleep(time.Minute)

		if got := b.status(task).State; got != port.TaskDone {
			t.Fatalf("the task is %s, want done", got)
		}

		res, ok := lastResult(b.transcript(), "call-1")
		if !ok || !res.Untrusted {
			t.Errorf("the screenshot's result is %+v, want it marked untrusted", res)
		}
	})
}

// TestComputer_aWaitingStepKeepsItsScreenshot: a call's screenshot is named
// by the transcript only once every call of its step has ended, so while a
// later call of the step waits on a card, 20 days at most, no stored record
// names it. The blob sweep at the cutoff the retention uses must not take
// it, and the task names it once the card is decided.
func TestComputer_aWaitingStepKeepsItsScreenshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)
		b.model.Script(model.Calls(computerCall("call-0", look), sendToBob), model.Text("Sent."))

		task := b.post("Look at the screen, then tell Bob")
		time.Sleep(time.Minute)

		if got := b.status(task).State; got != port.TaskWaiting {
			t.Fatalf("the task is %s, want it waiting on the card of its second call", got)
		}

		time.Sleep(20 * 24 * time.Hour)

		if n, err := b.repo.SweepBlobs(t.Context(), time.Now().Add(-24*time.Hour)); err != nil || n != 0 {
			t.Fatalf("a sweep 20 days into the wait deleted %d blobs, %v; want none, since the waiting task holds its screenshot", n, err)
		}

		b.allow(b.cards()[0])
		synctest.Wait()

		res, _ := lastResult(b.transcript(), "call-0")
		wantScreenshot(t, b, res)

		for _, p := range res.Parts {
			if img, ok := p.(port.ImagePart); ok {
				if _, err := b.repo.BlobSize(t.Context(), img.PNG); err != nil {
					t.Errorf("the screenshot the transcript names after the wait: %v", err)
				}
			}
		}
	})
}

// TestAvatar_onlyAnImageOfTheAccount: a bot's avatar may name an image only
// its owner's tasks showed the model. Another account's image is refused,
// and served to no one else, with the very answer a ref nothing names gets,
// so a ref tells no one whether the image exists.
func TestAvatar_onlyAnImageOfTheAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)

		b.model.Script(
			model.Calls(model.Call("call-1", port.ComputerToolName, map[string]any{"actions": []map[string]any{{"type": "screenshot"}}})),
			model.Text("Seen."),
		)

		b.post("Look at the screen")
		time.Sleep(time.Minute)

		res, _ := lastResult(b.transcript(), "call-1")
		i := slices.IndexFunc(res.Parts, func(p port.Part) bool { _, ok := p.(port.ImagePart); return ok })
		if i < 0 {
			t.Fatalf("the result %+v holds no screenshot", res)
		}

		shot := res.Parts[i].(port.ImagePart).PNG
		bob := b.person("bob")
		settings := func(avatar port.BlobRef) port.BotSettings {
			return port.BotSettings{Name: "Spy", Avatar: avatar, Model: testModel}
		}

		_, theirs := b.app.CreateBot(t.Context(), bob, settings(shot))
		_, missing := b.app.CreateBot(t.Context(), bob, settings(port.BlobRefOf([]byte("never stored"))))
		if theirs == nil || missing == nil || theirs.Error() != missing.Error() {
			t.Errorf("bob's bot with ada's screenshot as avatar: %v; with a ref nothing names: %v; want the same refusal", theirs, missing)
		}

		own, err := b.app.UpdateBot(t.Context(), b.p, b.bot.ID, settings(shot))
		if err != nil {
			t.Fatalf("ada's bot with her own screenshot as avatar: %v", err)
		}

		if _, err := b.app.Image(t.Context(), b.p, own.Avatar); err != nil {
			t.Errorf("Image of ada's avatar for ada: %v", err)
		}

		if _, err := b.app.Image(t.Context(), bob, shot); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("Image of ada's screenshot for bob: %v, want ErrNotFound", err)
		}
	})
}

// TestComputer_runsActionsInOrderAndStopsAtTheFirstFailure: a call's actions
// run in order with one screenshot after them; when a person takes the
// screen in the middle of a call, the actions after it do not run and the
// call fails, saying which action failed and how many ran, with the screen
// as it is once the person lets go.
func TestComputer_runsActionsInOrderAndStopsAtTheFirstFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)
		b.allowComputerCards()

		b.model.Script(
			model.Calls(computerCall("call-1", look)),
			model.Calls(computerCall("call-2", clickAt(16, 12), map[string]any{"type": "wait", "seconds": 5}, clickAt(1, 1))),
			model.Text("Stopped."),
		)

		task := b.post("Click twice")

		// The first click lands, then the wait holds the call for 5 seconds.
		awaitPointerEvents(b, 3)

		lease, err := b.app.AcquireScreen(t.Context(), b.p)
		if err != nil {
			t.Fatalf("AcquireScreen: %v", err)
		}

		time.Sleep(10 * time.Second)

		if got := b.status(task).State; got != port.TaskWaiting {
			t.Fatalf("the task is %s while Ada holds the screen, want waiting", got)
		}

		if err := b.app.ReleaseScreen(t.Context(), b.p, lease.ID); err != nil {
			t.Fatalf("ReleaseScreen: %v", err)
		}

		time.Sleep(time.Minute)

		if got := b.status(task).State; got != port.TaskDone {
			t.Fatalf("the task is %s, want done", got)
		}

		want := []pointerEvent{{0, 32, 24}, {1, 32, 24}, {0, 32, 24}}
		if got := pointerEvents(b.running(b.p).Inputs()); !slices.Equal(got, want) {
			t.Errorf("the screen got pointer events %v, want only the first click %v", got, want)
		}

		res, _ := lastResult(b.transcript(), "call-2")
		wantFailedCall(t, res, "Action 3 (click) failed: a person took the screen", "Actions 1 to 2 ran")
		wantScreenshot(t, b, res)
	})
}

// TestComputer_aPersonBetweenTwoActionsStopsTheSecond: a person who takes
// the screen and lets go while the screen settles between two actions may
// have changed it, so the second action does not land on what the agent saw.
func TestComputer_aPersonBetweenTwoActionsStopsTheSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)
		b.allowComputerCards()

		b.model.Script(
			model.Calls(computerCall("call-1", look)),
			model.Calls(computerCall("call-2", clickAt(16, 12), clickAt(1, 1))),
			model.Text("Stopped."),
		)

		task := b.post("Click twice")

		// The screen settles for 300 ms after the first click; the person
		// comes and goes within a millisecond of it.
		for start := time.Now(); len(pointerEvents(b.running(b.p).Inputs())) < 3 && time.Since(start) < 10*time.Second; {
			time.Sleep(time.Millisecond)
		}

		lease, err := b.app.AcquireScreen(t.Context(), b.p)
		if err != nil {
			t.Fatalf("AcquireScreen: %v", err)
		}

		if err := b.app.ReleaseScreen(t.Context(), b.p, lease.ID); err != nil {
			t.Fatalf("ReleaseScreen: %v", err)
		}

		time.Sleep(time.Minute)

		if got := b.status(task).State; got != port.TaskDone {
			t.Fatalf("the task is %s, want done", got)
		}

		want := []pointerEvent{{0, 32, 24}, {1, 32, 24}, {0, 32, 24}}
		if got := pointerEvents(b.running(b.p).Inputs()); !slices.Equal(got, want) {
			t.Errorf("the screen got pointer events %v, want only the first click %v", got, want)
		}

		res, _ := lastResult(b.transcript(), "call-2")
		wantFailedCall(t, res, "Action 2 (click) failed: a person used the screen")
		wantScreenshot(t, b, res)
	})
}

// awaitPointerEvents waits, for 10 seconds at most, until the screen has
// got n pointer events.
func awaitPointerEvents(b *bots, n int) {
	for range 100 {
		if len(pointerEvents(b.running(b.p).Inputs())) >= n {
			return
		}

		time.Sleep(100 * time.Millisecond)
	}
}

// wantFailedCall checks that res is a failed result whose text holds each of
// says.
func wantFailedCall(t *testing.T, res port.ToolResultPart, says ...string) {
	t.Helper()

	text := resultText(res)
	if !res.Failed {
		t.Errorf("%s answered %q, want a failure", res.CallID, text)
	}

	for _, s := range says {
		if !strings.Contains(text, s) {
			t.Errorf("%s answered %q, want it to say %q", res.CallID, text, s)
		}
	}
}

// TestComputer_nextActionWaitsForTheScreen: keys typed right after a click
// would reach what had the focus before it, so an action after one that
// sent input waits for the screen to rest, 300 ms at least.
func TestComputer_nextActionWaitsForTheScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)
		b.allowComputerCards()

		b.model.Script(
			model.Calls(computerCall("call-1", look)),
			model.Calls(computerCall("call-2", clickAt(16, 12), map[string]any{"type": "type", "text": "a"})),
			model.Text("Typed."),
		)

		b.post("Click and type")

		// A sighting lags its event by less than one poll, so the gap seen
		// is within a poll of the real one.
		const poll = time.Millisecond

		sees := func(event string) time.Time {
			for start := time.Now(); time.Since(start) < time.Minute; time.Sleep(poll) {
				if slices.Contains(screenEvents(b.running(b.p).Inputs()), event) {
					return time.Now()
				}
			}

			t.Fatalf("the screen never got %q", event)

			return time.Time{}
		}

		clicked := sees("pointer 1 32 24")
		typed := sees("key down 61")

		if waited := typed.Sub(clicked); waited < 300*time.Millisecond-poll {
			t.Errorf("the key followed the click after %s, want the screen's rest of 300 ms at least", waited)
		}
	})
}

// TestComputer_aKeyTheDesktopLacksRunsNothing: every action resolves before
// the first runs, so a call naming a key the desktop has none for fails
// whole and its click does not land.
func TestComputer_aKeyTheDesktopLacksRunsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)
		b.allowComputerCards()

		b.model.Script(
			model.Calls(computerCall("call-1", look)),
			model.Calls(computerCall("call-2", clickAt(16, 12), map[string]any{"type": "key", "keys": []string{"ctrl", "hyper-x"}})),
			model.Text("No."),
		)

		b.post("Press it")
		time.Sleep(time.Minute)

		res, _ := lastResult(b.transcript(), "call-2")
		wantFailedCall(t, res, "actions[1].keys")

		if got := pointerEvents(b.running(b.p).Inputs()); len(got) != 0 {
			t.Errorf("the screen got pointer events %v, want none", got)
		}
	})
}

// TestComputer_builtinToolAnswersEveryCallWithTheScreen: a model whose
// built-in computer tool takes only a screenshot as an answer gets the
// screen with a call that did not decode and with one its cut answer never
// ran, beside the text that says why.
func TestComputer_builtinToolAnswersEveryCallWithTheScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBotsUsing(t, nil, 0, port.ComputerActions)
		b.wake(b.p)

		cut := model.Calls(computerCall("call-2", look))
		cut.Events[len(cut.Events)-1] = port.StopMaxTokens

		b.model.Script(
			model.Calls(computerCall("call-1")),
			cut,
			model.Text("Done."),
		)

		b.post("Look")
		time.Sleep(time.Minute)

		msgs := b.transcript()
		for _, id := range []port.ToolCallID{"call-1", "call-2"} {
			res, ok := lastResult(msgs, id)
			if !ok || !res.Failed || resultText(res) == "" {
				t.Errorf("%s answered %+v, want a failure that says why", id, res)

				continue
			}

			wantScreenshot(t, b, res)
			wantOwnersImage(t, b, res)
		}
	})
}

// TestComputer_builtinToolAnswersAStoppedCallWithTheScreen: a call the
// owner stops while it runs is answered with the screen as well, when the
// model's built-in computer tool takes nothing else.
func TestComputer_builtinToolAnswersAStoppedCallWithTheScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBotsUsing(t, nil, 0, port.ComputerActions)
		b.wake(b.p)

		b.model.Script(model.Calls(computerCall("call-1", map[string]any{"type": "wait", "seconds": 10})))

		task := b.post("Wait")
		time.Sleep(5 * time.Second)
		b.stop(task)
		time.Sleep(time.Minute)

		if got := b.status(task); got.State != port.TaskDone || !got.Stopped {
			t.Fatalf("the task is %+v, want done and stopped", got)
		}

		res, ok := lastResult(b.transcript(), "call-1")
		if !ok {
			t.Fatal("the stopped call has no result")
		}

		wantFailedCall(t, res, "stopped")
		wantScreenshot(t, b, res)
		wantOwnersImage(t, b, res)
	})
}

// TestComputer_screenOfAnUnrunCallTaints: the screen that answers a
// built-in computer call that failed to decode, was cut short or was
// stopped is outside content too, so a gated call after it raises a card
// marked as following outside content (Invariant 5).
func TestComputer_screenOfAnUnrunCallTaints(t *testing.T) {
	wantMarked := func(t *testing.T, b *bots) {
		t.Helper()

		cards := b.cards()
		if len(cards) != 1 {
			t.Fatalf("the cards are %v, want the gated call's", cards)
		}

		if cards[0].Taint == "" {
			t.Errorf("card %s is not marked as following the screen", cards[0].ID)
		}
	}

	sendToBob := model.Call("call-9", "send", map[string]string{"to": "bob"})

	t.Run("not decoded", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBotsUsing(t, nil, 0, port.ComputerActions)
			b.wake(b.p)
			b.model.Script(model.Calls(computerCall("call-1")), model.Calls(sendToBob))

			b.post("Look")
			time.Sleep(time.Minute)
			wantMarked(t, b)
		})
	})

	t.Run("cut short", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBotsUsing(t, nil, 0, port.ComputerActions)
			b.wake(b.p)

			cut := model.Calls(computerCall("call-1", look))
			cut.Events[len(cut.Events)-1] = port.StopMaxTokens
			b.model.Script(cut, model.Calls(sendToBob))

			b.post("Look")
			time.Sleep(time.Minute)
			wantMarked(t, b)
		})
	})

	t.Run("stopped", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBotsUsing(t, nil, 0, port.ComputerActions)
			b.wake(b.p)
			b.model.Script(model.Calls(computerCall("call-1", map[string]any{"type": "wait", "seconds": 10})))

			task := b.post("Wait")
			time.Sleep(5 * time.Second)
			b.stop(task)
			time.Sleep(time.Minute)

			b.model.Script(model.Calls(sendToBob))
			b.post("Send it")
			time.Sleep(time.Minute)
			wantMarked(t, b)
		})
	})
}

// TestComputer_aCallThatRanKeepsItsResult: when a task is stopped, or the
// server shuts down, during the second call of an answer, the first call,
// which ran, is answered with its own result, not as unfinished.
func TestComputer_aCallThatRanKeepsItsResult(t *testing.T) {
	for name, interrupt := range map[string]func(b *bots, task port.TaskID){
		"stopped":   func(b *bots, task port.TaskID) { b.stop(task) },
		"shut down": func(b *bots, _ port.TaskID) { _ = b.app.Shutdown(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBots(t, nil, 0)
				b.wake(b.p)

				b.model.Script(model.Calls(
					computerCall("call-1", map[string]any{"type": "wait", "seconds": 1}),
					computerCall("call-2", map[string]any{"type": "wait", "seconds": 10}),
				))

				task := b.post("Wait twice")
				time.Sleep(6 * time.Second)
				interrupt(b, task)
				time.Sleep(time.Minute)

				msgs := b.transcript()
				wantAnswered(t, msgs)

				first, _ := lastResult(msgs, "call-1")
				if first.Failed {
					t.Errorf("call-1, which ran, answered %q", resultText(first))
				}

				wantScreenshot(t, b, first)

				if second, _ := lastResult(msgs, "call-2"); !second.Failed {
					t.Errorf("call-2, cut short, answered %+v, want a failure", second)
				}
			})
		})
	}
}

// wantOwnersImage checks that the image of res is kept as the owner's, as a
// screenshot the model was shown, so the owner's bot may take it as avatar.
func wantOwnersImage(t *testing.T, b *bots, res port.ToolResultPart) {
	t.Helper()

	for _, p := range res.Parts {
		if img, ok := p.(port.ImagePart); ok {
			settings := port.BotSettings{Name: "Dal", Avatar: img.PNG, Model: testModel}
			if _, err := b.app.UpdateBot(t.Context(), b.p, b.bot.ID, settings); err != nil {
				t.Errorf("the screenshot of %s as the owner's avatar: %v", res.CallID, err)
			}
		}
	}
}

// screenEvents writes the key and pointer events of msgs as "key down
// ffe3" and "pointer 1 4 6".
func screenEvents(msgs [][]byte) []string {
	var out []string

	for _, msg := range msgs {
		switch msg[0] {
		case 4:
			out = append(out, fmt.Sprintf("key %s %x", map[byte]string{0: "up", 1: "down"}[msg[1]], binary.BigEndian.Uint32(msg[4:8])))
		case 5:
			out = append(out, fmt.Sprintf("pointer %d %d %d", msg[1], binary.BigEndian.Uint16(msg[2:4]), binary.BigEndian.Uint16(msg[4:6])))
		}
	}

	return out
}

// TestComputer_actionsBecomeTheirInputs: each action sends the RFB events
// it means, on the desktop's pixels, which are twice the screenshot's: held
// keys go down first and up last, a click without a point lands where the
// pointer is, a drag follows its path, a scroll turns each wheel its way,
// and a letter pressed with ctrl is the letter's own key.
func TestComputer_actionsBecomeTheirInputs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)
		b.allowComputerCards()

		pt := func(x, y int) map[string]int { return map[string]int{"x": x, "y": y} }

		b.model.Script(
			model.Calls(computerCall("call-1", look)),
			model.Calls(computerCall("call-2",
				map[string]any{"type": "click", "at": pt(2, 3), "count": 2, "hold": []string{"ctrl", "shift"}},
				map[string]any{"type": "click", "button": "right"},
				map[string]any{"type": "drag", "path": []map[string]int{pt(1, 1), pt(2, 2), pt(3, 3)}},
				map[string]any{"type": "scroll", "down": -1, "right": 2},
				map[string]any{"type": "key", "keys": []string{"CTRL", "S"}, "repeat": 2},
			)),
			model.Text("Done."),
		)

		b.post("Do it all")
		time.Sleep(time.Minute)

		want := []string{
			"key down ffe3", "key down ffe1",
			"pointer 0 4 6", "pointer 1 4 6", "pointer 0 4 6", "pointer 1 4 6", "pointer 0 4 6",
			"key up ffe1", "key up ffe3",
			"pointer 0 4 6", "pointer 4 4 6", "pointer 0 4 6",
			"pointer 0 2 2", "pointer 1 2 2", "pointer 1 4 4", "pointer 1 6 6", "pointer 0 6 6",
			"pointer 0 6 6", "pointer 8 6 6", "pointer 0 6 6", "pointer 64 6 6", "pointer 0 6 6", "pointer 64 6 6", "pointer 0 6 6",
			"key down ffe3", "key down 73", "key up 73", "key up ffe3", "key down ffe3", "key down 73", "key up 73", "key up ffe3",
		}
		if got := screenEvents(b.running(b.p).Inputs()); !slices.Equal(got, want) {
			t.Errorf("the screen got\n%v\nwant\n%v", got, want)
		}

		res, _ := lastResult(b.transcript(), "call-2")
		if res.Failed {
			t.Errorf("call-2 failed: %s", resultText(res))
		}

		wantScreenshot(t, b, res)
	})
}
