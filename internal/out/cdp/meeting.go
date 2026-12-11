package cdp

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	cdproto "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"

	"gosuda.org/dalbang/internal/port"
)

const (
	// admitTimeout bounds the wait to be let in: a meeting that has not let
	// the bot in by then did not admit it.
	admitTimeout = 5 * time.Minute
	// settleTimeout bounds how long the page may show no state its table
	// knows, while it loads or changes screens, and how long a control a
	// step needs may take to show.
	settleTimeout = 30 * time.Second
	// pollInterval is how often a wait reads the page.
	pollInterval = 500 * time.Millisecond
	// closeTimeout bounds closing the meeting tab.
	closeTimeout = 10 * time.Second
	// meetingWorld names the isolated world of the meeting tab. Only a join
	// makes one, so it marks the tab a join opened.
	meetingWorld = "dalbang-meeting"
	// The caps of the captions: the lines one read returns, the lines the
	// page keeps, and the characters of speakers and texts together that one
	// read returns: Chrome sends each outside ASCII as six bytes, so a read
	// stays within readLimit.
	maxCaptionsRead   = 200
	keptCaptions      = 5000
	captionReadBudget = 1 << 20
)

var (
	// ErrMeetingPage means the meeting page showed no state its platform's
	// table knows for settleTimeout, or a control a step needs was missing,
	// not one, or read neither on nor off.
	ErrMeetingPage = errors.New("cdp: the meeting page is in a state the adapter does not know")
	// ErrCaptionsLost means the page no longer keeps lines after the one a
	// read asked for: more than keptCaptions lines came since.
	ErrCaptionsLost = errors.New("cdp: the meeting page dropped caption lines before they were read")
)

// DialMeeting connects to the browser the way DialBrowser does, but the
// connection lasts until Close, so a join that ctx cuts short still
// closes its tab on it. It implements port.MeetingDialer.
func (Dialer) DialMeeting(ctx context.Context, guest port.GuestDialer) (port.Meeting, error) {
	b, err := dial(ctx, context.WithoutCancel(ctx), guest)
	if err != nil {
		return nil, err
	}

	return &meeting{b: b}, nil
}

// meeting is the meeting side of one DevTools connection. It implements
// port.Meeting. It keeps nothing of its own: the meeting tab is the one
// whose main frame holds the meeting world, and the world keeps the
// captions, so a later connection finds both.
type meeting struct {
	b *browser
}

// JoinMeeting opens address in a background tab of its own. The browser
// tool works on the tab in front, so neither it nor a fill reaches the
// meeting tab while it stays in the background; a person who brings it to
// the front on the screen can change that. Before the tab opens, every page
// is denied the camera and the microphone. A join that fails closes its
// tab.
func (m *meeting) JoinMeeting(ctx context.Context, address, name string) error {
	platform, ok := port.MeetingPlatformOf(address)

	u, err := url.Parse(address)
	if !ok || err != nil {
		return &port.InvalidError{Field: "url", Reason: "must be an https link to a Google Meet, Microsoft Teams or Zoom meeting"}
	}

	if err := checkDisplayName(name); err != nil {
		return err
	}

	switch t, err := m.find(ctx); {
	case err == nil:
		m.b.detach(ctx, t)

		return fmt.Errorf("cdp: the browser is in a meeting already: %w", port.ErrConflict)
	case !errors.Is(err, port.ErrNotFound):
		return err
	}

	if err := denyDevices(ctx, session{conn: m.b.conn}); err != nil {
		return err
	}

	t, err := m.open(ctx)
	if err != nil {
		return err
	}

	j := &joining{t: t, p: meetingPages[platform]}
	if err := j.join(ctx, joinAddress(platform, u), name); err != nil {
		return errors.Join(err, m.close(context.WithoutCancel(ctx), t))
	}

	m.b.detach(ctx, t)

	return nil
}

// captionRead is what the captions step returns: the number of the oldest
// line the page keeps, and the lines asked for.
type captionRead struct {
	Kept  int `json:"kept"`
	Lines []struct {
		Seq        int    `json:"seq"`
		Speaker    string `json:"speaker"`
		Text       string `json:"text"`
		SpeakerCut bool   `json:"speakerCut"`
		TextCut    bool   `json:"textCut"`
		At         int64  `json:"at"`
	} `json:"lines"`
}

// Captions returns the finished lines after line after, at most
// maxCaptionsRead, numbered on from it without a gap, and the meeting tab
// they were read from. It cuts no speaker or text before
// port.MaxCaptionReadBytes, which holds what a task is shown of a line and
// the margin the scrubber needs past it, and a cut it makes it flags.
// Fewer lines than are finished come back when their speakers and texts
// would make a read too large; the next read goes on from the last.
func (m *meeting) Captions(ctx context.Context, after int) (port.CaptionRead, error) {
	if after < 0 {
		return port.CaptionRead{}, &port.InvalidError{Field: "after", Reason: "must be 0 or more"}
	}

	t, err := m.find(ctx)
	if err != nil {
		return port.CaptionRead{}, err
	}

	defer m.b.detach(ctx, t)

	var read *captionRead
	if err := t.run(ctx, scriptRequest{Op: "captions", After: after, Max: maxCaptionsRead}, &read); err != nil {
		return port.CaptionRead{}, err
	}

	switch {
	case read == nil:
		return port.CaptionRead{}, fmt.Errorf("%w: the meeting world does not watch the captions", ErrProtocol)
	case read.Kept > after+1:
		return port.CaptionRead{}, fmt.Errorf("%w: the oldest line kept is %d", ErrCaptionsLost, read.Kept)
	case len(read.Lines) > maxCaptionsRead:
		return port.CaptionRead{}, fmt.Errorf("%w: %d caption lines in one read", ErrProtocol, len(read.Lines))
	}

	lines := make([]port.Caption, 0, len(read.Lines))

	for i, l := range read.Lines {
		if l.Seq != after+1+i {
			return port.CaptionRead{}, fmt.Errorf("%w: caption line %d where %d was due", ErrProtocol, l.Seq, after+1+i)
		}

		line := port.Caption{Seq: l.Seq, At: time.UnixMilli(l.At)}
		line.Speaker, line.SpeakerCut = keepCaption(l.Speaker, l.SpeakerCut)
		line.Text, line.TextCut = keepCaption(l.Text, l.TextCut)
		lines = append(lines, line)
	}

	return port.CaptionRead{Tab: port.TabID(t.id), Lines: lines}, nil
}

// keepCaption returns s cut to port.MaxCaptionReadBytes at a character, and
// whether it is cut: by the page, as cut says, or here.
func keepCaption(s string, cut bool) (port.UntrustedText, bool) {
	return port.UntrustedText(truncateUTF8(s, port.MaxCaptionReadBytes)), cut || len(s) > port.MaxCaptionReadBytes
}

// LeaveMeeting closes the meeting tab, which leaves the meeting.
func (m *meeting) LeaveMeeting(ctx context.Context) error {
	t, err := m.find(ctx)
	if err != nil {
		return err
	}

	return m.close(ctx, t)
}

// Close ends the connection; the meeting tab stays.
func (m *meeting) Close() error {
	return m.b.Close()
}

// checkDisplayName accepts one line of 1 to port.MaxMeetingNameRunes
// characters.
func checkDisplayName(name string) error {
	if strings.TrimSpace(name) == "" || !utf8.ValidString(name) ||
		utf8.RuneCountInString(name) > port.MaxMeetingNameRunes || strings.ContainsFunc(name, unicode.IsControl) {
		return &port.InvalidError{Field: "name", Reason: fmt.Sprintf("must be one line of 1 to %d characters", port.MaxMeetingNameRunes)}
	}

	return nil
}

// denyDevices denies every page the camera and the microphone. The guest
// has neither and a meeting runs captions-only, so this costs nothing, and
// no click on a page's device control can turn one on.
func denyDevices(ctx context.Context, root session) error {
	for _, device := range []string{"camera", "microphone"} {
		if _, err := cdproto.Call(ctx, root, cdpbrowser.SetPermission, cdpbrowser.SetPermissionParams{
			Permission: &cdpbrowser.PermissionDescriptor{Name: device},
			Setting:    cdpbrowser.PermissionSettingDenied,
		}); err != nil {
			return err
		}
	}

	return nil
}

// open creates a background tab and attaches to it.
func (m *meeting) open(ctx context.Context) (*tab, error) {
	root := session{conn: m.b.conn}

	created, err := cdproto.Call(ctx, root, target.CreateTarget, target.CreateTargetParams{URL: "about:blank", Background: new(true)})
	if err != nil {
		return nil, err
	}

	t, err := m.attach(ctx, created.TargetID)
	if err != nil {
		_, closeErr := cdproto.Call(context.WithoutCancel(ctx), root, target.CloseTarget, target.CloseTargetParams(created))

		return nil, errors.Join(err, closeErr)
	}

	return t, nil
}

// attach opens a flat session to the page id, without a world of its own.
func (m *meeting) attach(ctx context.Context, id target.ID) (*tab, error) {
	root := session{conn: m.b.conn}

	attached, err := cdproto.Call(ctx, root, target.AttachToTarget, target.AttachToTargetParams{TargetID: id, Flatten: new(true)})
	if err != nil {
		return nil, err
	}

	return &tab{root: root, session: session{conn: m.b.conn, id: attached.SessionID}, id: id}, nil
}

// find attaches to the meeting tab: the one page whose main frame holds the
// meeting world. It runs nothing in the pages it looks at.
func (m *meeting) find(ctx context.Context) (*tab, error) {
	if err := m.b.conn.failure(); err != nil {
		return nil, err
	}

	var targets []struct {
		ID   target.ID `json:"id"`
		Type string    `json:"type"`
	}

	if err := getJSON(ctx, m.b.transport, "/json/list", &targets); err != nil {
		return nil, err
	}

	var found []*tab

	for _, listed := range targets {
		if listed.Type != "page" {
			continue
		}

		t, err := m.meetingTab(ctx, listed.ID)
		if err != nil {
			m.detachAll(ctx, found)

			return nil, err
		}

		if t != nil {
			found = append(found, t)
		}
	}

	switch len(found) {
	case 0:
		return nil, fmt.Errorf("cdp: the browser is in no meeting: %w", port.ErrNotFound)
	case 1:
		return found[0], nil
	default:
		m.detachAll(ctx, found)

		return nil, fmt.Errorf("cdp: %d tabs are in a meeting: %w", len(found), port.ErrConflict)
	}
}

// meetingTab attaches to the page id when its main frame holds the meeting
// world, and returns nil when it does not.
func (m *meeting) meetingTab(ctx context.Context, id target.ID) (*tab, error) {
	t, err := m.attach(ctx, id)
	if err != nil {
		return nil, err
	}

	if t.world, err = meetingWorldOf(ctx, t); err != nil || t.world == 0 {
		m.b.detach(ctx, t)

		return nil, err
	}

	return t, nil
}

func (m *meeting) detachAll(ctx context.Context, tabs []*tab) {
	for _, t := range tabs {
		m.b.detach(ctx, t)
	}
}

// meetingWorldOf returns the meeting world of t's main frame, 0 when it has
// none. Runtime.enable reports every context the page has before it
// answers.
func meetingWorldOf(ctx context.Context, t *tab) (runtime.ExecutionContextID, error) {
	created, unsubscribe := t.session.Subscribe(runtime.ExecutionContextCreated.Method)
	defer unsubscribe()

	if _, err := cdproto.Call(ctx, t.session, runtime.Enable, cdproto.Empty{}); err != nil {
		return 0, err
	}

	for {
		select {
		case raw, ok := <-created:
			if !ok {
				return 0, t.eventsLost()
			}

			if world, err := meetingContext(raw, t.id); err != nil || world != 0 {
				return world, err
			}
		default:
			return 0, nil
		}
	}
}

// meetingContext returns the context raw announces when it is the meeting
// world of frame, 0 when it is another.
func meetingContext(raw jsontext.Value, frame target.ID) (runtime.ExecutionContextID, error) {
	var ev runtime.EventExecutionContextCreated
	if err := json.Unmarshal(raw, &ev, decodeOptions); err != nil || ev.Context == nil {
		return 0, fmt.Errorf("%w: Runtime.executionContextCreated", ErrProtocol)
	}

	var aux struct {
		FrameID cdproto.FrameID `json:"frameId"`
		Type    string          `json:"type"`
	}

	if ev.Context.Name != meetingWorld {
		return 0, nil
	}

	if err := json.Unmarshal(ev.Context.AuxData, &aux, decodeOptions); err != nil {
		return 0, fmt.Errorf("%w: the auxData of Runtime.executionContextCreated: %w", ErrProtocol, err)
	}

	if aux.Type != "isolated" || aux.FrameID != cdproto.FrameID(frame) {
		return 0, nil
	}

	return ev.Context.ID, nil
}

// close closes t's tab and waits, at most closeTimeout, until it is gone.
// A dialog the page opens on its way out, such as "Leave site?", is
// accepted.
func (m *meeting) close(ctx context.Context, t *tab) error {
	ctx, cancel := context.WithTimeoutCause(ctx, closeTimeout,
		fmt.Errorf("cdp: the meeting tab did not close within %v: %w", closeTimeout, context.DeadlineExceeded))
	defer cancel()

	detached, undetached := t.root.Subscribe(target.DetachedFromTarget.Method)
	defer undetached()

	dialogs, undialogs := t.session.Subscribe(page.JavascriptDialogOpening.Method)
	defer undialogs()

	if _, err := cdproto.Call(ctx, t.session, page.Enable, page.EnableParams{}); err != nil {
		return err
	}

	if _, err := cdproto.Call(ctx, t.root, target.CloseTarget, target.CloseTargetParams{TargetID: t.id}); err != nil {
		return err
	}

	return awaitClosed(ctx, t, detached, dialogs)
}

// awaitClosed waits until t's session ends, accepting each dialog the page
// opens meanwhile.
func awaitClosed(ctx context.Context, t *tab, detached, dialogs <-chan jsontext.Value) error {
	for {
		var err error

		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case _, ok := <-dialogs:
			err = acceptDialog(ctx, t, ok)
		case raw, ok := <-detached:
			var gone bool
			if gone, err = closed(t, raw, ok); gone {
				return nil
			}
		}

		if err != nil {
			return err
		}
	}
}

// acceptDialog accepts the dialog an event announced, ok false when the
// subscription ended instead.
func acceptDialog(ctx context.Context, t *tab, ok bool) error {
	if !ok {
		return t.eventsLost()
	}

	_, err := cdproto.Call(ctx, t.session, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: true})

	return err
}

// closed reports whether raw, a Target.detachedFromTarget, ends t's
// session, ok false when the subscription ended instead.
func closed(t *tab, raw jsontext.Value, ok bool) (bool, error) {
	if !ok {
		return false, t.eventsLost()
	}

	var ev target.EventDetachedFromTarget
	if err := json.Unmarshal(raw, &ev, decodeOptions); err != nil {
		return false, fmt.Errorf("%w: Target.detachedFromTarget: %w", ErrProtocol, err)
	}

	return ev.SessionID == t.session.id, nil
}
