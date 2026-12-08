package app_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image/png"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

func click(id string, x, y int) port.ToolCall {
	return model.Call(port.ToolCallID(id), port.ComputerToolName, map[string]any{"action": "click", "at": map[string]int{"x": x, "y": y}})
}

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

// TestComputer_looksBeforeItActsAndYieldsToAPerson: the agent's first action
// on a screen it has not seen only takes a screenshot, scaled to the model's
// limit; while a person holds the screen the task waits; once the person
// lets go, the next action again only looks; and an action on a screen the
// agent has seen clicks where the scaled screenshot showed it.
func TestComputer_looksBeforeItActsAndYieldsToAPerson(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)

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
			model.Calls(model.Call("call-1", port.ComputerToolName, map[string]any{"action": "screenshot"})),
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

// TestAvatar_onlyAnImageOfTheAccount: a bot's avatar may name an image only
// its owner's tasks showed the model. Another account's image is refused,
// and served to no one else, with the very answer a ref nothing names gets,
// so a ref tells no one whether the image exists.
func TestAvatar_onlyAnImageOfTheAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.wake(b.p)

		b.model.Script(
			model.Calls(model.Call("call-1", port.ComputerToolName, map[string]any{"action": "screenshot"})),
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
