package http_test

import (
	"fmt"
	"log/slog"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/in/http"
)

// challenge is a valid S256 challenge: 43 base64url characters.
const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"

// startFrom posts a sign-in start for email to handler, as a client whose
// connection comes from remote, with forwarded as its X-Forwarded-For
// lines, and returns the answer's code, "ok" for a 200.
func (o *org) startFrom(handler nethttp.Handler, remote string, forwarded []string, email string) string {
	o.t.Helper()

	body := fmt.Sprintf(`{"email":%q,"client_challenge":%q,"return_to":"web"}`, email, challenge)
	r := httptest.NewRequestWithContext(o.t.Context(), "POST", "/v1/sso/start", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = remote

	for _, line := range forwarded {
		r.Header.Add("X-Forwarded-For", line)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, r)

	return codeOf(rec.Code, rec.Body.Bytes())
}

// sprayer is a client that starts a sign-in for an email of its own each
// time, as an attacker does: the emails are tag and a number, and forwarded,
// when set, gives the X-Forwarded-For lines of the i-th start.
type sprayer struct {
	tag, remote string
	forwarded   func(i int) []string
}

// startsUntilRefused counts the starts of s that handler admits before it
// answers rate_limited, up to max.
func (o *org) startsUntilRefused(handler nethttp.Handler, s sprayer, max int) int {
	o.t.Helper()

	for i := range max {
		var lines []string
		if s.forwarded != nil {
			lines = s.forwarded(i)
		}

		switch got := o.startFrom(handler, s.remote, lines, fmt.Sprintf("%s%d@example.com", s.tag, i)); got {
		case "ok":
		case "rate_limited":
			return i
		default:
			o.t.Fatalf("start %d from %s: %s, want ok or rate_limited", i+1, s.remote, got)
		}
	}

	return max
}

// TestSSOStart_limitsEachClientAddress: a client address may start 60
// single sign-on flows in 15 minutes, whatever emails it names, and the 61st
// answers rate_limited; another address is held back by none of that, and
// the address may start again once the window has passed. A spray of
// distinct emails from one address thus stores 60 flows, not as many as it
// likes.
func TestSSOStart_limitsEachClientAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())

		if got := o.startsUntilRefused(o.h, sprayer{tag: "spray", remote: "198.51.100.7:4000"}, 200); got != 60 {
			t.Errorf("one address started %d sign-ins before it was refused, want 60", got)
		}

		if got := o.startFrom(o.h, "203.0.113.9:4000", nil, "ada@example.com"); got != "ok" {
			t.Errorf("another address, after the first was refused: %s, want ok", got)
		}

		time.Sleep(15 * time.Minute)

		if got := o.startFrom(o.h, "198.51.100.7:4000", nil, "after0@example.com"); got != "ok" {
			t.Errorf("the refused address after the window: %s, want ok", got)
		}
	})
}

// handlerFor is the API of o's app under cfg, beside o.h.
func (o *org) handlerFor(cfg http.Config) nethttp.Handler {
	o.t.Helper()

	h, err := http.New(o.app, cfg, testBuild, slog.New(slog.DiscardHandler))
	if err != nil {
		o.t.Fatalf("New under %+v: %v", cfg, err)
	}

	return h
}

// TestSSOStart_countsTheClientBehindATrustedProxy: behind a listed proxy,
// each client is the address the proxy appended to X-Forwarded-For, so a
// client that writes another header each time spends one count of 60, and
// another client behind the same proxy is not held back.
func TestSSOStart_countsTheClientBehindATrustedProxy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())
		proxied := o.handlerFor(http.Config{TrustedProxies: []string{"10.0.0.0/8"}})

		spoofing := func(i int) []string { return []string{fmt.Sprintf("1.1.1.%d, 198.51.100.7", i%250)} }
		if got := o.startsUntilRefused(proxied, sprayer{tag: "spoof", remote: "10.0.0.1:5000", forwarded: spoofing}, 200); got != 60 {
			t.Errorf("one client behind a trusted proxy started %d sign-ins before it was refused, want 60", got)
		}

		if got := o.startFrom(proxied, "10.0.0.1:5000", []string{"203.0.113.9"}, "ada@example.com"); got != "ok" {
			t.Errorf("another client behind the same proxy: %s, want ok", got)
		}
	})
}

// TestSSOStart_believesNoHeaderOfAnyoneButATrustedProxy: a client that
// connects itself, to a server with no list or to one whose list does not
// name its address, picks no address by writing X-Forwarded-For: it spends
// one count of 60 whatever it writes.
func TestSSOStart_believesNoHeaderOfAnyoneButATrustedProxy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())
		naming := func(i int) []string { return []string{fmt.Sprintf("203.0.113.%d", i%250)} }

		for _, tc := range []struct {
			name    string
			handler nethttp.Handler
			remote  string
		}{
			{"with no list", o.h, "198.51.100.7:4000"},
			{"with a list of others", o.handlerFor(http.Config{TrustedProxies: []string{"10.0.0.0/8"}}), "198.51.100.8:4000"},
		} {
			if got := o.startsUntilRefused(tc.handler, sprayer{tag: strings.ReplaceAll(tc.name, " ", ""), remote: tc.remote, forwarded: naming}, 200); got != 60 {
				t.Errorf("a client %s started %d sign-ins before it was refused, want 60", tc.name, got)
			}
		}
	})
}
