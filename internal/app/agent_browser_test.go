package app_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// browserStartBound is how long the browser tool waits for a browser it
// opened, as the tool promises.
const browserStartBound = 30 * time.Second

// guestBrowser is a computer's browser that serves its DevTools startsIn
// after a launch of the wrapper, or never when startsIn is negative. It is
// both the computers' Exec and the agent's BrowserDialer.
type guestBrowser struct {
	mu sync.Mutex
	// +checklocks:mu
	startsIn time.Duration
	// +checklocks:mu
	serving bool
	// +checklocks:mu
	launches []time.Time
}

func (g *guestBrowser) exec(_ context.Context, spec port.ExecSpec) (int, error) {
	if spec.User != "" || !slices.Contains(spec.Argv, port.GuestBrowserCommand) {
		return 1, nil
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	g.launches = append(g.launches, time.Now())

	return 0, nil
}

func (g *guestBrowser) DialBrowser(context.Context, port.GuestDialer) (port.Browser, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	started := len(g.launches) > 0 && g.startsIn >= 0 && time.Since(g.launches[0]) >= g.startsIn
	if !g.serving && !started {
		return nil, errors.New("connection refused")
	}

	return frontTab{}, nil
}

func (g *guestBrowser) launched() []time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()

	return slices.Clone(g.launches)
}

// frontTab is a browser showing one page, which holds no form to fill.
type frontTab struct{}

var shownTab = port.BrowserTab{URL: "https://example.com/", Title: "Example Domain"}

func (frontTab) ActiveTab(context.Context) (port.BrowserTab, error)        { return shownTab, nil }
func (frontTab) Navigate(context.Context, string) (port.BrowserTab, error) { return shownTab, nil }
func (frontTab) ReadPage(context.Context) (port.UntrustedText, error)      { return "Example Domain", nil }

func (frontTab) FillForm(context.Context, port.FillRequest) error { return port.ErrFillTarget }
func (frontTab) Close() error                                     { return nil }

// browse runs one active_tab call of the browser tool against g and returns
// its result and how long the task took.
func browse(t *testing.T, g *guestBrowser) (port.ToolResultPart, time.Duration) {
	t.Helper()

	b := newBotsOn(t, g.exec, port.ComputerFunctions, app.Agent{Browsers: g})
	call := model.Call("call-1", "browser", map[string]string{"action": "active_tab"})
	b.model.Script(model.Calls(call), model.Text("Seen."))

	start := time.Now()
	b.post("Which page is open?")

	// The tool waits on the clock for a launched browser, so the bubble's
	// time moves a second at a time until the call has its result.
	for time.Since(start) <= 2*browserStartBound {
		synctest.Wait()

		if res, ok := lastResult(b.transcript(), call.ID); ok {
			return res, time.Since(start)
		}

		time.Sleep(time.Second)
	}

	t.Fatalf("the browser call has no result after %s", time.Since(start))

	return port.ToolResultPart{}, 0
}

// TestBrowserTool_opensTheBrowser: nothing opens the browser at boot, so
// the tool opens it once, as the desktop user, and uses it once it serves.
func TestBrowserTool_opensTheBrowser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &guestBrowser{startsIn: 3 * time.Second}

		res, _ := browse(t, g)
		if res.Failed || !strings.Contains(resultText(res), "Title: "+string(shownTab.Title)) {
			t.Errorf("the call answered %+v, want the open tab", res)
		}

		if n := len(g.launched()); n != 1 {
			t.Errorf("the browser was launched %d times, want once", n)
		}
	})
}

// TestBrowserTool_usesTheOpenBrowser: a browser that serves already is not
// launched again.
func TestBrowserTool_usesTheOpenBrowser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &guestBrowser{serving: true}

		if res, _ := browse(t, g); res.Failed {
			t.Errorf("the call failed: %s", resultText(res))
		}

		if n := len(g.launched()); n != 0 {
			t.Errorf("the browser was launched %d times, want none", n)
		}
	})
}

// TestBrowserTool_boundsTheStart: a browser that never serves fails the
// call once the start bound has passed, after a single launch.
func TestBrowserTool_boundsTheStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &guestBrowser{startsIn: -1}

		res, took := browse(t, g)
		if !res.Failed || !strings.Contains(resultText(res), "did not start") {
			t.Errorf("the call answered %+v, want a failure saying the browser did not start", res)
		}

		if n := len(g.launched()); n != 1 {
			t.Errorf("the browser was launched %d times, want once", n)
		}

		if took < browserStartBound || took > browserStartBound+time.Second {
			t.Errorf("the call took %s, want the %s bound", took, browserStartBound)
		}
	})
}
