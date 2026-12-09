package cdp_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/out/cdp"
	"gosuda.org/dalbang/internal/port"
)

// TestBrowser_drivesChrome runs the adapter against a headless Chrome on this
// host, reached through a guest dialer that dials its DevTools port on
// 127.0.0.1, with pages served by httptest.
func TestBrowser_drivesChrome(t *testing.T) {
	ctx := bounded(t)
	chrome := startChrome(t)
	site := httptest.NewServer(testSite())
	t.Cleanup(site.Close)

	b, err := cdp.Dialer{}.DialBrowser(ctx, chrome)
	if err != nil {
		t.Fatalf("DialBrowser: %v", err)
	}

	defer func() { _ = b.Close() }()

	beta, err := b.Navigate(ctx, site.URL+"/redirect")
	if want := (port.BrowserTab{URL: site.URL + "/beta", Title: "Beta", Document: beta.Document}); err != nil || beta != want {
		t.Fatalf("Navigate through a redirect = %+v, %v; want %+v", beta, err, want)
	}

	readsAs(t, b, "beta body", "hidden text")

	if _, err := b.Navigate(ctx, "javascript:document.title='script ran'"); err == nil {
		t.Fatal("Navigate took a javascript: URL")
	}

	if tab := activeTabWithin(t, b); tab != beta {
		t.Fatalf("after a javascript: URL the tab is %+v, want %+v", tab, beta)
	}

	betaID := chrome.pageID(ctx, t, beta.URL)
	chrome.request(ctx, t, http.MethodPut, "/json/new")
	inFront(t, b, "about:blank")

	if tab, err := b.Navigate(ctx, site.URL+"/liar"); err != nil || tab.URL != site.URL+"/liar" {
		t.Fatalf("Navigate in the new tab = %+v, %v", tab, err)
	}

	readsAs(t, b, "what the page shows", "what the page claims")

	chrome.request(ctx, t, http.MethodGet, "/json/activate/"+betaID)
	inFront(t, b, beta.URL)

	readsCapped(t, b, site.URL+"/long")
}

// readsCapped loads a page whose text, escaped as Chrome sends it, is larger
// than one message may be, and reads it.
func readsCapped(t *testing.T, b port.Browser, address string) {
	t.Helper()

	if _, err := b.Navigate(bounded(t), address); err != nil {
		t.Fatalf("Navigate to a long page: %v", err)
	}

	page, err := b.ReadPage(bounded(t))
	text := string(page.Text)
	if err != nil || len(text) > cdp.MaxPageText || !utf8.ValidString(text) || !strings.HasPrefix(text, longText[:30]) || page.URL != address {
		t.Fatalf("ReadPage of a long page: %d bytes at %q, valid UTF-8 %v, %v", len(text), page.URL, utf8.ValidString(text), err)
	}

	if tab := activeTabWithin(t, b); tab.URL != address {
		t.Errorf("ActiveTab after the long read = %+v", tab)
	}
}

func activeTabWithin(t *testing.T, b port.Browser) port.BrowserTab {
	t.Helper()

	tab, err := b.ActiveTab(bounded(t))
	if err != nil {
		t.Fatalf("ActiveTab: %v", err)
	}

	return tab
}

// longText is 1.5 Mi characters of three bytes each: Chrome escapes each as
// six bytes, which makes 9 MiB, over the limit of one message.
var longText = strings.Repeat("가", 3<<19)

// bounded is t's context, ended after a minute, which a healthy run is far
// from.
func bounded(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	return ctx
}

func testSite() http.Handler {
	page := func(title, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, "<!doctype html><title>%s</title><body>%s</body>", title, body)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/beta", http.StatusFound)
	})
	mux.Handle("/long", page("Long", longText))
	mux.Handle("/beta", page("Beta", `<p>beta body</p><p style="display:none">hidden text</p>`))
	mux.Handle("/liar", page("Liar", `<script>
Object.defineProperty(HTMLElement.prototype, "innerText", {get: () => "what the page claims"});
Object.defineProperty(Document.prototype, "visibilityState", {get: () => "visible"});
</script><p>what the page shows</p>`))

	return mux
}

// readsAs fails the test unless the page in front reads with want and
// without hidden.
func readsAs(t *testing.T, b port.Browser, want, hidden string) {
	t.Helper()

	page, err := b.ReadPage(bounded(t))
	if err != nil || !strings.Contains(string(page.Text), want) || strings.Contains(string(page.Text), hidden) {
		t.Fatalf("ReadPage = %+v, %v; want %q without %q", page, err, want, hidden)
	}
}

// inFront waits until the page in front has address. Chrome tells a page that
// it was shown on its own channel, so a check right after a switch can still
// see the page that was in front.
func inFront(t *testing.T, b port.Browser, address string) {
	t.Helper()

	ctx := bounded(t)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for {
		tab, err := b.ActiveTab(ctx)
		if err == nil && tab.URL == address {
			return
		}

		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("ActiveTab = %+v, %v; want %s in front", tab, err, address)
		}
	}
}

// chrome is a headless Chrome and the guest dialer that reaches it.
type chrome struct {
	devtoolsPort string
}

func (c chrome) DialGuest(ctx context.Context, guestPort uint16) (io.ReadWriteCloser, error) {
	if guestPort != port.GuestBrowserPort {
		return nil, fmt.Errorf("nothing listens on guest port %d", guestPort)
	}

	var d net.Dialer

	return d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", c.devtoolsPort))
}

// startChrome starts a headless Chrome with a fresh profile and waits for its
// DevTools port. --password-store=basic keeps Chrome from waiting for an OS
// keyring before it sends its first request with cookies; on a host without
// one, page loads never start.
func startChrome(t *testing.T) chrome {
	t.Helper()

	binary, err := exec.LookPath("google-chrome")
	if err != nil {
		t.Skip("no google-chrome on PATH: the DevTools integration test needs a Chrome binary")
	}

	profile := t.TempDir()
	announced := &devtoolsAnnouncement{port: make(chan string, 1)}

	cmd := exec.CommandContext(t.Context(), binary,
		"--headless=new", "--remote-debugging-port=0", "--user-data-dir="+profile,
		"--no-first-run", "--no-default-browser-check", "--password-store=basic", "about:blank")
	cmd.Stderr = announced
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second

	if err := cmd.Start(); err != nil {
		t.Fatalf("start Chrome: %v", err)
	}

	t.Cleanup(func() { _ = cmd.Wait() })

	select {
	case p := <-announced.port:
		return chrome{devtoolsPort: p}
	case <-time.After(30 * time.Second):
		t.Fatal("Chrome did not announce its DevTools port within 30s")

		return chrome{}
	}
}

// devtoolsAnnouncement reads Chrome's stderr for the line that names its
// DevTools port. os/exec copies stderr on one goroutine, so Write is never
// called twice at once.
type devtoolsAnnouncement struct {
	port    chan string
	pending []byte
	found   bool
}

func (a *devtoolsAnnouncement) Write(p []byte) (int, error) {
	if a.found {
		return len(p), nil
	}

	a.pending = append(a.pending, p...)

	for {
		line, rest, ok := bytes.Cut(a.pending, []byte("\n"))
		if !ok {
			return len(p), nil
		}

		a.pending = rest

		if address, ok := strings.CutPrefix(string(line), "DevTools listening on "); ok {
			a.announce(address)

			return len(p), nil
		}
	}
}

func (a *devtoolsAnnouncement) announce(address string) {
	if u, err := url.Parse(strings.TrimSpace(address)); err == nil {
		a.found = true
		a.pending = nil
		a.port <- u.Port()
	}
}

// request sends method path to Chrome's own DevTools endpoint and returns the
// body.
func (c chrome) request(ctx context.Context, t *testing.T, method, path string) []byte {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, method, "http://"+net.JoinHostPort("127.0.0.1", c.devtoolsPort)+path, http.NoBody)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: %s %q %v", method, path, resp.Status, body, err)
	}

	return body
}

// screenshot captures page id as a PNG through a DevTools connection of
// the test's own, beside the adapter's.
func (c chrome) screenshot(ctx context.Context, t *testing.T, id string) []byte {
	t.Helper()

	conn, _, err := websocket.Dial(ctx, "ws://"+net.JoinHostPort("127.0.0.1", c.devtoolsPort)+"/devtools/page/"+id, nil)
	if err != nil {
		t.Fatalf("dial page %s: %v", id, err)
	}

	defer func() { _ = conn.CloseNow() }()

	conn.SetReadLimit(64 << 20)

	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"Page.captureScreenshot","params":{"format":"png"}}`)); err != nil {
		t.Fatalf("Page.captureScreenshot: %v", err)
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("Page.captureScreenshot: %v", err)
		}

		var reply struct {
			ID     int64 `json:"id"`
			Result struct {
				Data []byte `json:"data"`
			} `json:"result"`
		}

		if err := json.Unmarshal(data, &reply); err == nil && reply.ID == 1 {
			return reply.Result.Data
		}
	}
}

// pageID returns the id of the page at address.
func (c chrome) pageID(ctx context.Context, t *testing.T, address string) string {
	t.Helper()

	var listed []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		URL  string `json:"url"`
	}

	if err := json.Unmarshal(c.request(ctx, t, http.MethodGet, "/json/list"), &listed); err != nil {
		t.Fatalf("/json/list: %v", err)
	}

	for _, p := range listed {
		if p.Type == "page" && p.URL == address {
			return p.ID
		}
	}

	t.Fatalf("no page at %s in /json/list", address)

	return ""
}
