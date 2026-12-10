package app_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/channels"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// TestMeetingReads_openNoBrowser: read_captions, a read no card guards,
// and leave_meeting only connect to a browser that runs: with none, each
// says the browser is in no meeting at once and opens no browser, whether
// the computer sleeps or is awake.
func TestMeetingReads_openNoBrowser(t *testing.T) {
	for _, awake := range []bool{false, true} {
		name := map[bool]string{false: "asleep", true: "awake"}[awake]

		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := &guestBrowser{startsIn: -1}
				b := newBotsOn(t, g.exec, port.ComputerFunctions, app.Agent{Browsers: g, Channels: app.Channels{Meetings: unopenedMeetings{g, &channels.Meetings{}}}})

				if awake {
					if _, err := b.app.WakeComputer(t.Context(), b.p); err != nil {
						t.Fatalf("WakeComputer: %v", err)
					}
				}

				b.model.Script(
					model.Calls(model.Call("call-1", "read_captions", map[string]any{}), model.Call("call-2", "leave_meeting", map[string]any{})),
					model.Text("No meeting."),
				)
				b.post("What did they say?")
				synctest.Wait()

				for _, id := range []port.ToolCallID{"call-1", "call-2"} {
					if res, ok := lastResult(b.transcript(), id); !ok || !res.Failed || !strings.Contains(resultText(res), "no meeting") {
						t.Errorf("%s gave %+v, want a failure that says the browser is in no meeting", id, res)
					}
				}

				if n := len(g.launched()); n != 0 {
					t.Errorf("the browser was opened %d times, want none", n)
				}
			})
		})
	}
}

// TestJoinMeeting_oneJoinAtATime: two tasks of one account that join at
// once share the computer's browser: one joins, and the other is refused
// at once instead of opening a second meeting tab.
func TestJoinMeeting_oneJoinAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const meet = "https://meet.google.com/abc-defg-hij"

		c := newChans(t)
		join := model.Calls(model.Call("call-join", "join_meeting", map[string]string{"url": meet}))
		c.model.Script(join, join, model.Text("Done."), model.Text("Done."))
		c.meetings.Hold()
		c.postToBots(2, "Join the standup")
		synctest.Wait()

		for _, card := range c.cards() {
			c.allow(card)
		}

		synctest.Wait()
		c.meetings.Release()
		synctest.Wait()

		if joined := c.meetings.Joined(); len(joined) != 1 {
			t.Errorf("joins %+v, want one", joined)
		}
	})
}

// captioningPage is a meeting tab that a fill reached, as when a person
// brought it to the front: its captions show each value filled into it.
type captioningPage struct {
	*fillingBrowser

	meetings *channels.Meetings
}

func (p captioningPage) DialBrowser(context.Context, port.GuestDialer) (port.Browser, error) {
	return p, nil
}

func (p captioningPage) FillForm(ctx context.Context, req port.FillRequest) error {
	if err := p.fillingBrowser.FillForm(ctx, req); err != nil {
		return err
	}

	for _, field := range req.Fields {
		_ = field.Value.Use(func(v []byte) error {
			p.meetings.Say("Page", "You typed "+string(v))

			return nil
		})
	}

	return nil
}

// TestReadCaptions_heldPageKeepsAShortValue: the captions are page text,
// so they read as usual before a fill, and once a fill writes a value too
// short to mask, read_captions refuses as the browser tool does, and the
// model never sees the value the captions echo.
func TestReadCaptions_heldPageKeepsAShortValue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		meetings := &channels.Meetings{}
		page := captioningPage{fillingBrowser: &fillingBrowser{}, meetings: meetings}
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: page, Channels: app.Channels{Meetings: meetings}})
		code := "980"
		b.addItem(visa(code, "12/30"))
		meetings.Say("Ada", "Good morning")

		join := model.Call("call-join", "join_meeting", map[string]string{"url": "https://meet.google.com/abc-defg-hij"})
		before := model.Call("call-before", "read_captions", map[string]any{})
		fill := model.Call("call-fill", "fill_form", fillVisa)
		after := model.Call("call-after", "read_captions", map[string]any{})
		b.model.Script(model.Calls(join), model.Calls(before), model.Calls(fill), model.Calls(after), model.Text("Done."))

		b.post("Join the standup and pay with the Visa")
		b.allowAsAsked()

		wantResult(t, b, before.ID, "Ada: Good morning")

		if res, _ := lastResult(b.transcript(), after.ID); !res.Failed {
			t.Errorf("read_captions after the fill answered %q, want it refused while the captions may show the code", resultText(res))
		}

		wantModelNeverSaw(t, b, code)
	})
}

// TestJoinMeeting_fitsTheBotName: a bot name may run past the
// MaxMeetingNameRunes a meeting takes, so the bot joins as the name cut to
// fit, and a name that fits joins whole.
func TestJoinMeeting_fitsTheBotName(t *testing.T) {
	for _, tc := range []struct{ name, joinsAs string }{
		{strings.Repeat("달", port.MaxMeetingNameRunes+1), strings.Repeat("달", port.MaxMeetingNameRunes)},
		{strings.Repeat("방", port.MaxMeetingNameRunes), strings.Repeat("방", port.MaxMeetingNameRunes)},
	} {
		t.Run(strconv.Itoa(utf8.RuneCountInString(tc.name)), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newChans(t)
				if _, err := c.app.UpdateBot(t.Context(), c.p, c.bot.ID, port.BotSettings{Name: tc.name, Model: testModel}); err != nil {
					t.Fatalf("UpdateBot: %v", err)
				}

				c.model.Script(model.Calls(model.Call("call-join", "join_meeting", map[string]string{"url": "https://meet.google.com/abc-defg-hij"})), model.Text("Joined."))
				c.post("Join the standup")
				c.allowAsAsked()

				if joined := c.meetings.Joined(); len(joined) != 1 || joined[0].Name != tc.joinsAs {
					t.Errorf("joins %+v, want one as %q", joined, tc.joinsAs)
				}
			})
		})
	}
}
