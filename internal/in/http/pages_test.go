package http_test

import (
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"gosuda.org/dalbang/internal/port"
)

// TestNew_pageRoutes: the page list shows each page's address and no body,
// and a delete hands its use case the page the path names.
func TestNew_pageRoutes(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	pg := f.fakeLibrary.page

	r := newRequest(t, "GET", "/v1/pages", "")
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	rec, got := serve(t, newHandler(t, f), r)
	want := map[string]any{"pages": []any{map[string]any{
		"id": string(pg.ID), "bot_id": string(pg.Bot), "title": pg.Title, "format": "markdown", "access": "link",
		"url":        "/p/" + string(pg.ID),
		"created_at": pg.CreatedAt.UTC().Format(time.RFC3339Nano), "updated_at": pg.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}}}

	if rec.Code != 200 || !reflect.DeepEqual(got, want) {
		t.Errorf("list answered %d %v, want 200 %v", rec.Code, got, want)
	}

	r = newRequest(t, "DELETE", "/v1/pages/"+string(pg.ID), "")
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	if rec, _ := serve(t, newHandler(t, f), r); rec.Code != 204 || !reflect.DeepEqual(f.fakeLibrary.recorded(), []any{deletePageCall{f.principal, pg.ID}}) {
		t.Errorf("delete answered %d with calls %+v, want 204 deleting %s", rec.Code, f.fakeLibrary.recorded(), pg.ID)
	}
}

// TestNew_pageViewer: /p/<id> asks for the page as the account the bearer
// token signs in, and as no one without a token or with one that signs in
// no account. An expired token is refused before any page is read.
func TestNew_pageViewer(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, authorization string
		authErr             error
		wantStatus          int
		// wantViewer is whether the page is asked for as the principal;
		// false asks for it as no one.
		wantViewer bool
	}{
		{"no token", "", nil, 200, false},
		{"signed in", "Bearer <token>", nil, 200, true},
		{"unknown token", "Bearer not-a-token", nil, 200, false},
		{"another scheme", "Basic <token>", nil, 200, false},
		{"revoked", "Bearer <token>", port.ErrUnauthenticated, 200, false},
		{"expired", "Bearer <token>", port.ErrExpired, 410, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			f.authErr = tc.authErr
			id := f.fakeLibrary.page.ID

			r := newRequest(t, "GET", "/p/"+string(id), "")
			if tc.authorization != "" {
				r.Header.Set("Authorization", strings.ReplaceAll(tc.authorization, "<token>", f.accessToken))
			}

			rec := httptest.NewRecorder()
			newHandler(t, f).ServeHTTP(rec, r)

			calls := f.fakeLibrary.recorded()

			if rec.Code != tc.wantStatus {
				t.Fatalf("answered %d %s, want %d", rec.Code, rec.Body, tc.wantStatus)
			}

			if tc.wantStatus != 200 {
				if len(calls) != 0 {
					t.Errorf("a refused token still read the page: %+v", calls)
				}

				return
			}

			var want *port.Principal
			if tc.wantViewer {
				want = &f.principal
			}

			if !reflect.DeepEqual(calls, []any{viewPageCall{want, id}}) {
				t.Errorf("the page was asked for with %+v, want viewer %v", calls, want)
			}
		})
	}
}

// TestNew_pageNotFound: a page the use case refuses answers the error
// contract's not_found, as an unknown one does.
func TestNew_pageNotFound(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	f.fakeLibrary.err = port.ErrNotFound

	rec, got := serve(t, newHandler(t, f), newRequest(t, "GET", "/p/"+string(port.NewPageID()), ""))

	if rec.Code != 404 || got["code"] != "not_found" || rec.Header().Get("Content-Security-Policy") != "" {
		t.Errorf("answered %d %v, want 404 not_found as JSON", rec.Code, got)
	}
}

// TestNew_pageRunsNoScript: a page that tries to run script cannot. A
// Markdown page's script is escaped into text, as are its other raw HTML
// and its javascript: link; an HTML page, served as written, arrives under a
// sandbox that allows no script and gives it no origin of the app's, with
// the headers that keep it from being sniffed, leaking its address, or
// being kept.
func TestNew_pageRunsNoScript(t *testing.T) {
	t.Parallel()

	attack := "<script>fetch('/v1/me')</script>"

	t.Run("markdown", func(t *testing.T) {
		t.Parallel()

		f := newFakeApp()
		f.fakeLibrary.page.Title = "Notes</title><script>alert(1)</script>"
		f.fakeLibrary.page.Body = port.UntrustedText("# Notes\n\nInline " + attack + " here.\n\n" + attack + "\n\n" +
			"<img src=x onerror=alert(1)>\n\n[click](javascript:alert(1))\n")

		rec := viewPage(t, f)
		doc, err := html.Parse(rec.Body)
		if err != nil {
			t.Fatalf("the page is no HTML: %v", err)
		}

		wantInert(t, doc)

		if !strings.Contains(textOf(doc), attack) {
			t.Errorf("the page does not show the script as text: %s", rec.Body)
		}
	})

	t.Run("html", func(t *testing.T) {
		t.Parallel()

		f := newFakeApp()
		f.fakeLibrary.page.Format = port.PageHTML
		f.fakeLibrary.page.Body = port.UntrustedText("<!DOCTYPE html><p>Hi</p>" + attack)

		rec := viewPage(t, f)

		if rec.Body.String() != string(f.fakeLibrary.page.Body) {
			t.Errorf("the page is served as %q, want it as written", rec.Body)
		}

		policy := directives(rec.Header().Get("Content-Security-Policy"))
		if sandbox, ok := policy["sandbox"]; !ok || len(sandbox) != 0 {
			t.Errorf("the page's sandbox is %q (present %v), want one that allows nothing", sandbox, ok)
		}

		if !slices.Equal(policy["default-src"], []string{"'none'"}) || policy["script-src"] != nil {
			t.Errorf("the page may fetch or run script: %v", policy)
		}
	})
}

// wantInert fails the test unless doc holds no element that runs script:
// no script or img element, no event handler, no javascript: address.
func wantInert(t *testing.T, doc *html.Node) {
	t.Helper()

	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}

		if n.Data == "script" || n.Data == "img" {
			t.Errorf("the rendered page holds a %s element", n.Data)
		}

		for _, a := range n.Attr {
			if strings.HasPrefix(a.Key, "on") || strings.Contains(strings.ToLower(a.Val), "javascript:") {
				t.Errorf("a %s element has %s=%q", n.Data, a.Key, a.Val)
			}
		}
	}
}

func viewPage(t *testing.T, f *fakeApp) *httptest.ResponseRecorder {
	t.Helper()

	rec := httptest.NewRecorder()
	newHandler(t, f).ServeHTTP(rec, newRequest(t, "GET", "/p/"+string(f.fakeLibrary.page.ID), ""))

	want := map[string]string{
		"Content-Type":                 "text/html; charset=utf-8",
		"X-Content-Type-Options":       "nosniff",
		"Referrer-Policy":              "no-referrer",
		"Cache-Control":                "no-store",
		"Cross-Origin-Resource-Policy": "same-origin",
	}
	for name, value := range want {
		if got := rec.Header().Get(name); got != value {
			t.Errorf("%s: %q, want %q", name, got, value)
		}
	}

	if rec.Code != 200 {
		t.Fatalf("answered %d %s, want 200", rec.Code, rec.Body)
	}

	return rec
}

// directives parses a Content-Security-Policy into its directives' values.
func directives(policy string) map[string][]string {
	parsed := map[string][]string{}

	for d := range strings.SplitSeq(policy, ";") {
		fields := strings.Fields(d)
		if len(fields) > 0 {
			parsed[strings.ToLower(fields[0])] = fields[1:]
		}
	}

	return parsed
}

func textOf(n *html.Node) string {
	var b strings.Builder

	for d := range n.Descendants() {
		if d.Type == html.TextNode {
			b.WriteString(d.Data)
		}
	}

	return b.String()
}
