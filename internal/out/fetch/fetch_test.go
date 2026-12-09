package fetch

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// publicAddr stands for a public host in the tests; the test dialer sends
// its connections to a local server.
var publicAddr = netip.MustParseAddr("93.184.216.34")

// TestPublic: the guard refuses loopback, private, link-local, carrier-grade
// NAT, multicast, unspecified and reserved addresses, in IPv4, IPv6 and
// IPv4-mapped IPv6 forms, and accepts public unicast ones.
func TestPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"93.184.216.34":        true,
		"1.1.1.1":              true,
		"2606:4700:4700::1111": true,
		"127.0.0.1":            false,
		"127.8.9.10":           false,
		"10.0.0.1":             false,
		"172.16.5.4":           false,
		"192.168.1.1":          false,
		"169.254.169.254":      false,
		"100.64.0.1":           false,
		"100.127.255.254":      false,
		"0.0.0.0":              false,
		"0.1.2.3":              false,
		"224.0.0.1":            false,
		"255.255.255.255":      false,
		"240.0.0.1":            false,
		"198.18.0.1":           false,
		"::1":                  false,
		"::":                   false,
		"fe80::1":              false,
		"fc00::1":              false,
		"fd12:3456::1":         false,
		"ff02::1":              false,
		"::ffff:127.0.0.1":     false,
		"::ffff:10.0.0.1":      false,
		"::ffff:93.184.216.34": true,
		"64:ff9b::a00:1":       false,
		"2002:7f00:1::1":       false,
	} {
		if got := Public(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Public(%s) = %v, want %v", addr, got, want)
		}
	}
}

// guarded returns a Client whose resolver answers from names and whose
// dialer sends connections to publicAddr to server, failing the test on a
// dial anywhere else. dials counts the dials.
func guarded(t *testing.T, names map[string]netip.Addr, server *httptest.Server) (*Client, *atomic.Int32) {
	t.Helper()

	var dials atomic.Int32

	resolve := func(_ context.Context, host string) ([]netip.Addr, error) {
		if a, ok := names[host]; ok {
			return []netip.Addr{a}, nil
		}

		return nil, errors.New("no such host")
	}
	dial := func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
		dials.Add(1)

		if addr.Addr() != publicAddr || server == nil {
			t.Errorf("dialled %s, which passed no check", addr)

			return nil, errors.New("unexpected dial")
		}

		var d net.Dialer

		return d.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}

	return newClient(resolve, dial), &dials
}

func wantRefused(t *testing.T, err error) {
	t.Helper()

	var invalid *port.InvalidError
	if !errors.As(err, &invalid) || invalid.Field != "url" {
		t.Errorf("the fetch failed with %v, want an invalid url", err)
	}
}

// TestFetch_refusesInsideAddresses: a URL naming an address that is not
// public is refused before any connection.
func TestFetch_refusesInsideAddresses(t *testing.T) {
	for _, u := range []string{
		"http://127.0.0.1/",
		"http://10.0.0.1/",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/",
		"http://224.0.0.1/",
		"http://0.0.0.0:8080/",
		"http://[::1]/",
		"http://[::ffff:127.0.0.1]/",
		"http://[fe80::1]/",
	} {
		c, dials := guarded(t, nil, nil)

		_, err := c.Fetch(t.Context(), u)
		wantRefused(t, err)

		if dials.Load() != 0 {
			t.Errorf("%s: %d dials, want none", u, dials.Load())
		}
	}
}

// TestFetch_refusesNameResolvingInside: a name that resolves to a private
// address is refused after resolution, without a connection.
func TestFetch_refusesNameResolvingInside(t *testing.T) {
	c, dials := guarded(t, map[string]netip.Addr{"intranet.example": netip.MustParseAddr("10.1.2.3")}, nil)

	_, err := c.Fetch(t.Context(), "http://intranet.example/admin")
	wantRefused(t, err)

	if dials.Load() != 0 {
		t.Errorf("%d dials, want none", dials.Load())
	}
}

// TestFetch_refusesRedirectInside: a public page that redirects to the
// loopback, or to a name that resolves inside, is refused at the redirect,
// and the inside address is never reached.
func TestFetch_refusesRedirectInside(t *testing.T) {
	var secret atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("/secret", func(http.ResponseWriter, *http.Request) { secret.Add(1) })
	server := httptest.NewServer(mux)
	defer server.Close()

	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	mux.HandleFunc("/to-loopback", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:"+port+"/secret", http.StatusFound)
	})
	mux.HandleFunc("/to-intranet", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://intranet.example:"+port+"/secret", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/to-file", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
	})

	names := map[string]netip.Addr{"public.example": publicAddr, "intranet.example": netip.MustParseAddr("10.9.8.7")}

	for _, path := range []string{"/to-loopback", "/to-intranet", "/to-file"} {
		c, dials := guarded(t, names, server)

		_, err := c.Fetch(t.Context(), "http://public.example:"+port+path)
		wantRefused(t, err)

		if dials.Load() != 1 {
			t.Errorf("%s: %d dials, want only the first page's", path, dials.Load())
		}
	}

	if secret.Load() != 0 {
		t.Errorf("the inside address was reached %d times", secret.Load())
	}
}

// TestFetch_readsArticle: a public page comes back as its title and its
// main text in Markdown, where redirects took it.
func TestFetch_readsArticle(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/post", http.StatusFound) })
	mux.HandleFunc("/post", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(article))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	c, _ := guarded(t, map[string]netip.Addr{"public.example": publicAddr}, server)

	page, err := c.Fetch(t.Context(), "http://public.example:"+port+"/old")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if page.Title != "Moon rocks" || !strings.HasSuffix(page.URL, "/post") {
		t.Errorf("the page is %q at %s, want Moon rocks at /post", page.Title, page.URL)
	}

	if !strings.Contains(string(page.Markdown), "**basalt**") || strings.Contains(string(page.Markdown), "<p>") {
		t.Errorf("the Markdown is %q, want the article's text with basalt in bold", page.Markdown)
	}
}

// TestFetch_cutSplitsNoText: a page longer than the cap is cut, only past
// the first MiB of its Markdown, which the app cuts itself, and the cut
// splits no text, so a word that stands across it, which could be a secret
// the app masks only whole, is left out rather than shown in part.
func TestFetch_cutSplitsNoText(t *testing.T) {
	word := rand.Text()
	head := "<!doctype html><html><head><title>Moon rocks</title></head><body><article><h1>Moon rocks</h1>\n"
	para := "<p>The maria are made of basalt, which flowed from the Moon's mantle and cooled into dark plains.</p>\n"
	paras := strings.Repeat(para, (maxBodyBytes-len(head)-len(word))/len(para))
	pad := strings.Repeat(" ", maxBodyBytes-len(word)/2-len(head)-len(paras)-len("<p>"))
	body := head + paras + pad + "<p>" + word + " was found there.</p>" + strings.Repeat(para, 10) + "</article></body></html>"

	mux := http.NewServeMux()
	mux.HandleFunc("/long", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(body))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	c, _ := guarded(t, map[string]netip.Addr{"public.example": publicAddr}, server)

	page, err := c.Fetch(t.Context(), "http://public.example:"+port+"/long")
	if err != nil || !page.Truncated || len(page.Markdown) <= 1<<20 {
		t.Fatalf("Fetch = truncated %v, %d bytes of Markdown, %v; want the article cut only past its first MiB", page.Truncated, len(page.Markdown), err)
	}

	if md := string(page.Markdown); strings.Contains(md, word[:4]) {
		t.Errorf("the Markdown ends %q, which shows part of the word the cut fell in", md[max(len(md)-80, 0):])
	}
}

const article = `<!doctype html><html><head><title>Moon rocks</title></head><body>
<nav><a href="/">Home</a></nav>
<article><h1>Moon rocks</h1>
<p>The maria are made of <b>basalt</b>, which flowed from the Moon's mantle billions of years ago and cooled into the dark plains seen from Earth.</p>
<p>The highlands are older and lighter, made mostly of anorthosite that floated to the top of an early magma ocean as it cooled and set.</p>
<p>Samples brought back by the Apollo missions let geologists date both, and the dates tell how the Moon formed and changed.</p>
</article></body></html>`
