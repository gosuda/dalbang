//go:build linux || darwin

package gvx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/out/rfb"
)

const (
	// The settle rule of a screenshot: no update for settleQuiet, capped at
	// settleLimit.
	settleQuiet = 100 * time.Millisecond
	settleLimit = 2 * time.Second
	// The plan's bounds on a settled screenshot and on input showing up.
	maxSettle       = 500 * time.Millisecond
	maxInputLatency = 200 * time.Millisecond
	keystrokes      = 20
)

// screenPage fills the window with a pad that records its clicks in screen
// and in viewport coordinates and then hands focus to a text field. The
// field has no visible caret, so only typed text changes it.
const screenPage = `<!doctype html><title>screen</title>
<style>
html, body { margin: 0; height: 100%; }
#pad { position: fixed; inset: 0; background: #fff; }
#pad.hit { background: #36c; }
#field { position: fixed; left: 24px; top: 24px; width: 480px; font: 32px monospace; caret-color: transparent; }
</style>
<div id="pad"></div><input id="field">
<script>
window.clicks = [];
window.keydowns = [];
window.paints = [];
window.slowKeydowns = [];
new PerformanceObserver((list) => {
  for (const e of list.getEntries()) {
    if (e.name === "keydown") slowKeydowns.push([performance.timeOrigin + e.startTime, e.duration]);
  }
}).observe({type: "event", durationThreshold: 16, buffered: true});
const field = document.getElementById("field");
field.addEventListener("keydown", () => keydowns.push(Date.now()));
field.addEventListener("input", () => requestAnimationFrame(() => paints.push(Date.now())));
document.getElementById("pad").addEventListener("click", (e) => {
  clicks.push({screen: [e.screenX, e.screenY], client: [e.clientX, e.clientY]});
  e.target.classList.toggle("hit");
  document.getElementById("field").focus();
});
</script>`

// noCursor asks for every encoding but the Cursor pseudo-encoding, so the
// server draws the pointer into the frame.
var noCursor = []rfb.Encoding{rfb.EncZRLE, rfb.EncCopyRect, rfb.EncRaw, rfb.EncDesktopSize, rfb.EncExtendedDesktopSize, rfb.EncLastRect}

type screenReceipt struct {
	Platform      gvx.Platform `json:"platform"`
	SettleQuietMS float64      `json:"settle_quiet_ms"`
	SettleLimitMS float64      `json:"settle_limit_ms"`
	// SettleMS times each settled screenshot: after the click, after the
	// control wait, then after each keystroke.
	SettleMS    []float64 `json:"settle_after_action_ms"`
	MaxSettleMS float64   `json:"threshold_settle_ms"`
	// InputMS times each keystroke to the first update that changes the text
	// field, FieldRect in desktop pixels. ControlChanged reports a change
	// there in the same wait with no key sent, which would make those times
	// meaningless.
	FieldRect [4]int    `json:"field_rect"`
	InputMS   []float64 `json:"input_visible_ms"`
	// KeydownMS and FrameCallbackMS time each keystroke, on the wall clock
	// host and guest share, to the page's keydown handler and to the first
	// animation frame callback after the field changed. The rest of InputMS
	// is Chromium painting and the frame's way back through Xvnc and RFB.
	KeydownMS       []float64 `json:"send_to_keydown_ms"`
	FrameCallbackMS []float64 `json:"send_to_frame_callback_ms"`
	// The host side of each keystroke's RFB round trip: whether an update
	// request was outstanding when the key went out, when the server's next
	// bytes arrived, and how many updates came before the one that changed
	// the field.
	RequestPending []bool    `json:"update_request_pending_at_send"`
	FirstReadMS    []float64 `json:"send_to_first_rfb_read_ms"`
	UpdatesBefore  []int     `json:"updates_before_field_change"`
	// SlowKeydowns are the page's Event Timing entries for keydowns whose
	// next frame was presented 16 ms or more after the event.
	SlowKeydowns   []slowKeydown `json:"slow_keydowns"`
	MaxInputMS     float64       `json:"threshold_input_ms"`
	ControlChanged bool          `json:"control_frame_changed_without_input"`
	Typed          string        `json:"typed"`
	ReadBack       string        `json:"read_back_over_cdp"`
	// ClickAt is where the RFB client clicked, PointerAt where X put the
	// pointer, and ClickEvents the clicks the page's widget saw over CDP,
	// with the coordinates Chromium gave them.
	ClickAt     [2]int      `json:"click_at"`
	PointerAt   [2]int      `json:"x_pointer_at"`
	ClickEvents []pageClick `json:"click_events"`
	ClickLanded bool        `json:"click_landed"`
}

type pageClick struct {
	Screen [2]int `json:"screen"`
	Client [2]int `json:"client"`
}

// slowKeydown times one keystroke from its send to the event in the page and
// to Chromium's presentation of the frame after it.
type slowKeydown struct {
	Key         int     `json:"keystroke"`
	EventMS     float64 `json:"send_to_event_ms"`
	PresentedMS float64 `json:"send_to_presented_ms"`
}

// screen drives the desktop over the owned RFB client, as the agent will:
// a click on a page widget, then keystrokes into the field it focuses.
func (w *wave0) screen(ctx context.Context, comp *gvx.Computer) {
	w.t.Helper()

	rec := &screenReceipt{
		Platform:      w.cfg.Platform,
		SettleQuietMS: ms(settleQuiet),
		SettleLimitMS: ms(settleLimit),
		MaxSettleMS:   ms(maxSettle),
		MaxInputMS:    ms(maxInputLatency),
	}
	defer w.writeReceipt("screen", rec)

	page := w.openPage(ctx, comp)
	defer page.close()

	w.navigate(ctx, page, parentOrigin+"/screen.html")

	watch := &frameWatch{}
	tap := &wireTap{}

	client, err := dialScreen(ctx, comp, rfb.Config{Password: w.cfg.VNCPassword, Encodings: noCursor, OnEvent: watch.onEvent}, tap)
	if err != nil {
		w.t.Fatalf("RFB: %v", err)
	}
	defer client.Close()

	watch.attach(client)

	s := &screenSession{w: w, comp: comp, client: client, page: page, watch: watch, tap: tap, rec: rec}
	frame := s.click(ctx)
	s.locateField(ctx)
	s.typeKeys(ctx, s.control(ctx, frame))

	if err := w.evaluate(ctx, page, `document.getElementById("field").value`, &rec.ReadBack); err != nil {
		w.t.Fatal(err)
	}

	if rec.ReadBack != rec.Typed || rec.ControlChanged || !rec.ClickLanded {
		w.t.Errorf("screen path: typed %q, read back %q; control changed %v; click at %v, pointer at %v, page saw %v",
			rec.Typed, rec.ReadBack, rec.ControlChanged, rec.ClickAt, rec.PointerAt, rec.ClickEvents)
	}

	if slices.Max(rec.SettleMS) > rec.MaxSettleMS || slices.Max(rec.InputMS) > rec.MaxInputMS {
		w.t.Errorf("screen path over its bounds: settle %v ms (bound %v), input %v ms (bound %v)",
			rec.SettleMS, rec.MaxSettleMS, rec.InputMS, rec.MaxInputMS)
	}
}

// screenSession is one RFB connection to the desktop, the CDP page that
// shows the screen page, and the receipt they fill.
type screenSession struct {
	w      *wave0
	comp   *gvx.Computer
	client *rfb.Client
	page   *cdpClient
	watch  *frameWatch
	tap    *wireTap
	rec    *screenReceipt
	field  image.Rectangle // the text field in desktop pixels
}

// click presses the left button in the middle of the Chromium window and
// returns the settled frame after it.
func (s *screenSession) click(ctx context.Context) *image.RGBA {
	s.w.t.Helper()

	err := s.w.evaluate(ctx, s.page, `[Math.round(screenX + outerWidth / 2), Math.round(screenY + outerHeight / 2)]`, &s.rec.ClickAt)
	if err != nil {
		s.w.t.Fatal(err)
	}

	x, y := s.rec.ClickAt[0], s.rec.ClickAt[1]
	for _, buttons := range []uint8{0, rfb.ButtonLeft, 0} {
		if err := s.client.Pointer(buttons, x, y); err != nil {
			s.w.t.Fatal(err)
		}
	}

	frame := s.settle(ctx)

	pollCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	_ = pollUntil(pollCtx, func() bool {
		return s.w.evaluate(pollCtx, s.page, "clicks", &s.rec.ClickEvents) == nil && len(s.rec.ClickEvents) > 0
	})

	s.rec.PointerAt = s.pointer(ctx)
	s.rec.ClickLanded = len(s.rec.ClickEvents) == 1 && s.rec.PointerAt == s.rec.ClickAt

	return frame
}

// locateField finds the text field in desktop pixels: the click ties a
// desktop pixel to a viewport pixel, which places the viewport.
func (s *screenSession) locateField(ctx context.Context) {
	s.w.t.Helper()

	if len(s.rec.ClickEvents) == 0 {
		s.w.t.Fatal("the page saw no click, so the text field cannot be placed")
	}

	var r [4]float64

	err := s.w.evaluate(ctx, s.page, `(() => { const r = document.getElementById("field").getBoundingClientRect(); return [r.left, r.top, r.right, r.bottom]; })()`, &r)
	if err != nil {
		s.w.t.Fatal(err)
	}

	client := s.rec.ClickEvents[0].Client
	origin := image.Pt(s.rec.PointerAt[0]-client[0], s.rec.PointerAt[1]-client[1])
	s.field = image.Rect(int(r[0]), int(r[1]), int(math.Ceil(r[2])), int(math.Ceil(r[3]))).Add(origin)
	s.rec.FieldRect = [4]int{s.field.Min.X, s.field.Min.Y, s.field.Max.X, s.field.Max.Y}
}

// pointer asks the X server where the pointer is.
func (s *screenSession) pointer(ctx context.Context) [2]int {
	s.w.t.Helper()

	var at [2]int

	out := s.w.run(ctx, s.comp, "ubuntu", "env", "DISPLAY=:1", "xdotool", "getmouselocation", "--shell")
	for line := range strings.Lines(out) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")

		n, err := strconv.Atoi(value)
		switch {
		case key == "X" && err == nil:
			at[0] = n
		case key == "Y" && err == nil:
			at[1] = n
		}
	}

	return at
}

// control waits as typeKeys does, with no key sent, and returns the frame it
// ends on.
func (s *screenSession) control(ctx context.Context, frame *image.RGBA) *image.RGBA {
	s.w.t.Helper()

	_, s.rec.ControlChanged = awaitChange(s.watch.arm(frame, s.field), time.Second)
	s.watch.disarm()

	return s.settle(ctx)
}

// typeKeys types one letter at a time and times each to the frame change.
func (s *screenSession) typeKeys(ctx context.Context, frame *image.RGBA) {
	s.w.t.Helper()

	sends := make([]time.Time, 0, keystrokes)
	changes := make([]time.Time, 0, keystrokes)

	for i := range keystrokes {
		letter := rune('a' + i)
		changed := s.watch.arm(frame, s.field)
		sent := time.Now()
		sends = append(sends, sent)

		for _, down := range []bool{true, false} {
			if err := s.client.Key(uint32(letter), down); err != nil {
				s.w.t.Fatal(err)
			}
		}

		at, ok := awaitChange(changed, 2*time.Second)
		if !ok {
			s.w.t.Fatalf("keystroke %q never changed the frame", letter)
		}

		changes = append(changes, at)
		s.rec.InputMS = append(s.rec.InputMS, ms(at.Sub(sent)))
		s.rec.Typed += string(letter)
		frame = s.settle(ctx)
	}

	s.rec.KeydownMS = s.sinceSends(ctx, "keydowns", sends)
	s.rec.FrameCallbackMS = s.sinceSends(ctx, "paints", sends)
	s.trace(ctx, sends, changes)
}

// trace fills the receipt's breakdown of each keystroke from the RFB
// timeline and the page's Event Timing entries.
func (s *screenSession) trace(ctx context.Context, sends, changes []time.Time) {
	s.w.t.Helper()

	for i, sent := range sends {
		pending, next := s.tap.around(sent)
		s.rec.RequestPending = append(s.rec.RequestPending, pending)
		s.rec.FirstReadMS = append(s.rec.FirstReadMS, ms(next.Sub(sent)))
		s.rec.UpdatesBefore = append(s.rec.UpdatesBefore, s.watch.updatesBetween(sent, changes[i]))
	}

	var entries [][2]float64
	if err := s.w.evaluate(ctx, s.page, "slowKeydowns", &entries); err != nil {
		s.w.t.Fatal(err)
	}

	// Host and page clocks differ by a few milliseconds, so an event belongs
	// to the nearest send rather than the last one before it.
	sentMS := func(i int) float64 { return float64(sends[i].UnixMicro()) / 1000 }

	for _, e := range entries {
		start, key := e[0], 0

		for i := range sends {
			if math.Abs(start-sentMS(i)) < math.Abs(start-sentMS(key)) {
				key = i
			}
		}

		s.rec.SlowKeydowns = append(s.rec.SlowKeydowns, slowKeydown{Key: key, EventMS: start - sentMS(key), PresentedMS: start + e[1] - sentMS(key)})
	}
}

// sinceSends reads a page array of wall-clock milliseconds, one per
// keystroke, and returns each less the time its key was sent.
func (s *screenSession) sinceSends(ctx context.Context, array string, sends []time.Time) []float64 {
	s.w.t.Helper()

	var stamps []float64
	if err := s.w.evaluate(ctx, s.page, array, &stamps); err != nil {
		s.w.t.Fatal(err)
	}

	since := make([]float64, 0, len(sends))
	for i, at := range stamps[:min(len(stamps), len(sends))] {
		since = append(since, at-float64(sends[i].UnixMicro())/1000)
	}

	return since
}

// awaitChange waits up to limit for the time a frameWatch reports.
func awaitChange(changed <-chan time.Time, limit time.Duration) (time.Time, bool) {
	timer := time.NewTimer(limit)
	defer timer.Stop()

	select {
	case at := <-changed:
		return at, true
	case <-timer.C:
		return time.Time{}, false
	}
}

// settle takes a screenshot by the settle rule and records how long it took.
func (s *screenSession) settle(ctx context.Context) *image.RGBA {
	s.w.t.Helper()

	start := time.Now()

	frame, err := s.client.Settle(ctx, settleQuiet, settleLimit)
	if err != nil {
		s.w.t.Fatalf("Settle: %v", err)
	}

	s.rec.SettleMS = append(s.rec.SettleMS, ms(time.Since(start)))

	return frame
}

// evaluate runs a JavaScript expression in the page and decodes its value.
func (w *wave0) evaluate(ctx context.Context, page *cdpClient, expr string, out any) error {
	var result struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
	}

	if err := page.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &result); err != nil {
		return err
	}

	return json.Unmarshal(result.Result.Value, out)
}

// frameWatch reports when an update first makes a region of the frame
// differ from the baseline it was armed with.
type frameWatch struct {
	mu sync.Mutex
	// +checklocks:mu
	client *rfb.Client
	// +checklocks:mu
	base *image.RGBA // nil while disarmed
	// +checklocks:mu
	region image.Rectangle
	// +checklocks:mu
	changed chan time.Time
	// +checklocks:mu
	updates []time.Time // when each update that painted something arrived
}

func (f *frameWatch) attach(client *rfb.Client) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.client = client
}

// arm starts watching region for a change against base; the channel gets
// the time of the update that makes it.
func (f *frameWatch) arm(base *image.RGBA, region image.Rectangle) <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.base = base
	f.region = region.Intersect(base.Rect)
	f.changed = make(chan time.Time, 1)

	return f.changed
}

func (f *frameWatch) disarm() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.base = nil
}

func (f *frameWatch) onEvent(ev rfb.Event) {
	up, ok := ev.(rfb.Update)
	if !ok {
		return
	}

	at := time.Now()

	f.mu.Lock()
	defer f.mu.Unlock()

	f.updates = append(f.updates, at)
	base, region := f.base, f.region
	if base == nil || f.client == nil {
		return
	}

	frame := f.client.Snapshot()
	if slices.ContainsFunc(up.Rects, func(r image.Rectangle) bool { return differs(base, frame, r.Intersect(region)) }) {
		f.base = nil
		f.changed <- at
	}
}

// updatesBetween counts the updates that arrived at or after from and before
// to.
func (f *frameWatch) updatesBetween(from, to time.Time) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0

	for _, at := range f.updates {
		if !at.Before(from) && at.Before(to) {
			n++
		}
	}

	return n
}

// wireTap timestamps the host side of an RFB stream: each
// FramebufferUpdateRequest the client writes (it writes every message whole)
// and each read that returns server bytes.
type wireTap struct {
	io.ReadWriteCloser
	mu sync.Mutex
	// +checklocks:mu
	requests []time.Time
	// +checklocks:mu
	reads []time.Time
}

// updateRequest is the message type of FramebufferUpdateRequest (RFC 6143
// section 7.5.3).
const updateRequest = 3

func (w *wireTap) Read(p []byte) (int, error) {
	n, err := w.ReadWriteCloser.Read(p)
	if n > 0 {
		w.mu.Lock()
		w.reads = append(w.reads, time.Now())
		w.mu.Unlock()
	}

	return n, err
}

func (w *wireTap) Write(p []byte) (int, error) {
	if len(p) > 0 && p[0] == updateRequest {
		w.mu.Lock()
		w.requests = append(w.requests, time.Now())
		w.mu.Unlock()
	}

	return w.ReadWriteCloser.Write(p)
}

// around reports whether, at t, a request written after the last server
// bytes was still unanswered, and when the first server bytes after t came.
func (w *wireTap) around(t time.Time) (pending bool, next time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()

	read, _ := slices.BinarySearchFunc(w.reads, t, time.Time.Compare)
	request, _ := slices.BinarySearchFunc(w.requests, t, time.Time.Compare)

	if read < len(w.reads) {
		next = w.reads[read]
	}

	return request > 0 && (read == 0 || w.requests[request-1].After(w.reads[read-1])), next
}

// differs reports whether a and b, frames of one size, differ inside r, which
// lies within them.
func differs(a, b *image.RGBA, r image.Rectangle) bool {
	row := r.Dx() * 4

	for y := r.Min.Y; y < r.Max.Y; y++ {
		off := a.PixOffset(r.Min.X, y)
		if !bytes.Equal(a.Pix[off:off+row], b.Pix[off:off+row]) {
			return true
		}
	}

	return false
}
