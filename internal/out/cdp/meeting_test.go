package cdp_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/out/cdp"
	"gosuda.org/dalbang/internal/port"
)

const meetURL = "https://meet.google.com/abc-defg-hij"

// dialMeeting connects to fc and closes the Meeting when the test ends.
func dialMeeting(t *testing.T, fc *fakeChrome) port.Meeting {
	t.Helper()

	var dialer port.MeetingDialer = cdp.Dialer{}

	m, err := dialer.DialMeeting(t.Context(), fc)
	if err != nil {
		t.Fatalf("DialMeeting: %v", err)
	}

	t.Cleanup(func() { _ = m.Close() })

	return m
}

// joinTimed joins meetURL and says how long the join took.
func joinTimed(t *testing.T, m port.Meeting) (time.Duration, error) {
	t.Helper()

	start := time.Now()
	err := m.JoinMeeting(t.Context(), meetURL, "Dal Bot")

	return time.Since(start), err
}

// TestMeeting_joinOpensNothingForAnotherAddress: an address that is not an
// https link on a meeting host, or a name that is not one short line, is
// refused before the browser is touched: no tab opens and no permission
// changes.
func TestMeeting_joinOpensNothingForAnotherAddress(t *testing.T) {
	cases := []struct{ address, name string }{
		{"http://meet.google.com/abc-defg-hij", "Dal Bot"},
		{"https://meet.google.com.evil.example/abc-defg-hij", "Dal Bot"},
		{"https://evil.example/meet.google.com/abc-defg-hij", "Dal Bot"},
		{"https://meet.google.com:8443/abc-defg-hij", "Dal Bot"},
		{"https://zoom.us.evil.example/j/1", "Dal Bot"},
		{"https://teams.microsoft.com.evil.example/l/meetup-join/1", "Dal Bot"},
		{"javascript:location='https://meet.google.com/'", "Dal Bot"},
		{"meet.google.com/abc-defg-hij", "Dal Bot"},
		{meetURL, ""},
		{meetURL, "Dal\nBot"},
		{meetURL, strings.Repeat("가", 65)},
	}

	for _, tc := range cases {
		page := &fakeMeetingPage{state: "prejoin", afterJoin: "incall"}
		m := dialMeeting(t, newFakeMeeting(t, page))

		err := m.JoinMeeting(t.Context(), tc.address, tc.name)

		if _, ok := errors.AsType[*port.InvalidError](err); !ok {
			t.Errorf("JoinMeeting(%q, %q) = %v, want an InvalidError", tc.address, tc.name, err)
		}

		if methods, _ := page.history(); len(methods) != 0 {
			t.Errorf("JoinMeeting(%q, %q) sent %v, want nothing", tc.address, tc.name, methods)
		}
	}
}

// TestMeeting_joinDeniesDevicesAndTurnsOffOnlyWhatIsOn: both devices are
// denied before the tab opens, and only the control that reads on is
// clicked, once.
func TestMeeting_joinDeniesDevicesAndTurnsOffOnlyWhatIsOn(t *testing.T) {
	page := &fakeMeetingPage{state: "prejoin", afterJoin: "incall", camera: true}
	m := dialMeeting(t, newFakeMeeting(t, page))

	if _, err := joinTimed(t, m); err != nil {
		t.Fatalf("JoinMeeting: %v", err)
	}

	methods, pressed := page.history()
	if want := []string{"camera", "join", "captions"}; !slices.Equal(pressed, want) {
		t.Errorf("pressed %v, want %v", pressed, want)
	}

	if !deniedBeforeOpening(methods) {
		t.Errorf("methods %v: want both devices denied, and only then the tab opened", methods)
	}

	page.mu.Lock()
	defer page.mu.Unlock()

	if page.camera || page.mic {
		t.Errorf("after the join the camera is on %v, the microphone %v", page.camera, page.mic)
	}
}

// deniedBeforeOpening says whether methods deny the two devices and then,
// and only then, open the tab.
func deniedBeforeOpening(methods []string) bool {
	created := slices.Index(methods, "Target.createTarget")
	if created < 0 {
		return false
	}

	before := slices.DeleteFunc(slices.Clone(methods[:created]), func(m string) bool { return m != "Browser.setPermission" })

	return len(before) == 2 && !slices.Contains(methods[created:], "Browser.setPermission")
}

// TestMeeting_notAdmitted: a meeting that refuses, or keeps the bot in the
// lobby for AdmitTimeout, ends the join with ErrMeetingNotAdmitted, and the
// tab it opened is closed.
func TestMeeting_notAdmitted(t *testing.T) {
	cases := []struct {
		afterJoin string
		took      time.Duration
	}{
		{"refused", 0},
		{"lobby", cdp.AdmitTimeout},
	}

	for _, tc := range cases {
		t.Run(tc.afterJoin, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				page := &fakeMeetingPage{state: "prejoin", afterJoin: tc.afterJoin}
				fc := newFakeMeeting(t, page)

				took, err := joinTimed(t, dialMeeting(t, fc))
				if !errors.Is(err, port.ErrMeetingNotAdmitted) || took != tc.took {
					t.Errorf("JoinMeeting = %v after %v, want ErrMeetingNotAdmitted after %v", err, took, tc.took)
				}

				if page.sent("Target.closeTarget") != 1 || fc.page("session-"+meetingID) != nil {
					t.Error("the tab of a join that failed is still open")
				}
			})
		})
	}
}

// TestMeeting_cutJoinClosesItsTab: a join whose context ends while it
// waits in the lobby still closes the tab it opened, on the connection it
// dialed with that context, so the host cannot admit the bot afterwards
// and the next join is not refused.
func TestMeeting_cutJoinClosesItsTab(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		page := &fakeMeetingPage{state: "prejoin", afterJoin: "lobby"}
		fc := newFakeMeeting(t, page)

		ctx, cancel := context.WithCancel(t.Context())

		var dialer port.MeetingDialer = cdp.Dialer{}

		m, err := dialer.DialMeeting(ctx, fc)
		if err != nil {
			t.Fatalf("DialMeeting: %v", err)
		}

		defer func() { _ = m.Close() }()

		var (
			joining sync.WaitGroup
			joinErr error
		)

		joining.Go(func() { joinErr = m.JoinMeeting(ctx, meetURL, "Dal Bot") })
		time.Sleep(time.Minute)
		cancel()
		joining.Wait()

		if !errors.Is(joinErr, context.Canceled) {
			t.Errorf("JoinMeeting cut short = %v, want context.Canceled", joinErr)
		}

		if page.sent("Target.closeTarget") != 1 || fc.page("session-"+meetingID) != nil {
			t.Errorf("the tab of a join cut short in the lobby is still open; the join ended with %q", joinErr)
		}
	})
}

// TestMeeting_unknownPageIsTyped: a page that shows no state its table
// knows for SettleTimeout, before the join or after it, fails the join with
// ErrMeetingPage instead of being taken for any state.
func TestMeeting_unknownPageIsTyped(t *testing.T) {
	cases := []struct{ name, state, afterJoin string }{
		{"before the join", "", ""},
		{"after the join", "prejoin", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				page := &fakeMeetingPage{state: tc.state, afterJoin: tc.afterJoin}

				took, err := joinTimed(t, dialMeeting(t, newFakeMeeting(t, page)))
				if !errors.Is(err, cdp.ErrMeetingPage) || took != cdp.SettleTimeout {
					t.Errorf("JoinMeeting = %v after %v, want ErrMeetingPage after %v", err, took, cdp.SettleTimeout)
				}
			})
		})
	}
}

// TestMeeting_joinWaitsOutADocumentChange: a step the browser refuses
// because the page moved to another document while it ran counts as a page
// between states, not as the end of the join.
func TestMeeting_joinWaitsOutADocumentChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		page := &fakeMeetingPage{state: "prejoin", afterJoin: "incall", refuseStep: true}

		if _, err := joinTimed(t, dialMeeting(t, newFakeMeeting(t, page))); err != nil {
			t.Errorf("JoinMeeting = %v, want nil", err)
		}
	})
}

// TestMeeting_oneMeetingAtATime: a second join while the browser is in a
// meeting opens no tab, and the meeting is found again on a new connection.
func TestMeeting_oneMeetingAtATime(t *testing.T) {
	page := &fakeMeetingPage{state: "prejoin", afterJoin: "incall"}
	fc := newFakeMeeting(t, page)

	if _, err := joinTimed(t, dialMeeting(t, fc)); err != nil {
		t.Fatalf("JoinMeeting: %v", err)
	}

	if _, err := joinTimed(t, dialMeeting(t, fc)); !errors.Is(err, port.ErrConflict) || page.sent("Target.createTarget") != 1 {
		t.Errorf("a second JoinMeeting = %v after %d tabs opened, want ErrConflict and one tab", err, page.sent("Target.createTarget"))
	}

	if err := dialMeeting(t, fc).LeaveMeeting(t.Context()); err != nil {
		t.Fatalf("LeaveMeeting on a new connection: %v", err)
	}

	if _, err := dialMeeting(t, fc).Captions(t.Context(), 0); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("Captions after LeaveMeeting = %v, want ErrNotFound", err)
	}
}

// TestMeeting_leaveAcceptsTheLeaveDialog: a page that asks "Leave site?"
// as its tab closes still closes, and the dialog is accepted, not left
// open.
func TestMeeting_leaveAcceptsTheLeaveDialog(t *testing.T) {
	page := &fakeMeetingPage{state: "prejoin", afterJoin: "incall"}
	fc := newFakeMeeting(t, page)

	if _, err := joinTimed(t, dialMeeting(t, fc)); err != nil {
		t.Fatalf("JoinMeeting: %v", err)
	}

	page.mu.Lock()
	page.askOnClose = true
	page.mu.Unlock()

	if err := dialMeeting(t, fc).LeaveMeeting(t.Context()); err != nil || page.sent("Page.handleJavaScriptDialog") != 1 {
		t.Errorf("LeaveMeeting = %v after %d dialogs handled, want nil after 1", err, page.sent("Page.handleJavaScriptDialog"))
	}

	if fc.page("session-"+meetingID) != nil {
		t.Error("the meeting tab is still open")
	}
}

// captionCut is how much of a caption line a read keeps, in bytes, and which
// of its fields it says it cut.
type captionCut struct {
	speaker, text       int
	speakerCut, textCut bool
}

// TestMeeting_captionCutsAreFlagged: a line's speaker and text come back whole
// up to port.MaxCaptionReadBytes, which holds what a task is shown and the
// margin past it, so the server can mask a line before it cuts it. One the
// page cut, or one past that size in bytes, is cut at a character, and the
// line says which field it cut.
func TestMeeting_captionCutsAreFlagged(t *testing.T) {
	limit := port.MaxCaptionReadBytes
	hangul := strings.Repeat("한", limit/3+10)

	cases := []struct {
		name string
		line map[string]any
		want captionCut
	}{
		{"past what a task is shown", map[string]any{"speaker": strings.Repeat("a", 300), "text": strings.Repeat("a", 5000)}, captionCut{300, 5000, false, false}},
		{"a text the page cut", map[string]any{"speaker": "Ana", "text": strings.Repeat("a", limit), "textCut": true}, captionCut{3, limit, false, true}},
		{"a speaker the page cut", map[string]any{"speaker": strings.Repeat("a", limit), "text": "Hi", "speakerCut": true}, captionCut{limit, 2, true, false}},
		{"a text past the cap in bytes", map[string]any{"speaker": "Ana", "text": hangul}, captionCut{3, limit / 3 * 3, false, true}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.line["seq"], tc.line["at"] = 1, 1_765_000_000_000
			page := &fakeMeetingPage{state: "prejoin", afterJoin: "incall", kept: 1, lines: []map[string]any{tc.line}}
			fc := newFakeMeeting(t, page)

			if _, err := joinTimed(t, dialMeeting(t, fc)); err != nil {
				t.Fatalf("JoinMeeting: %v", err)
			}

			read, err := dialMeeting(t, fc).Captions(t.Context(), 0)
			if err != nil || len(read.Lines) != 1 {
				t.Fatalf("Captions(0) = %+v, %v; want one line", read.Lines, err)
			}

			wantCaptionCut(t, read.Lines[0], tc.want)
		})
	}
}

// wantCaptionCut checks that line keeps want of its speaker and text, whole
// characters, and says which it cut.
func wantCaptionCut(t *testing.T, line port.Caption, want captionCut) {
	t.Helper()

	got := captionCut{len(line.Speaker), len(line.Text), line.SpeakerCut, line.TextCut}
	if got != want || !utf8.ValidString(string(line.Speaker)) || !utf8.ValidString(string(line.Text)) {
		t.Errorf("the line keeps %+v of its speaker and text, want %+v, whole characters", got, want)
	}
}

// TestMeeting_captionsAreGapFree: lines come back numbered on from the one
// asked after; a page that skips a number, or dropped lines the read asks
// for, fails the read instead of handing over a gap.
func TestMeeting_captionsAreGapFree(t *testing.T) {
	line := func(seq int) map[string]any {
		return map[string]any{"seq": seq, "speaker": "Ana", "text": "line", "at": 1_765_000_000_000}
	}

	cases := []struct {
		name  string
		kept  int
		lines []map[string]any
		after int
		want  []int
		err   error
	}{
		{"in order", 1, []map[string]any{line(1), line(2), line(3)}, 1, []int{2, 3}, nil},
		{"none new", 1, []map[string]any{line(1)}, 1, []int{}, nil},
		{"a number skipped", 1, []map[string]any{line(1), line(3)}, 0, nil, cdp.ErrProtocol},
		{"lines dropped", 5, []map[string]any{line(5), line(6)}, 2, nil, cdp.ErrCaptionsLost},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := &fakeMeetingPage{state: "prejoin", afterJoin: "incall", kept: tc.kept, lines: tc.lines}
			fc := newFakeMeeting(t, page)

			if _, err := joinTimed(t, dialMeeting(t, fc)); err != nil {
				t.Fatalf("JoinMeeting: %v", err)
			}

			read, err := dialMeeting(t, fc).Captions(t.Context(), tc.after)

			var seqs []int
			for _, l := range read.Lines {
				seqs = append(seqs, l.Seq)
			}

			if !errors.Is(err, tc.err) || (tc.err == nil && !slices.Equal(append([]int{}, seqs...), tc.want)) {
				t.Errorf("Captions(%d) = %v, %v; want %v, %v", tc.after, seqs, err, tc.want, tc.err)
			}

			// A read names the tab it read, and a read that failed names none.
			if wantTab := map[bool]port.TabID{false: meetingID, true: ""}[err != nil]; read.Tab != wantTab {
				t.Errorf("Captions(%d) named tab %q, want %q", tc.after, read.Tab, wantTab)
			}
		})
	}
}
