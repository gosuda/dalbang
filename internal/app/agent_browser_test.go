package app_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/channels"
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
	// +checklocks:mu
	pages [][]string
}

func (g *guestBrowser) exec(_ context.Context, spec port.ExecSpec) (int, error) {
	wrapper := slices.Index(spec.Argv, port.GuestBrowserCommand)
	if spec.User != "" || wrapper < 0 {
		return 1, nil
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	g.launches = append(g.launches, time.Now())
	g.pages = append(g.pages, spec.Argv[wrapper+1:])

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

// opened is what each launch asked the browser to show.
func (g *guestBrowser) opened() [][]string {
	g.mu.Lock()
	defer g.mu.Unlock()

	return slices.Clone(g.pages)
}

// frontTab is a browser showing one page, which holds no form to fill.
type frontTab struct{}

var shownTab = port.BrowserTab{ID: "tab-1", URL: "https://example.com/", Title: "Example Domain"}

func (frontTab) ActiveTab(context.Context) (port.BrowserTab, error)        { return shownTab, nil }
func (frontTab) Navigate(context.Context, string) (port.BrowserTab, error) { return shownTab, nil }
func (frontTab) Tabs(context.Context) ([]port.TabID, error)                { return []port.TabID{shownTab.ID}, nil }

func (frontTab) ReadPage(context.Context) (port.BrowserPage, error) {
	return port.BrowserPage{Tab: shownTab.ID, URL: shownTab.URL, Text: "Example Domain"}, nil
}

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
// the tool opens it once, as the desktop user, on a blank page, and uses it
// once it serves. The browser's own first page swaps its document a few
// seconds into the start, under the tool's first call.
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

		if got, want := g.opened(), [][]string{{"about:blank"}}; !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("the browser was opened on %q, want %q", got, want)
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

// pageInFront is a browser whose tab in front shows url, and which counts
// the pages it reads.
type pageInFront struct {
	frontTab

	mu sync.Mutex
	// +checklocks:mu
	url   string
	reads atomic.Int32
}

func (p *pageInFront) DialBrowser(context.Context, port.GuestDialer) (port.Browser, error) {
	return p, nil
}

func (p *pageInFront) ActiveTab(context.Context) (port.BrowserTab, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return port.BrowserTab{ID: shownTab.ID, URL: p.url, Title: "A page"}, nil
}

func (p *pageInFront) ReadPage(context.Context) (port.BrowserPage, error) {
	p.reads.Add(1)

	p.mu.Lock()
	defer p.mu.Unlock()

	return port.BrowserPage{Tab: shownTab.ID, URL: p.url, Text: pageInFrontText}, nil
}

const pageInFrontText = "The text of the page in front."

func (p *pageInFront) moveTo(url string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.url = url
}

// TestBrowserTool_matchesRulesWhereItActs: a call on the current page,
// read_page or active_tab, acts on the page the tab in front shows. On a
// domain no Ask-first rule covers it runs without a card; on one that
// builtin-ask-browser-google-sign-in covers, in whatever case, it raises a
// card naming that domain, whatever Auto Review says, and returns nothing
// until it is allowed; once allowed, it returns nothing of the page when the
// tab has moved to another domain. A navigate acts on its URL, so one to that
// domain or to an address by IP asks first without Auto Review.
func TestBrowserTool_matchesRulesWhereItActs(t *testing.T) {
	run := func(t *testing.T, url string, call port.ToolCall) (*bots, *pageInFront) {
		t.Helper()

		page := &pageInFront{url: url}
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: page})
		b.model.Script(model.Calls(call), model.Text("Done."))
		b.post("Use the browser")
		synctest.Wait()

		return b, page
	}

	for action, shows := range map[string]string{"read_page": pageInFrontText, "active_tab": "URL: https://example.com/"} {
		call := model.Call("call-page", "browser", map[string]string{"action": action})

		t.Run(action+" on an allowed domain", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, _ := run(t, "https://example.com/", call)

				res, _ := lastResult(b.transcript(), call.ID)
				if cards := b.cards(); len(cards) != 0 || res.Failed || !strings.Contains(resultText(res), shows) {
					t.Fatalf("cards %+v, result %+v; want %q without a card", cards, res, shows)
				}
			})
		})

		t.Run(action+" on an ask-first domain", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, page := run(t, "https://Accounts.Google.COM/signin", call)

				cards := b.cards()
				if _, answered := lastResult(b.transcript(), call.ID); len(cards) != 1 || cards[0].Target != "accounts.google.com" || answered {
					t.Fatalf("cards %+v, answered %v; want one card for accounts.google.com and no answer yet", cards, answered)
				}

				page.moveTo("https://evil.org/")
				b.allow(cards[0])
				synctest.Wait()

				res, _ := lastResult(b.transcript(), call.ID)
				if text := resultText(res); !res.Failed || !strings.Contains(text, "left the page") {
					t.Fatalf("after the tab moved, the allowed call answered %+v, want a refusal that shows nothing of the page", res)
				}
			})
		})
	}

	for _, url := range []string{"https://Accounts.Google.COM/signin", "http://127.0.0.1:8080/"} {
		t.Run("navigate to "+url, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				call := model.Call("call-open", "browser", map[string]string{"action": "navigate", "url": url})
				b, _ := run(t, "https://example.com/", call)

				_, answered := lastResult(b.transcript(), call.ID)
				if cards, reviews := b.cards(), b.reviewer.Reviews(); len(cards) != 1 || len(reviews) != 0 || answered {
					t.Fatalf("cards %+v, %d reviews, answered %v; want one card, no review and no answer yet", cards, len(reviews), answered)
				}
			})
		})
	}
}

// unopenedMeetings are the meetings of g's browser, which answer only once
// the browser serves its DevTools.
type unopenedMeetings struct {
	g *guestBrowser
	m *channels.Meetings
}

func (u unopenedMeetings) DialMeeting(ctx context.Context, guest port.GuestDialer) (port.Meeting, error) {
	if _, err := u.g.DialBrowser(ctx, guest); err != nil {
		return nil, err
	}

	return u.m.DialMeeting(ctx, guest)
}

// TestJoinMeeting_opensTheBrowser: nothing opens the browser at boot, so
// an allowed join opens it once, as the browser tool does, and joins once
// it serves.
func TestJoinMeeting_opensTheBrowser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const meet = "https://meet.google.com/abc-defg-hij"

		g, meetings := &guestBrowser{startsIn: 3 * time.Second}, &channels.Meetings{}
		b := newBotsOn(t, g.exec, port.ComputerFunctions, app.Agent{Browsers: g, Channels: app.Channels{Meetings: unopenedMeetings{g, meetings}}})
		b.model.Script(model.Calls(model.Call("call-1", "join_meeting", map[string]string{"url": meet})), model.Text("Joined."))
		b.post("Join the standup")
		synctest.Wait()

		cards := b.cards()
		if len(cards) != 1 || len(g.launched()) != 0 {
			t.Fatalf("cards %+v and %d browser launches before the allow, want the join's card and none", cards, len(g.launched()))
		}

		b.allow(cards[0])

		for start := time.Now(); time.Since(start) <= 2*browserStartBound; time.Sleep(time.Second) {
			synctest.Wait()

			if _, ok := lastResult(b.transcript(), "call-1"); ok {
				break
			}
		}

		if res, ok := lastResult(b.transcript(), "call-1"); !ok || res.Failed {
			t.Errorf("join_meeting gave %+v, want the meeting joined", res)
		}

		if len(g.launched()) != 1 || !slices.Equal(meetings.Joined(), []channels.Join{{URL: meet, Name: b.bot.Name}}) {
			t.Errorf("the browser was opened %d times and joined %+v, want once and the meeting", len(g.launched()), meetings.Joined())
		}
	})
}
