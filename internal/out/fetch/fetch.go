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
	"net/http"
	"net/url"
	"time"

	readability "codeberg.org/readeck/go-readability/v2"
	htmltomarkdown "github.com/JohannesKaufmann/html-to-markdown/v2"
	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"golang.org/x/net/html/charset"

	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/port"
)

const (
	// fetchTimeout bounds a whole fetch, redirects and reading included: the
	// model waits for it, and a page that takes longer is not worth reading.
	fetchTimeout = 20 * time.Second
	dialTimeout  = 10 * time.Second
	// maxBodyBytes caps what is read of a page; the rest is cut.
	maxBodyBytes = 4 << 20
	maxRedirects = 5
)

// Client fetches pages from public addresses only.
type Client struct {
	// transport makes one request each, without following redirects.
	transport http.RoundTripper
}

var _ port.Web = (*Client)(nil)

// New returns a Client on the host's resolver and network.
func New() *Client {
	return newClient(egress.System())
}

func newClient(d egress.Dialer) *Client {
	return &Client{transport: &http.Transport{
		Proxy:                  nil,
		DialContext:            d.DialContext,
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    dialTimeout,
		ResponseHeaderTimeout:  fetchTimeout,
		MaxResponseHeaderBytes: 64 << 10,
	}}
}

func checkScheme(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: the scheme %q is not http or https", egress.ErrRefused, u.Scheme)
	}

	return nil
}

// Fetch GETs rawURL and returns its readable text as Markdown.
func (c *Client) Fetch(ctx context.Context, rawURL string) (port.WebPage, error) {
	u, err := url.Parse(rawURL)
	if err == nil {
		err = checkScheme(u)
	}

	if err != nil {
		return port.WebPage{}, &port.InvalidError{Field: "url", Reason: err.Error()}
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
			return nil, fmt.Errorf("%w: %w", egress.ErrRefused, err)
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
			return nil, fmt.Errorf("%w: a redirect to a bad location: %w", egress.ErrRefused, err)
		}

		if err := checkScheme(next); err != nil {
			return nil, err
		}

		u = next
	}

	return nil, fmt.Errorf("%w: more than %d redirects", egress.ErrRefused, maxRedirects)
}

// read reads the page of resp, which a GET of where gave or failed with
// err.
func (c *Client) read(resp *http.Response, err error, where string) (port.WebPage, error) {
	switch {
	case errors.Is(err, egress.ErrRefused):
		return port.WebPage{}, &port.InvalidError{Field: "url", Reason: err.Error()}
	case err != nil:
		return port.WebPage{}, fmt.Errorf("fetch %s: %w: %w", where, port.ErrUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= http.StatusBadRequest {
		return port.WebPage{}, fmt.Errorf("fetch %s: the server answered %s: %w", where, resp.Status, port.ErrUnavailable)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return port.WebPage{}, fmt.Errorf("fetch %s: read the page: %w: %w", where, port.ErrUnavailable, err)
	}

	truncated := len(body) > maxBodyBytes
	if truncated {
		body = body[:maxBodyBytes]
	}

	return markdown(resp, body, truncated)
}

// markdown turns a page's body into Markdown by its media type: HTML
// through the reader, plain text as it is. Of a body truncated at the cap,
// an HTML page keeps what stands before its last tag, so the cut splits no
// text, a value the app masks included.
func markdown(resp *http.Response, body []byte, truncated bool) (port.WebPage, error) {
	contentType := resp.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(contentType)

	// A charset the reader cannot name leaves the body as it is.
	decoded, err := charset.NewReader(bytes.NewReader(body), contentType)
	if err != nil {
		decoded = bytes.NewReader(body)
	}

	utf8Body, err := io.ReadAll(decoded)
	if err != nil {
		return port.WebPage{}, fmt.Errorf("decode the page: %w", err)
	}

	page := port.WebPage{URL: resp.Request.URL.String(), Truncated: truncated}

	var text []byte

	switch mediaType {
	case "text/html", "application/xhtml+xml", "":
		if truncated {
			utf8Body = utf8Body[:max(bytes.LastIndexByte(utf8Body, '<'), 0)]
		}

		article, err := readability.FromReader(bytes.NewReader(utf8Body), resp.Request.URL)
		if err != nil || article.Node == nil {
			return port.WebPage{}, &port.InvalidError{Field: "url", Reason: "the page has no readable text"}
		}

		domain := resp.Request.URL.Scheme + "://" + resp.Request.URL.Host
		text, err = htmltomarkdown.ConvertNode(article.Node, converter.WithDomain(domain))
		if err != nil {
			return port.WebPage{}, fmt.Errorf("convert the page to Markdown: %w", err)
		}

		page.Title = port.UntrustedText(article.Title())
	case "text/plain", "text/markdown":
		text = utf8Body
	default:
		return port.WebPage{}, &port.InvalidError{Field: "url", Reason: fmt.Sprintf("the page is %s, which is not HTML or text", mediaType)}
	}

	page.Markdown = port.UntrustedText(text)

	return page, nil
}
