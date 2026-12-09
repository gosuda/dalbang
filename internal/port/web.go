package port

import "context"

// Web fetches pages from the server for the fetch tool, implemented by
// internal/out/fetch. It reaches only public addresses: one that is not,
// before or after a redirect, fails with an *InvalidError for the field
// url, as does a page it cannot read. A server that cannot be reached or
// answers with an error status fails with an error wrapping
// ErrUnavailable.
type Web interface {
	Fetch(ctx context.Context, url string) (WebPage, error)
}

// WebPage is a fetched page. Everything in it comes from the page.
type WebPage struct {
	// URL is where redirects took the request.
	URL      string
	Title    UntrustedText
	Markdown UntrustedText
	// Truncated marks a page whose body was cut at a size cap. The cut
	// splits no text within the first MiB of Markdown: an HTML page is cut
	// between tags, and a text page only past its first MiB.
	Truncated bool
}
