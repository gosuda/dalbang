package http_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	nethttp "net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

const landingPath = "/v1/mcp/oauth/callback"

// landingAddress is the address the authorization server sends the browser
// back to, with the state s1 and code.
func landingAddress(code string) string {
	return landingPath + "?" + url.Values{"state": {"s1"}, "code": {code}}.Encode()
}

// landed asks for address as the browser the authorization server sent back
// does, with no session, and returns the answer and the log the server wrote.
func landed(t *testing.T, f *fakeApp, method, address string) (*httptest.ResponseRecorder, string) {
	t.Helper()

	var logs bytes.Buffer

	h := newAgentHandler(t, f, slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, address, nethttp.NoBody))

	return rec, logs.String()
}

// wantNoSecretOutsideTheBody fails the test when a secret is in a header of
// the answer, or in the log: the body of the page is the only place it goes.
func wantNoSecretOutsideTheBody(t *testing.T, rec *httptest.ResponseRecorder, logs string, secrets ...string) {
	t.Helper()

	for name, values := range rec.Header() {
		for _, secret := range secrets {
			if strings.Contains(strings.Join(values, " "), secret) {
				t.Errorf("the header %s holds %q", name, secret)
			}
		}
	}

	for _, secret := range secrets {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds %q: %s", secret, logs)
		}
	}
}

// wantPrivatePage fails the test unless the answer is HTML that no cache
// keeps and no referrer tells of.
func wantPrivatePage(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	header := rec.Header()
	if !strings.HasPrefix(header.Get("Content-Type"), "text/html") || header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("Content-Type %q, X-Content-Type-Options %q, want an HTML page that is not sniffed", header.Get("Content-Type"), header.Get("X-Content-Type-Options"))
	}

	if header.Get("Cache-Control") != "no-store" || header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("Cache-Control %q, Referrer-Policy %q, want no-store and no-referrer", header.Get("Cache-Control"), header.Get("Referrer-Policy"))
	}
}

// postedOnAChannel returns the channel the page posts on and the message it
// posts, read as a script reads the string literals, and false when the page
// posts nothing.
func postedOnAChannel(t *testing.T, page string) (channel, message string, ok bool) {
	t.Helper()

	posted := regexp.MustCompile(`new BroadcastChannel\((".*")\)\.postMessage\((".*")\)</script>`).FindStringSubmatch(page)
	if posted == nil {
		return "", "", false
	}

	for literal, into := range map[string]*string{posted[1]: &channel, posted[2]: &message} {
		if err := json.Unmarshal([]byte(literal), into); err != nil {
			t.Fatalf("%s is no string literal: %v", literal, err)
		}
	}

	return channel, message, true
}

// wantOneScript fails the test unless the page runs one script, which its
// policy admits by the nonce it names, and nothing else.
func wantOneScript(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	body, policy := rec.Body.String(), rec.Header().Get("Content-Security-Policy")
	nonce := regexp.MustCompile("script-src 'nonce-([A-Za-z0-9]+)'").FindStringSubmatch(policy)

	if nonce == nil || !strings.HasPrefix(policy, "default-src 'none'") || strings.Count(body, "<script") != 1 || !strings.Contains(body, `<script nonce="`+nonce[1]+`">`) {
		t.Errorf("policy %q and body %s, want default-src 'none' and one script with the policy's nonce", policy, body)
	}
}

// wantPostedHandoff fails the test unless the page posts the state s1 and the
// secret the-handoff, as JSON, on want, the channel the web client listens on.
func wantPostedHandoff(t *testing.T, body, want string) {
	t.Helper()

	channel, message, ok := postedOnAChannel(t, body)

	var handoff map[string]string
	if err := json.Unmarshal([]byte(message), &handoff); !ok || err != nil || channel != want || handoff["state"] != "s1" || handoff["handoff"] != "the-handoff" || len(handoff) != 2 {
		t.Errorf("the page posts %q on %q (%v), want the state s1 and the secret the-handoff as JSON on %s", message, channel, err, want)
	}
}

// TestNew_mcpLandingHandsTheWebClientItsHandoff: the redirect of a web
// sign-in carries no session, yet lands the sign-in, with the state and code
// it carries. The page that answers posts the handoff, the state and the
// secret, on the dedicated BroadcastChannel, under a policy that admits that
// one script and nothing else, and no header or log keeps the secret.
func TestNew_mcpLandingHandsTheWebClientItsHandoff(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	rec, logs := landed(t, f, "GET", landingAddress("the-code"))

	if calls := f.fakeMCP.recorded(); rec.Code != 200 || len(calls) != 1 || calls[0] != (landMCPSignInCall{"s1", "the-code"}) {
		t.Fatalf("answer %d, use cases %+v; want 200 and one landing of s1 with the code", rec.Code, calls)
	}

	wantPrivatePage(t, rec)
	wantOneScript(t, rec)
	wantPostedHandoff(t, rec.Body.String(), "dalbang-mcp-sign-in")
	wantNoSecretOutsideTheBody(t, rec, logs, "the-handoff", "the-code")
}

// wantAppLink fails the test unless the page links the app at
// dalbang://<host>, with the state s1 and the secret the-handoff in the
// link's fragment and nothing in its query.
func wantAppLink(t *testing.T, body, host string) {
	t.Helper()

	link := regexp.MustCompile(`<a href="(dalbang://[^"]*)">`).FindStringSubmatch(body)
	if link == nil {
		t.Fatalf("the page links no app: %s", body)
	}

	u, err := url.Parse(strings.ReplaceAll(link[1], "&amp;", "&"))
	if err != nil {
		t.Fatal(err)
	}

	fragment, err := url.ParseQuery(u.Fragment)
	if err != nil || u.Scheme != "dalbang" || u.Host != host || u.RawQuery != "" {
		t.Errorf("the link %s (%v), want dalbang://%s with nothing in its query", link[1], err, host)
	}

	if want := (url.Values{"state": {"s1"}, "handoff": {"the-handoff"}}); !reflect.DeepEqual(fragment, want) {
		t.Errorf("the fragment of the link holds %v, want %v", fragment, want)
	}
}

// TestNew_mcpLandingLinksTheAppItsHandoff: the redirect of a native sign-in
// lands it the same way, and its page runs no script: it links the app at
// dalbang://mcp-sign-in, with the handoff in the link's fragment, which no
// server sees.
func TestNew_mcpLandingLinksTheAppItsHandoff(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	f.landed.ret = port.MCPReturnApp
	rec, logs := landed(t, f, "GET", landingAddress("the-code"))

	if rec.Code != 200 || strings.Contains(rec.Body.String(), "<script") || strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src") {
		t.Fatalf("answer %d %s with the policy %q, want a page with no script", rec.Code, rec.Body, rec.Header().Get("Content-Security-Policy"))
	}

	wantPrivatePage(t, rec)
	wantAppLink(t, rec.Body.String(), "mcp-sign-in")
	wantNoSecretOutsideTheBody(t, rec, logs, "the-handoff", "the-code")
}

// TestNew_mcpLandingGivesNothingWhenItLandsNothing: a redirect that carries
// an error or an incomplete or repeated parameter never reaches the use case,
// and one whose sign-in the use case refuses reaches it once; each gets a page
// that says the sign-in failed, with the status the error contract gives, no
// handoff and no script.
func TestNew_mcpLandingGivesNothingWhenItLandsNothing(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, address string
		err           error
		want          int
		reaches       bool
	}{
		{"an error from the authorization server", landingPath + "?error=access_denied&state=s1", nil, 400, false},
		{"an error with a code", landingPath + "?error=access_denied&state=s1&code=c1", nil, 400, false},
		{"no state", landingPath + "?code=c1", nil, 400, false},
		{"no code", landingPath + "?state=s1", nil, 400, false},
		{"two states", landingPath + "?state=s1&state=s2&code=c1", nil, 400, false},
		{"two codes", landingPath + "?state=s1&code=c1&code=c2", nil, 400, false},
		{"no parameters", landingPath, nil, 400, false},
		{"a sign-in that is unknown or landed", landingAddress("c1"), port.ErrNotFound, 404, true},
		{"a sign-in that lapsed", landingAddress("c1"), port.ErrExpired, 410, true},
		{"a code the use case refuses", landingAddress("c1"), &port.InvalidError{Field: "code", Reason: "too long"}, 400, true},
		{"a server without MCP", landingAddress("c1"), port.ErrUnavailable, 503, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			f.fakeMCP.err = tc.err
			rec, logs := landed(t, f, "GET", tc.address)

			body := rec.Body.String()
			if rec.Code != tc.want || !strings.Contains(body, "Sign-in failed") || strings.Contains(body, "<script") || strings.Contains(body, "the-handoff") || strings.Contains(body, "dalbang://") {
				t.Errorf("answer %d %s, want %d and a page that says the sign-in failed, with no handoff", rec.Code, body, tc.want)
			}

			if calls := f.fakeMCP.recorded(); len(calls) != btoi(tc.reaches) {
				t.Errorf("the use cases got %+v, want a landing only when reaches is %v", calls, tc.reaches)
			}

			wantNoSecretOutsideTheBody(t, rec, logs, "the-handoff", "c1")
		})
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}

	return 0
}

// TestNew_mcpLandingIsGetAlone: a HEAD request, which a mux gives a route of
// GET too, and any other method land nothing: a link checker's HEAD would use
// the sign-in up for a page that no one reads.
func TestNew_mcpLandingIsGetAlone(t *testing.T) {
	t.Parallel()

	for _, method := range []string{"HEAD", "POST", "PUT", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			rec, _ := landed(t, f, method, landingAddress("c1"))

			if rec.Code != 400 || rec.Header().Get("Allow") != "GET" || len(f.fakeMCP.recorded()) != 0 {
				t.Errorf("%s: %d, Allow %q, calls %+v; want 400, GET and no landing", method, rec.Code, rec.Header().Get("Allow"), f.fakeMCP.recorded())
			}
		})
	}
}

// TestNew_mcpLandingReachesAListenerInChrome: in a browser, the script of a
// web landing page runs under the page's own policy, and what it posts
// reaches a listener of the same origin, which a tab of the web client is.
// Only a browser can show that the policy admits the script.
func TestNew_mcpLandingReachesAListenerInChrome(t *testing.T) {
	t.Parallel()

	chrome, err := exec.LookPath("google-chrome")
	if err != nil {
		t.Skip("no google-chrome on PATH: the landing page's script needs a browser to run in")
	}

	mux := nethttp.NewServeMux()
	mux.Handle("/", newAgentHandler(t, newFakeApp(), slog.New(slog.DiscardHandler)))
	// The listener opens the landing page in a window of the same browser, as
	// the authorization server's redirect does for the person's.
	mux.HandleFunc("/listener", func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		_, _ = fmt.Fprintf(w, `<!doctype html><body>waiting<script>
new BroadcastChannel(%q).onmessage = (e) => { document.body.textContent = "got " + e.data }
window.open(%q)
</script>`, "dalbang-mcp-sign-in", landingAddress("the-code"))
	})

	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)

	// Virtual time spares the test a wait for the window to load and post.
	dom, err := exec.CommandContext(t.Context(), chrome, "--headless=new", "--disable-popup-blocking",
		"--user-data-dir="+t.TempDir(), "--password-store=basic", "--no-first-run",
		"--virtual-time-budget=10000", "--dump-dom", site.URL+"/listener").Output()
	if err != nil {
		t.Fatalf("Chrome: %v", err)
	}

	heard := regexp.MustCompile(`got (\{.*\})</body>`).FindSubmatch(dom)
	if heard == nil {
		t.Fatalf("the listener heard nothing from the landing page: %s", dom)
	}

	var handoff map[string]string
	if err := json.Unmarshal(heard[1], &handoff); err != nil || !reflect.DeepEqual(handoff, map[string]string{"state": "s1", "handoff": "the-handoff"}) {
		t.Errorf("the listener heard %s (%v), want the state s1 and the secret the-handoff", heard[1], err)
	}
}
