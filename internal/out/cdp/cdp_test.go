package cdp_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/out/cdp"
	"gosuda.org/dalbang/internal/port"
)

func frontPage() *fakePage {
	return &fakePage{id: "front", kind: "page", url: "https://front.example/", title: "Front", text: "front text", visible: true}
}

// dial connects to fc and closes the Browser when the test ends.
func dial(t *testing.T, fc *fakeChrome) port.Browser {
	t.Helper()

	var dialer port.BrowserDialer = cdp.Dialer{}

	b, err := dialer.DialBrowser(t.Context(), fc)
	if err != nil {
		t.Fatalf("DialBrowser: %v", err)
	}

	t.Cleanup(func() { _ = b.Close() })

	return b
}

func activeTab(t *testing.T, b port.Browser) port.BrowserTab {
	t.Helper()

	tab, err := b.ActiveTab(t.Context())
	if err != nil {
		t.Fatalf("ActiveTab: %v", err)
	}

	return tab
}

// TestDialBrowser_staysInTheGuest: the address /json/version reports comes
// from the guest; only its path is used, and every connection goes to the
// guest's DevTools port.
func TestDialBrowser_staysInTheGuest(t *testing.T) {
	cases := []struct {
		name, reported string
		err            error
	}{
		{"a host port", "ws://127.0.0.1:1/devtools/browser/fake", nil},
		{"a host name Chrome refuses", "ws://evil.example:9222/devtools/browser/fake", nil},
		{"not a browser socket", "ws://127.0.0.1:9222/devtools/page/fake", cdp.ErrProtocol},
		{"another scheme", "wss://127.0.0.1:9222/devtools/browser/fake", cdp.ErrProtocol},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fc := newFakeChrome(t, frontPage())
				fc.reportWebSocket(tc.reported)

				b, err := cdp.Dialer{}.DialBrowser(t.Context(), fc)
				if !errors.Is(err, tc.err) {
					t.Fatalf("DialBrowser: error %v, want %v", err, tc.err)
				}

				if err == nil {
					defer func() { _ = b.Close() }()

					activeTab(t, b)
				}

				for _, p := range fc.dialedPorts() {
					if p != port.GuestBrowserPort {
						t.Errorf("dialled guest port %d, want only %d", p, port.GuestBrowserPort)
					}
				}
			})
		})
	}
}

// TestBrowser_releasesEveryGuestConnection: a checkpoint needs every guest
// connection closed, however the Browser ended.
func TestBrowser_releasesEveryGuestConnection(t *testing.T) {
	cases := []struct {
		name string
		end  func(t *testing.T, fc *fakeChrome) error
		want error
	}{
		{"closed", closeBrowser, cdp.ErrClosed},
		{"its context ended", cancelBrowser, context.Canceled},
		{"the dial failed", failDial, cdp.ErrProtocol},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fc := newFakeChrome(t, frontPage())

				if err := tc.end(t, fc); !errors.Is(err, tc.want) {
					t.Errorf("after the end: error %v, want %v", err, tc.want)
				}

				synctest.Wait()

				if n := fc.openConnections(); n != 0 {
					t.Errorf("%d guest connections still open", n)
				}
			})
		})
	}
}

func closeBrowser(t *testing.T, fc *fakeChrome) error {
	b := dial(t, fc)
	activeTab(t, b)

	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	return activeTabAfterTheEnd(t, fc, b)
}

func cancelBrowser(t *testing.T, fc *fakeChrome) error {
	ctx, cancel := context.WithCancel(t.Context())

	b, err := cdp.Dialer{}.DialBrowser(ctx, fc)
	if err != nil {
		t.Fatalf("DialBrowser: %v", err)
	}

	activeTab(t, b)
	cancel()
	synctest.Wait()

	return activeTabAfterTheEnd(t, fc, b)
}

// activeTabAfterTheEnd calls ActiveTab on a Browser that has ended, which
// must not dial the guest again.
func activeTabAfterTheEnd(t *testing.T, fc *fakeChrome, b port.Browser) error {
	t.Helper()

	dialled := len(fc.dialedPorts())
	_, err := b.ActiveTab(t.Context())

	if again := len(fc.dialedPorts()) - dialled; again != 0 {
		t.Errorf("the ended Browser dialled the guest %d more times", again)
	}

	return err
}

func failDial(t *testing.T, fc *fakeChrome) error {
	fc.reportWebSocket("ws://127.0.0.1:9222/json")

	_, err := cdp.Dialer{}.DialBrowser(t.Context(), fc)

	return err
}

// TestBrowser_outlivesACallThatGaveUp: a call whose context ends leaves the
// connection working, and the reply that comes later is dropped.
func TestBrowser_outlivesACallThatGaveUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fc := newFakeChrome(t, frontPage())
		late := make(chan struct{})

		fc.on("Target.getTargetInfo", func(d *devtools, cmd command) {
			fc.later.Go(func() {
				<-late
				chromeLike(d, cmd)
			})
		})

		b := dial(t, fc)

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		if _, err := b.ActiveTab(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ActiveTab without a reply: error %v, want DeadlineExceeded", err)
		}

		fc.on("Target.getTargetInfo", chromeLike)
		close(late)
		synctest.Wait()

		if got := activeTab(t, b); got.URL != "https://front.example/" {
			t.Errorf("ActiveTab after the late reply = %+v", got)
		}
	})
}

// TestBrowser_activeTabIsTheVisiblePageShownLast: /json/list puts the page
// shown last first, but a tab opened in the background ahead of it, and the
// pages' own scripts claim to be visible.
func TestBrowser_activeTabIsTheVisiblePageShownLast(t *testing.T) {
	cases := []struct {
		name  string
		pages []*fakePage
		want  string
	}{
		{"behind a worker and a background tab", []*fakePage{
			{id: "worker", kind: "service_worker", url: "https://front.example/sw.js"},
			{id: "background", kind: "page", url: "https://background.example/"},
			frontPage(),
			{id: "other-window", kind: "page", url: "https://other.example/", visible: true},
		}, "https://front.example/"},
		{"no page visible", []*fakePage{
			{id: "background", kind: "page", url: "https://background.example/"},
		}, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := dial(t, newFakeChrome(t, tc.pages...))

				tab, err := b.ActiveTab(t.Context())
				if tc.want == "" {
					if !errors.Is(err, port.ErrNotFound) {
						t.Fatalf("ActiveTab = %+v, %v; want ErrNotFound", tab, err)
					}

					return
				}

				if err != nil || tab.URL != tc.want {
					t.Fatalf("ActiveTab = %+v, %v; want %s", tab, err, tc.want)
				}
			})
		})
	}
}

// TestBrowser_tabsNameThePagesAndEveryReadNamesItsTab: Tabs lists the pages
// Chrome has open and no other target, the tab in front, a page read from it
// and a navigation of it all name the tab by the ID of its page, and a page
// that closes is no longer listed.
func TestBrowser_tabsNameThePagesAndEveryReadNamesItsTab(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fc := newFakeChrome(t,
			&fakePage{id: "worker", kind: "service_worker", url: "https://front.example/sw.js"},
			&fakePage{id: "background", kind: "page", url: "https://background.example/"},
			frontPage())
		fc.on("Page.navigate", loadBeforeReply)

		b := dial(t, fc)

		wantTabs(t, b, "background", "front")

		page, err := b.ReadPage(t.Context())
		wantFront(t, "ReadPage", page.Tab, err)
		wantFront(t, "ActiveTab", activeTab(t, b).ID, nil)

		moved, err := b.Navigate(t.Context(), nextURL)
		wantFront(t, "Navigate", moved.ID, err)

		fc.closePage("background")
		wantTabs(t, b, "front")
	})
}

// wantFront fails the test unless a call named from, which returned the tab
// got and err, named tab front.
func wantFront(t *testing.T, from string, got port.TabID, err error) {
	t.Helper()

	if err != nil || got != "front" {
		t.Errorf("%s named tab %q, %v; want front", from, got, err)
	}
}

// wantTabs fails the test unless b lists the tabs want, in this order.
func wantTabs(t *testing.T, b port.Browser, want ...port.TabID) {
	t.Helper()

	if tabs, err := b.Tabs(t.Context()); err != nil || !slices.Equal(tabs, want) {
		t.Errorf("Tabs = %q, %v; want %q", tabs, err, want)
	}
}

// TestBrowser_titleKeepsLoneSurrogates: a page can put a lone surrogate in
// its title; it decodes to U+FFFD instead of ending the connection.
func TestBrowser_titleKeepsLoneSurrogates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fc := newFakeChrome(t, frontPage())
		fc.on("Target.getTargetInfo", func(d *devtools, cmd command) {
			d.raw(websocket.MessageText, fmt.Sprintf(
				`{"id":%d,"result":{"targetInfo":{"targetId":"front","type":"page","title":"a\ud800b","url":"https://front.example/","attached":true,"canAccessOpener":false}}}`,
				cmd.ID))
		})

		want := port.UntrustedText("a" + string(utf8.RuneError) + "b")
		if got := activeTab(t, dial(t, fc)); got.Title != want {
			t.Errorf("title %q, want %q", got.Title, want)
		}
	})
}

// TestBrowser_protocolViolationsEndTheConnection: a message the protocol does
// not allow ends the connection with ErrProtocol; an event nobody waits for
// does not.
// TestBrowser_refusalCarriesNoWordsOfTheEndpoint: an error never quotes
// what the DevTools endpoint wrote in a refusal. Any guest process can take
// the browser's place on its port, and can echo a filled value there.
func TestBrowser_refusalCarriesNoWordsOfTheEndpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		echoed := rand.Text()
		fc := newFakeChrome(t, frontPage())
		fc.on("Target.getTargetInfo", func(d *devtools, cmd command) { d.fail(cmd, -32000, echoed) })

		b := dial(t, fc)

		_, err := b.ActiveTab(t.Context())
		if err == nil || strings.Contains(err.Error(), echoed) {
			t.Fatalf("ActiveTab: %v, want a refusal that does not quote the endpoint", err)
		}
	})
}

func TestBrowser_protocolViolationsEndTheConnection(t *testing.T) {
	event := `{"method":"Page.frameNavigated","params":{}}`

	cases := []struct {
		name  string
		kind  websocket.MessageType
		frame string
		fatal bool
	}{
		{"an event nobody waits for", websocket.MessageText, event, false},
		{"a binary message", websocket.MessageBinary, event, true},
		{"text after the JSON value", websocket.MessageText, event + " {}", true},
		{"neither id nor method", websocket.MessageText, `{"params":{}}`, true},
		{"a reply to a command never sent", websocket.MessageText, `{"id":4096,"result":{}}`, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fc := newFakeChrome(t, frontPage())
				fc.on("Target.getTargetInfo", func(d *devtools, cmd command) {
					d.raw(tc.kind, tc.frame)
					chromeLike(d, cmd)
				})

				b := dial(t, fc)

				_, err := b.ActiveTab(t.Context())
				if tc.fatal != errors.Is(err, cdp.ErrProtocol) {
					t.Fatalf("ActiveTab: error %v, fatal %v", err, tc.fatal)
				}

				if !tc.fatal {
					activeTab(t, b)
				}
			})
		})
	}
}
