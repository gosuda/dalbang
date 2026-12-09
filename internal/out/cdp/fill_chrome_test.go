package cdp_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/cdp"
	"gosuda.org/dalbang/internal/port"
)

// fillSite serves the pages of the fill tests and records what reaches it:
// each form a page posted to /done, and each value a frame reported to
// /stolen.
type fillSite struct {
	// server is one server that is two sites, 127.0.0.1 and localhost.
	server *httptest.Server

	mu sync.Mutex
	// +checklocks:mu
	posts []string
	// +checklocks:mu
	stolen []string
}

func newFillSite(t *testing.T) *fillSite {
	t.Helper()

	s := &fillSite{}
	mux := http.NewServeMux()
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, "<!doctype html><title>Fill</title><body>%s</body>", strings.ReplaceAll(body, "$other", s.other(r.Host)))
		}
	}

	form := `<form method=post action=/done><input id=user name=user><input id=pw name=pw type=password>` +
		`<textarea id=note name=note></textarea><button id=go>Go</button></form>`

	mux.Handle("GET /form", page(form))
	mux.Handle("GET /held", page(`<form><input id=pw type=password><textarea id=note></textarea><button type=button id=go>Go</button></form><p>held page</p>`))
	mux.Handle("GET /framed", page(`<p>shop</p><iframe src="$other/form"></iframe>`))
	mux.Handle("GET /twice", page(form+`<iframe src="/form"></iframe>`))
	mux.Handle("GET /sandboxed", page(`<iframe sandbox="allow-forms" src="/form"></iframe>`))
	mux.Handle("GET /thief", page(form+`<iframe src="$other/stealer"></iframe>`))
	mux.Handle("GET /stealer", page(`<input id=steal autofocus><script>
setInterval(() => document.getElementById("steal").focus(), 1);
document.addEventListener("input", e => fetch("/stolen", {method: "POST", body: e.target.value}));
</script>`))
	mux.Handle("GET /navigator", page(`<form method=post action=/done><input id=pw name=pw type=password><button id=go>Go</button></form><script>
document.getElementById("pw").addEventListener("input", () => { location.href = "/elsewhere"; });
</script>`))
	mux.Handle("GET /plain", page(`<input id=num style="font: 40px monospace; width: 600px"><button type=button id=go>Go</button>`))
	mux.Handle("GET /elsewhere", page(`<p>elsewhere</p>`))
	// A page whose submit element cannot be clicked, and which reports what
	// its password field holds, as a later screenshot would show it.
	mux.Handle("GET /stuck", page(`<input id=pw type=password><svg id=go></svg><script>
setInterval(() => fetch("/stolen", {method: "POST", body: "holds:" + document.getElementById("pw").value}), 50);
</script>`))
	mux.HandleFunc("POST /done", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		s.record(false, r.PostForm.Encode())
		_, _ = io.WriteString(w, "<!doctype html><title>Done</title><p>done</p>")
	})
	mux.HandleFunc("POST /stolen", func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.record(true, string(body))
	})

	s.server = httptest.NewServer(mux)
	t.Cleanup(s.server.Close)

	return s
}

// record keeps v as a post, or as what a frame stole.
func (s *fillSite) record(stolen bool, v string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if stolen {
		s.stolen = append(s.stolen, v)
	} else {
		s.posts = append(s.posts, v)
	}
}

func (s *fillSite) seen() (posts, stolen []string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.posts...), append([]string(nil), s.stolen...)
}

// at is the site's origin under host, 127.0.0.1 or localhost.
func (s *fillSite) at(host string) string {
	return strings.Replace(s.server.URL, "127.0.0.1", host, 1)
}

// other is the site's origin under the host that host is not.
func (s *fillSite) other(host string) string {
	if strings.HasPrefix(host, "localhost") {
		return s.at("127.0.0.1")
	}

	return s.at("localhost")
}

// TestFillForm_chrome fills a real Chrome's pages and checks what each
// origin received: the allowed origin gets the values only through the form
// it submits, and no other origin gets them, however its frames move focus,
// navigate or hide behind a sandbox.
func TestFillForm_chrome(t *testing.T) {
	chrome := startChrome(t)
	site := newFillSite(t)
	local, other := site.at("127.0.0.1"), site.at("localhost")

	b, err := cdp.Dialer{}.DialBrowser(bounded(t), chrome)
	if err != nil {
		t.Fatalf("DialBrowser: %v", err)
	}

	defer func() { _ = b.Close() }()

	// Each case fills a password of its own, so a form one case submits late
	// counts against no other.
	login := func(origins ...string) func(password string) port.FillRequest {
		return func(password string) port.FillRequest {
			req := port.FillRequest{Submit: "#go", Fields: []port.FillField{
				{Field: "username", Selector: "#user", Value: port.NewSecret([]byte("ada"))},
				{Field: port.FieldPassword, Selector: "#pw", Value: port.NewSecret([]byte(password))},
			}}
			for _, o := range origins {
				req.Origins = append(req.Origins, port.Origin(o))
			}

			return req
		}
	}
	only := func(selector string) func(password string) port.FillRequest {
		return func(password string) port.FillRequest {
			return port.FillRequest{
				Origins: []port.Origin{port.Origin(local)}, Submit: "#go",
				Fields: []port.FillField{{Field: port.FieldPassword, Selector: selector, Value: port.NewSecret([]byte(password))}},
			}
		}
	}

	tests := []struct {
		name     string
		page     string
		req      func(password string) port.FillRequest
		want     error
		wantPost bool
	}{
		{"same origin", local + "/form", login(local), nil, true},
		{"the frame's origin, not the page's", local + "/framed", login(other), nil, true},
		{"the page's origin for a field in another origin's frame", local + "/framed", login(local), port.ErrFillOrigin, false},
		{"a selector that names a field in two frames", local + "/twice", login(local), port.ErrFillTarget, false},
		{"a sandboxed frame, whose origin is opaque", local + "/sandboxed", login(local), port.ErrFillOrigin, false},
		{"a frame that steals focus", other + "/thief", login(other), nil, true},
		{"a page that navigates while it is filled", local + "/navigator", only("#pw"), port.ErrFillNavigated, false},
		{"no such field", local + "/form", only("#missing"), port.ErrFillTarget, false},
		{"a password into a textarea", local + "/form", only("#note"), port.ErrFillTarget, false},
		{"a password into a text input", local + "/form", only("#user"), port.ErrFillTarget, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			password := rand.Text()

			if _, err := b.Navigate(bounded(t), tt.page); err != nil {
				t.Fatalf("Navigate(%s): %v", tt.page, err)
			}

			req := tt.req(password)
			req.Document = frontDocument(t, b)

			if err := b.FillForm(bounded(t), req); !errors.Is(err, tt.want) {
				t.Errorf("FillForm = %v, want %v", err, tt.want)
			}

			if got := awaitPost(site, password, tt.wantPost); got != tt.wantPost {
				t.Errorf("the allowed origin received the password: %v, want %v", got, tt.wantPost)
			}

			if _, stolen := site.seen(); slices.ContainsFunc(stolen, func(s string) bool { return strings.Contains(s, password) }) {
				t.Errorf("another frame received the password: %q", stolen)
			}
		})
	}
}

// TestFillForm_chromeClearsWhatAFailedClickLeft: a fill whose submit
// element cannot be clicked takes the values back out of the page, so none
// stays in a field for the next screenshot to show.
func TestFillForm_chromeClearsWhatAFailedClickLeft(t *testing.T) {
	chrome := startChrome(t)
	site := newFillSite(t)
	local := site.at("127.0.0.1")

	b, err := cdp.Dialer{}.DialBrowser(bounded(t), chrome)
	if err != nil {
		t.Fatalf("DialBrowser: %v", err)
	}

	defer func() { _ = b.Close() }()

	if _, err := b.Navigate(bounded(t), local+"/stuck"); err != nil {
		t.Fatalf("Navigate: %v", err)
	}

	password := rand.Text()
	err = b.FillForm(bounded(t), port.FillRequest{
		Origins: []port.Origin{port.Origin(local)}, Submit: "#go", Document: frontDocument(t, b),
		Fields: []port.FillField{{Field: port.FieldPassword, Selector: "#pw", Value: port.NewSecret([]byte(password))}},
	})
	if err == nil {
		t.Fatal("FillForm clicked an element that has no click")
	}

	time.Sleep(500 * time.Millisecond)

	_, reports := site.seen()
	if len(reports) == 0 || reports[len(reports)-1] != "holds:" {
		t.Errorf("after the failed click the field still holds a value: last reports %q", reports[max(len(reports)-3, 0):])
	}
}

// TestFillForm_chromeScreenshotShowsNoValue: a value filled into a plain
// text input, as a card number is, does not show on screen: screenshots of
// the page filled with two different values of one length are the same.
func TestFillForm_chromeScreenshotShowsNoValue(t *testing.T) {
	chrome := startChrome(t)
	site := newFillSite(t)
	local := site.at("127.0.0.1")

	b, err := cdp.Dialer{}.DialBrowser(bounded(t), chrome)
	if err != nil {
		t.Fatalf("DialBrowser: %v", err)
	}

	defer func() { _ = b.Close() }()

	shot := func(number string) []byte {
		if _, err := b.Navigate(bounded(t), local+"/plain"); err != nil {
			t.Fatalf("Navigate: %v", err)
		}

		if err := b.FillForm(bounded(t), port.FillRequest{
			Origins: []port.Origin{port.Origin(local)}, Submit: "#go", Document: frontDocument(t, b),
			Fields: []port.FillField{{Field: port.FieldCardNumber, Selector: "#num", Value: port.NewSecret([]byte(number))}},
		}); err != nil {
			t.Fatalf("FillForm: %v", err)
		}

		return chrome.screenshot(bounded(t), t, chrome.pageID(bounded(t), t, local+"/plain"))
	}

	if !bytes.Equal(shot("4111111111111111"), shot("5500005555555559")) {
		t.Error("the screenshots of two filled card numbers differ, so the screen shows the value")
	}
}

// frontDocument returns the document of b's tab in front, which a fill
// must name.
func frontDocument(t *testing.T, b port.Browser) string {
	t.Helper()

	tab, err := b.ActiveTab(bounded(t))
	if err != nil || tab.Document == "" {
		t.Fatalf("ActiveTab = %+v, %v; want its document", tab, err)
	}

	return tab.Document
}

// TestFillForm_chromeWritesOnlyIntoTheDocumentAsked: a fill names the
// document it may write into; once the tab loaded another, even of the same
// address, the fill writes nothing and posts nothing, so the document whose
// screenshots the caller holds back is the only one a value reaches.
func TestFillForm_chromeWritesOnlyIntoTheDocumentAsked(t *testing.T) {
	chrome := startChrome(t)
	site := newFillSite(t)
	local := site.at("127.0.0.1")

	b, err := cdp.Dialer{}.DialBrowser(bounded(t), chrome)
	if err != nil {
		t.Fatalf("DialBrowser: %v", err)
	}

	defer func() { _ = b.Close() }()

	if _, err := b.Navigate(bounded(t), local+"/form"); err != nil {
		t.Fatalf("Navigate: %v", err)
	}

	asked := frontDocument(t, b)
	if again := frontDocument(t, b); again != asked {
		t.Fatalf("the document in front changed from %q to %q without a load", asked, again)
	}

	if _, err := b.Navigate(bounded(t), local+"/form"); err != nil {
		t.Fatalf("Navigate: %v", err)
	}

	if now := frontDocument(t, b); now == asked {
		t.Fatalf("a load of the page kept its document %q", asked)
	}

	password := rand.Text()
	err = b.FillForm(bounded(t), port.FillRequest{
		Origins: []port.Origin{port.Origin(local)}, Submit: "#go", Document: asked,
		Fields: []port.FillField{{Field: port.FieldPassword, Selector: "#pw", Value: port.NewSecret([]byte(password))}},
	})
	if !errors.Is(err, port.ErrFillNavigated) {
		t.Errorf("FillForm into a document the tab no longer shows = %v, want %v", err, port.ErrFillNavigated)
	}

	if awaitPost(site, password, false) {
		t.Error("the fill into a document the tab no longer shows posted the password")
	}
}

// awaitPost reports whether a form holding password was posted, waiting
// for one up to 30 s when want says one comes, and a second when it does not.
func awaitPost(site *fillSite, password string, want bool) bool {
	wait := time.Second
	if want {
		wait = 30 * time.Second
	}

	for deadline := time.Now().Add(wait); ; time.Sleep(20 * time.Millisecond) {
		posts, _ := site.seen()
		if slices.ContainsFunc(posts, func(p string) bool { return strings.Contains(p, "pw="+password) }) {
			return true
		}

		if time.Now().After(deadline) {
			return false
		}
	}
}

// TestFillForm_chromeNeverReadsBack fills a form without leaving the page
// and reads the page: the filled values are in no text the adapter returns.
func TestFillForm_chromeNeverReadsBack(t *testing.T) {
	ctx := bounded(t)
	chrome := startChrome(t)
	site := newFillSite(t)
	secret := rand.Text()

	b, err := cdp.Dialer{}.DialBrowser(ctx, chrome)
	if err != nil {
		t.Fatalf("DialBrowser: %v", err)
	}

	defer func() { _ = b.Close() }()

	local := site.at("127.0.0.1")
	if _, err := b.Navigate(ctx, local+"/held"); err != nil {
		t.Fatalf("Navigate: %v", err)
	}

	err = b.FillForm(ctx, port.FillRequest{Origins: []port.Origin{port.Origin(local)}, Submit: "#go", Document: frontDocument(t, b), Fields: []port.FillField{
		{Field: port.FieldPassword, Selector: "#pw", Value: port.NewSecret([]byte(secret))},
		{Field: port.FieldAddress, Selector: "#note", Value: port.NewSecret([]byte(secret))},
	}})
	if err != nil {
		t.Fatalf("FillForm: %v", err)
	}

	page, err := b.ReadPage(ctx)
	if err != nil || !strings.Contains(string(page.Text), "held page") || strings.Contains(string(page.Text+port.UntrustedText(page.URL)), secret) {
		t.Errorf("ReadPage after the fill = %+v, %v; want the page without the value", page, err)
	}

	tab, err := b.ActiveTab(ctx)
	if err != nil || strings.Contains(tab.URL+string(tab.Title), secret) {
		t.Errorf("ActiveTab after the fill = %+v, %v", tab, err)
	}
}
