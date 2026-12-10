package cdp_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/out/cdp"
	"gosuda.org/dalbang/internal/port"
)

const nextURL = "https://next.example/"

func navigate(t *testing.T, fc *fakeChrome) (port.BrowserTab, time.Duration, error) {
	t.Helper()

	b := dial(t, fc)
	start := time.Now()
	tab, err := b.Navigate(t.Context(), nextURL)

	return tab, time.Since(start), err
}

// TestBrowser_navigateWaitsForTheLoadOfItsDocument: only the load event of
// the document the navigation committed ends the wait, even when it comes
// before the reply or after the load of the document that was there.
func TestBrowser_navigateWaitsForTheLoadOfItsDocument(t *testing.T) {
	cases := []struct {
		name     string
		navigate func(*devtools, command)
		took     time.Duration
	}{
		{"the load event before the reply", loadBeforeReply, 0},
		{"the previous document's load first", staleLoadFirst, time.Second},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fc := newFakeChrome(t, frontPage())
				fc.on("Page.navigate", tc.navigate)

				tab, took, err := navigate(t, fc)
				if err != nil {
					t.Fatalf("Navigate: %v", err)
				}

				want := port.BrowserTab{ID: "front", URL: nextURL, Title: "Loaded " + nextURL, Document: "front/loader-1"}
				if tab != want || took != tc.took {
					t.Errorf("Navigate = %+v after %v, want %+v after %v", tab, took, want, tc.took)
				}
			})
		})
	}
}

// TestBrowser_documentNamesTheLoadInFront: the tab's document stays while
// nothing loads, and a load of another document names a new one.
func TestBrowser_documentNamesTheLoadInFront(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := dial(t, newFakeChrome(t, frontPage()))

		first := activeTab(t, b).Document
		if again := activeTab(t, b).Document; first == "" || again != first {
			t.Fatalf("documents %q then %q without a load, want one and the same", first, again)
		}

		loaded, err := b.Navigate(t.Context(), nextURL)
		if err != nil {
			t.Fatalf("Navigate: %v", err)
		}

		if loaded.Document == first || activeTab(t, b).Document != loaded.Document {
			t.Errorf("after a load the document is %q, and %q in front; want a new one, %q before", loaded.Document, activeTab(t, b).Document, first)
		}
	})
}

func loadBeforeReply(d *devtools, cmd command) {
	d.lifecycle(cmd.SessionID, "loader-1", "load")
	d.commit(cmd)
}

// staleLoadFirst sends the load of the document the page had, then commits
// the new one, which takes a second to load while the fake answers other
// commands.
func staleLoadFirst(d *devtools, cmd command) {
	d.lifecycle(cmd.SessionID, "loader-0", "load")

	loader := d.commit(cmd)
	d.lifecycle(cmd.SessionID, loader, "DOMContentLoaded")

	d.fc.later.Go(func() {
		time.Sleep(time.Second)
		d.lifecycle(cmd.SessionID, loader, "load")
	})
}

func TestBrowser_navigateGivesUpAfterTheLoadTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fc := newFakeChrome(t, frontPage())
		fc.on("Page.navigate", func(d *devtools, cmd command) { d.commit(cmd) })

		_, took, err := navigate(t, fc)
		if !errors.Is(err, context.DeadlineExceeded) || took != cdp.LoadTimeout {
			t.Fatalf("Navigate without a load event: error %v after %v, want DeadlineExceeded after %v", err, took, cdp.LoadTimeout)
		}
	})
}

// TestBrowser_navigateReportsWhatChromeSays covers the answers to
// Page.navigate that end it without a load event.
func TestBrowser_navigateReportsWhatChromeSays(t *testing.T) {
	cases := []struct {
		name   string
		answer map[string]string
		want   string
	}{
		{"a failed load", map[string]string{"frameId": "front", "loaderId": "loader-1", "errorText": "net::ERR_NAME_NOT_RESOLVED"}, "net::ERR_NAME_NOT_RESOLVED"},
		{"a move within the document", map[string]string{"frameId": "front"}, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fc := newFakeChrome(t, frontPage())
				fc.on("Page.navigate", func(d *devtools, cmd command) { d.reply(cmd, tc.answer) })

				_, took, err := navigate(t, fc)

				switch {
				case tc.want == "" && err != nil:
					t.Fatalf("Navigate: %v", err)
				case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
					t.Fatalf("Navigate: error %v, want one naming %s", err, tc.want)
				case took != 0:
					t.Errorf("Navigate took %v, want no wait", took)
				}
			})
		})
	}
}

// TestBrowser_navigateRefusesWhatLoadsNoPage: a relative URL names no page,
// and Chrome runs a javascript: URL in the page in front.
func TestBrowser_navigateRefusesWhatLoadsNoPage(t *testing.T) {
	for _, address := range []string{
		"example.com/no-scheme",
		"javascript:document.title='ran'",
		"JavaScript:void(0)",
		" javascript:void(0)",
		"\njavascript:void(0)",
		"java\tscript:void(0)",
		"java%73cript:void(0)",
	} {
		t.Run(address, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fc := newFakeChrome(t, frontPage())
				b := dial(t, fc)

				_, err := b.Navigate(t.Context(), address)

				invalid, ok := errors.AsType[*port.InvalidError](err)
				if !ok || invalid.Field != "url" {
					t.Fatalf("Navigate: error %v, want an *InvalidError for url", err)
				}

				if got := activeTab(t, b); got.URL != "https://front.example/" {
					t.Errorf("the tab moved to %s", got.URL)
				}
			})
		})
	}
}

// TestBrowser_navigateOutlivesAFloodOfEvents: events that pile up unread end
// the wait for them, not the connection, and never stall the reader.
func TestBrowser_navigateOutlivesAFloodOfEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fc := newFakeChrome(t, frontPage())
		fc.on("Page.navigate", func(d *devtools, cmd command) {
			for range cdp.EventBuffer + 1 {
				d.lifecycle(cmd.SessionID, "loader-0", "networkIdle")
			}

			d.commit(cmd)
		})

		b := dial(t, fc)

		if _, err := b.Navigate(t.Context(), nextURL); err == nil || !strings.Contains(err.Error(), "unread") {
			t.Fatalf("Navigate under a flood: error %v, want one about unread events", err)
		}

		activeTab(t, b)
	})
}

// TestBrowser_readPageCutsTheText: the text stops at MaxPageText bytes
// without splitting a character, and it and the page's address come from the
// isolated world.
func TestBrowser_readPageCutsTheText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 3-byte characters, so the cap falls inside one.
		long := strings.Repeat("가", cdp.MaxPageText/3+1)

		page := frontPage()
		page.text = long

		got, err := dial(t, newFakeChrome(t, page)).ReadPage(t.Context())
		if err != nil {
			t.Fatalf("ReadPage: %v", err)
		}

		if want := long[:cdp.MaxPageText/3*3]; string(got.Text) != want || got.URL != page.url {
			t.Errorf("ReadPage returned %d bytes starting %.12q at %q, want the first %d bytes of the page's text at %q", len(got.Text), got.Text, got.URL, len(want), page.url)
		}
	})
}
