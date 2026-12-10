package app_test

import (
	"strings"
	"testing"
	"testing/synctest"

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
