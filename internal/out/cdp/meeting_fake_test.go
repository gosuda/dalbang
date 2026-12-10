package cdp_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"sync"
	"testing"

	"gosuda.org/dalbang/internal/out/cdp"
)

// meetingID is the target the fake opens for a join.
const meetingID = "meeting"

// fakeMeetingPage answers the steps the adapter runs in a meeting tab the
// way a Google Meet page in the state the test sets would, and records what
// the adapter did to it.
type fakeMeetingPage struct {
	mu sync.Mutex
	// state is the screen shown: "prejoin", "lobby", "incall", "refused",
	// or "" for one no table knows.
	// +checklocks:mu
	state string
	// afterJoin is the screen the join control leads to.
	// +checklocks:mu
	afterJoin string
	// +checklocks:mu
	camera, mic, captions bool
	// lines are what the captions step answers, as the page script would.
	// +checklocks:mu
	lines []map[string]any
	// +checklocks:mu
	kept int
	// methods are the DevTools methods the adapter sent, in order, and
	// pressed the controls it clicked.
	// +checklocks:mu
	methods, pressed []string
	// worlds are the sessions whose page holds the meeting world.
	// +checklocks:mu
	worlds map[string]bool
	// refuseStep makes the browser refuse the next step, as it does when
	// the document the world was made in has just gone.
	// +checklocks:mu
	refuseStep bool
	// askOnClose makes the page ask "Leave site?" when it is closed; it
	// closes once the dialog is accepted.
	// +checklocks:mu
	askOnClose bool
}

// newFakeMeeting is a fake Chrome whose front page is not a meeting, with
// page answering every step in a tab a join opens.
func newFakeMeeting(t *testing.T, page *fakeMeetingPage) *fakeChrome {
	t.Helper()

	page.mu.Lock()
	page.worlds = map[string]bool{}
	page.mu.Unlock()

	fc := newFakeChrome(t, frontPage())

	for _, method := range []string{
		"Browser.setPermission", "Target.createTarget", "Page.createIsolatedWorld", "Runtime.enable",
		"Runtime.callFunctionOn", "Target.closeTarget", "Target.attachToTarget", "Page.navigate",
		"Page.handleJavaScriptDialog",
	} {
		fc.on(method, func(d *devtools, cmd command) {
			page.note(cmd.Method)
			page.answer(fc, d, cmd)
		})
	}

	return fc
}

func (p *fakeMeetingPage) note(method string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.methods = append(p.methods, method)
}

// sent is how many times the adapter sent method.
func (p *fakeMeetingPage) sent(method string) int {
	p.mu.Lock()
	defer p.mu.Unlock()

	n := 0
	for _, m := range p.methods {
		if m == method {
			n++
		}
	}

	return n
}

func (p *fakeMeetingPage) history() (methods, pressed []string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.methods), slices.Clone(p.pressed)
}

func (p *fakeMeetingPage) answer(fc *fakeChrome, d *devtools, cmd command) {
	switch cmd.Method {
	case "Browser.setPermission":
		d.reply(cmd, struct{}{})
	case "Target.createTarget":
		fc.mu.Lock()
		fc.pages = append(fc.pages, &fakePage{id: meetingID, kind: "page", url: "about:blank"})
		fc.mu.Unlock()
		d.reply(cmd, map[string]string{"targetId": meetingID})
	case "Page.createIsolatedWorld":
		p.mu.Lock()
		p.worlds[cmd.SessionID] = true
		p.mu.Unlock()
		d.reply(cmd, map[string]int{"executionContextId": 500})
	case "Runtime.enable":
		p.reportContexts(d, cmd)
	case "Runtime.callFunctionOn":
		p.mu.Lock()
		refuse := p.refuseStep
		p.refuseStep = false
		p.mu.Unlock()

		if refuse {
			d.fail(cmd, -32000, "Cannot find context with specified id")

			return
		}

		d.reply(cmd, map[string]any{"result": map[string]any{"type": "object", "value": p.run(cmd)}})
	case "Target.closeTarget", "Page.handleJavaScriptDialog":
		p.close(fc, d, cmd)
	default:
		chromeLike(d, cmd)
	}
}

// reportContexts announces the page's own context and, once a join made it,
// the meeting world, then answers.
func (p *fakeMeetingPage) reportContexts(d *devtools, cmd command) {
	frame := strings.TrimPrefix(cmd.SessionID, "session-")
	d.event(cmd.SessionID, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{
		"id": 1, "origin": "https://meet.google.com", "name": "", "uniqueId": "u1",
		"auxData": map[string]any{"isDefault": true, "type": "default", "frameId": frame},
	}})

	p.mu.Lock()
	world := p.worlds[cmd.SessionID]
	p.mu.Unlock()

	if world {
		d.event(cmd.SessionID, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{
			"id": 500, "origin": "https://meet.google.com", "name": cdp.MeetingWorld, "uniqueId": "u500",
			"auxData": map[string]any{"isDefault": false, "type": "isolated", "frameId": frame},
		}})
	}

	d.reply(cmd, struct{}{})
}

// close answers Target.closeTarget, and Page.handleJavaScriptDialog for
// the dialog a page that askOnClose opens instead of closing. The tab
// closes on the close, or on the dialog's accept.
func (p *fakeMeetingPage) close(fc *fakeChrome, d *devtools, cmd command) {
	var params struct {
		Accept bool `json:"accept"`
	}

	_ = json.Unmarshal(cmd.Params, &params)

	p.mu.Lock()
	ask := p.askOnClose
	p.mu.Unlock()

	d.reply(cmd, struct{}{})

	switch {
	case cmd.Method == "Target.closeTarget" && ask:
		d.event("session-"+meetingID, "Page.javascriptDialogOpening", map[string]any{
			"url": "https://meet.google.com/", "frameId": meetingID, "message": "", "type": "beforeunload", "hasBrowserHandler": false,
		})
	case cmd.Method == "Target.closeTarget" || params.Accept:
		fc.mu.Lock()
		fc.pages = slices.DeleteFunc(fc.pages, func(page *fakePage) bool { return page.id == meetingID })
		fc.mu.Unlock()

		d.event("", "Target.detachedFromTarget", map[string]string{"sessionId": "session-" + meetingID, "targetId": meetingID})
	}
}

// step is the argument the adapter passes the page script.
type step struct {
	Op string `json:"op"`
	At []struct {
		Selector string `json:"selector"`
		Text     string `json:"text"`
	} `json:"at"`
	Name  string `json:"name"`
	After int    `json:"after"`
}

// run answers one step as the page script would on the Google Meet page.
func (p *fakeMeetingPage) run(cmd command) any {
	var params struct {
		Arguments []struct {
			Value jsontext.Value `json:"value"`
		} `json:"arguments"`
	}

	var s step
	if json.Unmarshal(cmd.Params, &params) != nil || len(params.Arguments) != 1 || json.Unmarshal(params.Arguments[0].Value, &s) != nil {
		return nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	switch s.Op {
	case "probe":
		return map[string]bool{
			"refused": p.state == "refused", "inCall": p.state == "incall", "lobby": p.state == "lobby",
			"prejoin": p.state == "prejoin", "captions": p.captions,
		}
	case "name":
		return map[string]any{"count": 1, "value": s.Name}
	case "read":
		return map[string]any{"count": 1, "value": p.deviceLabel(s.At[0].Selector)}
	case "click":
		return p.press(s)
	case "captions":
		return p.captionsAfter(s.After)
	default:
		return nil
	}
}

// captionsAfter is the page's lines after line after.
//
// +checklocks:p.mu
func (p *fakeMeetingPage) captionsAfter(after int) map[string]any {
	lines := []map[string]any{}

	for _, l := range p.lines {
		if l["seq"].(int) > after {
			lines = append(lines, l)
		}
	}

	return map[string]any{"kept": p.kept, "lines": lines}
}

// deviceLabel is the aria-label of the device control selector names.
//
// +checklocks:p.mu
func (p *fakeMeetingPage) deviceLabel(selector string) string {
	device, on := "camera", p.camera
	if strings.Contains(selector, "microphone") {
		device, on = "microphone", p.mic
	}

	if on {
		return "Turn off " + device
	}

	return "Turn on " + device
}

// press clicks the control s names and returns how many there are.
//
// +checklocks:p.mu
func (p *fakeMeetingPage) press(s step) int {
	at := s.At[0]

	switch {
	case at.Text == "Ask to join":
		p.pressed = append(p.pressed, "join")
		p.state = p.afterJoin
	case strings.Contains(at.Selector, "camera"):
		p.pressed = append(p.pressed, "camera")
		p.camera = !p.camera
	case strings.Contains(at.Selector, "microphone"):
		p.pressed = append(p.pressed, "microphone")
		p.mic = !p.mic
	case strings.Contains(at.Selector, "captions"):
		p.pressed = append(p.pressed, "captions")
		p.captions = true
	default:
		return 0
	}

	return 1
}
