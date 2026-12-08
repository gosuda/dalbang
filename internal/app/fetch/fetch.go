// Package fetch is the server-side GET of the agent's fetch tool: it reads
// a public web page and returns its readable text as Markdown. It hides the
// HTTP client, the guard that keeps requests to public addresses, and the
// reader and converter that turn a page into Markdown.
package fetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	readability "codeberg.org/readeck/go-readability/v2"
	htmltomarkdown "github.com/JohannesKaufmann/html-to-markdown/v2"
	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"golang.org/x/net/html/charset"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/port"
)

const (
	// fetchTimeout bounds a whole fetch, redirects and reading included: the
	// model waits for it, and a page that takes longer is not worth reading.
	fetchTimeout = 20 * time.Second
	dialTimeout  = 10 * time.Second
	// maxBodyBytes caps what is read of a page; the rest is cut.
	maxBodyBytes = 4 << 20
	// maxMarkdownBytes caps what the model gets back, a long article's worth.
	maxMarkdownBytes = 128 << 10
	maxRedirects     = 5
)

// Client fetches pages. It never uses a proxy: a proxy would make the
// connection, so the address checks would guard the wrong one.
type Client struct {
	// transport makes one request each, without following redirects.
	transport http.RoundTripper
	// resolve and dial are the network; dial is called only with an address
	// that passed the checks.
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	dial    func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
}

var _ app.Web = (*Client)(nil)

// New returns a Client on the host's resolver and network.
func New() *Client {
	d := &net.Dialer{Timeout: dialTimeout}

	return newClient(
		func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", addr.String())
		},
	)
}

func newClient(
	resolve func(ctx context.Context, host string) ([]netip.Addr, error),
	dial func(ctx context.Context, addr netip.AddrPort) (net.Conn, error),
) *Client {
	c := &Client{resolve: resolve, dial: dial}
	c.transport = &http.Transport{
		Proxy:                  nil,
		DialContext:            c.dialPublic,
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    dialTimeout,
		ResponseHeaderTimeout:  fetchTimeout,
		MaxResponseHeaderBytes: 64 << 10,
	}

	return c
}

// errRefused marks a request the guard refused, so Fetch reports it as the
// model's mistake rather than an outage.
var errRefused = errors.New("refused")

func checkScheme(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: the scheme %q is not http or https", errRefused, u.Scheme)
	}

	return nil
}

// dialPublic resolves address and connects to it only when every address
// the name resolves to is public, so a name that also points inside cannot
// be raced to the inside address. Redirects dial through here too.
func (c *Client) dialPublic(ctx context.Context, _, address string) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRefused, err)
	}

	portNum, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("%w: port %q: %w", errRefused, portText, err)
	}

	addrs, err := c.addrsOf(ctx, host)
	if err != nil {
		return nil, err
	}

	for _, a := range addrs {
		if !Public(a) {
			return nil, fmt.Errorf("%w: %s resolves to %s, which is not a public address", errRefused, host, a)
		}
	}

	var errs []error
	for _, a := range addrs {
		conn, err := c.dial(ctx, netip.AddrPortFrom(a.Unmap(), uint16(portNum)))
		if err == nil {
			return conn, nil
		}

		errs = append(errs, err)
	}

	return nil, errors.Join(errs...)
}

func (c *Client) addrsOf(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}

	addrs, err := c.resolve(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}

	if len(addrs) == 0 {
		return nil, fmt.Errorf("resolve %s: no addresses", host)
	}

	return addrs, nil
}

// notPublic lists the ranges IsGlobalUnicast and IsPrivate leave in that
// still reach no public host.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),      // this network
	netip.MustParsePrefix("100.64.0.0/10"),  // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),   // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),  // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),    // reserved, broadcast included
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64, which reaches any IPv4 address
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
	netip.MustParsePrefix("2002::/16"),      // 6to4, which embeds any IPv4 address
	netip.MustParsePrefix("100::/64"),       // discard
	netip.MustParsePrefix("2001:db8::/32"),  // documentation
	netip.MustParsePrefix("fec0::/10"),      // deprecated site-local
}

// Public reports whether a is a public unicast address: not loopback,
// private, link-local, carrier-grade NAT, multicast, unspecified or
// reserved, read through an IPv4-mapped IPv6 form.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}

	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}

	return true
}

// Fetch GETs rawURL and returns its readable text as Markdown.
func (c *Client) Fetch(ctx context.Context, rawURL string) (app.WebPage, error) {
	u, err := url.Parse(rawURL)
	if err == nil {
		err = checkScheme(u)
	}

	if err != nil {
		return app.WebPage{}, &port.InvalidError{Field: "url", Reason: err.Error()}
	}

	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	resp, err := c.follow(ctx, u)

	return c.read(resp, err, u.Redacted())
}

// follow GETs u and follows at most maxRedirects redirects, to http or
// https only; the dial of each checks its address again.
func (c *Client) follow(ctx context.Context, u *url.URL) (*http.Response, error) {
	for range maxRedirects + 1 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errRefused, err)
		}

		req.Header.Set("Accept", "text/html, text/plain;q=0.9")

		resp, err := c.transport.RoundTrip(req)
		if err != nil {
			return nil, err
		}

		next, err := resp.Location()
		if resp.StatusCode < 300 || resp.StatusCode >= 400 || errors.Is(err, http.ErrNoLocation) {
			return resp, nil
		}

		_ = resp.Body.Close()

		if err != nil {
			return nil, fmt.Errorf("%w: a redirect to a bad location: %w", errRefused, err)
		}

		if err := checkScheme(next); err != nil {
			return nil, err
		}

		u = next
	}

	return nil, fmt.Errorf("%w: more than %d redirects", errRefused, maxRedirects)
}

// read reads the page of resp, which a GET of where gave or failed with
// err.
func (c *Client) read(resp *http.Response, err error, where string) (app.WebPage, error) {
	switch {
	case errors.Is(err, errRefused):
		return app.WebPage{}, &port.InvalidError{Field: "url", Reason: err.Error()}
	case err != nil:
		return app.WebPage{}, fmt.Errorf("fetch %s: %w: %w", where, port.ErrUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= http.StatusBadRequest {
		return app.WebPage{}, fmt.Errorf("fetch %s: the server answered %s: %w", where, resp.Status, port.ErrUnavailable)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return app.WebPage{}, fmt.Errorf("fetch %s: read the page: %w: %w", where, port.ErrUnavailable, err)
	}

	truncated := len(body) > maxBodyBytes
	if truncated {
		body = body[:maxBodyBytes]
	}

	page, err := markdown(resp, body)
	page.Truncated = page.Truncated || truncated

	return page, err
}

// markdown turns a page's body into Markdown by its media type: HTML
// through the reader, plain text as it is.
func markdown(resp *http.Response, body []byte) (app.WebPage, error) {
	contentType := resp.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(contentType)

	// A charset the reader cannot name leaves the body as it is.
	decoded, err := charset.NewReader(bytes.NewReader(body), contentType)
	if err != nil {
		decoded = bytes.NewReader(body)
	}

	utf8Body, err := io.ReadAll(decoded)
	if err != nil {
		return app.WebPage{}, fmt.Errorf("decode the page: %w", err)
	}

	page := app.WebPage{URL: resp.Request.URL.String()}

	var text []byte

	switch mediaType {
	case "text/html", "application/xhtml+xml", "":
		article, err := readability.FromReader(bytes.NewReader(utf8Body), resp.Request.URL)
		if err != nil || article.Node == nil {
			return app.WebPage{}, &port.InvalidError{Field: "url", Reason: "the page has no readable text"}
		}

		domain := resp.Request.URL.Scheme + "://" + resp.Request.URL.Host
		text, err = htmltomarkdown.ConvertNode(article.Node, converter.WithDomain(domain))
		if err != nil {
			return app.WebPage{}, fmt.Errorf("convert the page to Markdown: %w", err)
		}

		page.Title = port.UntrustedText(article.Title())
	case "text/plain", "text/markdown":
		text = utf8Body
	default:
		return app.WebPage{}, &port.InvalidError{Field: "url", Reason: fmt.Sprintf("the page is %s, which is not HTML or text", mediaType)}
	}

	if len(text) > maxMarkdownBytes {
		text, page.Truncated = cutUTF8(text, maxMarkdownBytes), true
	}

	page.Markdown = port.UntrustedText(text)

	return page, nil
}

// cutUTF8 cuts b, which is longer than n bytes, to at most n bytes
// without splitting a character.
func cutUTF8(b []byte, n int) []byte {
	for n > 0 && !utf8.RuneStart(b[n]) {
		n--
	}

	return b[:n]
}
