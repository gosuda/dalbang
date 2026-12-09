package port

import "context"

// BrowserDialer connects to the browser of a running computer, implemented
// by internal/out/cdp.
type BrowserDialer interface {
	// DialBrowser connects to the DevTools endpoint on GuestBrowserPort of
	// guest, dialling it as often as the protocol needs. ctx bounds the
	// connection and the life of the Browser: when ctx ends, the Browser
	// closes.
	DialBrowser(ctx context.Context, guest GuestDialer) (Browser, error)
}

// Browser drives the computer's browser. Its methods are safe for concurrent
// use. Everything it reads comes from pages, so it comes back as
// UntrustedText. It fills vault values by reference as a FormFiller, the one
// way a value reaches a page.
type Browser interface {
	FormFiller

	// ActiveTab returns the tab in front.
	ActiveTab(ctx context.Context) (BrowserTab, error)

	// Navigate loads url in the active tab and returns the tab once the page
	// has loaded, where redirects took it.
	Navigate(ctx context.Context, url string) (BrowserTab, error)

	// ReadPage returns the active tab's page: its address and its text as a
	// reader shows it, read together, so the text is that of the page at
	// the address. It may cut the text of a long page, but only past its
	// first MiB.
	ReadPage(ctx context.Context) (BrowserPage, error)

	// Close ends the connection; the browser keeps running in the guest.
	Close() error
}

// BrowserTab is one tab of the browser.
type BrowserTab struct {
	// URL is the address of the tab's page, which origin checks compare.
	URL   string
	Title UntrustedText
	// Document names the tab's top-level document. It changes when the tab
	// loads another document and stays while the page changes its own
	// address, so it tells whether the page a fill wrote into is in front.
	Document string
}

// BrowserPage is the text of one page and the address it was read at.
type BrowserPage struct {
	URL  string
	Text UntrustedText
}
