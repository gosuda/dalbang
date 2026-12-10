package cdp

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"

	cdproto "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"

	"gosuda.org/dalbang/internal/port"
)

const (
	// loadTimeout bounds Navigate, so a page that never finishes loading
	// still lets it return.
	loadTimeout = 30 * time.Second
	// detachTimeout bounds detaching from a page, which goes on after the
	// call that attached has returned.
	detachTimeout = 5 * time.Second
	// maxPageText caps ReadPage, in bytes of UTF-8.
	maxPageText = 1 << 20
	// isolatedWorld names the world the adapter evaluates in. The page's
	// scripts share the document with it but not the JavaScript objects, so
	// they cannot change what a getter or String.prototype.slice returns.
	isolatedWorld = "dalbang"
)

// pageText is the address of the document and its rendered text, which
// leaves out what CSS hides, as a reader shows it, read in one evaluation so
// the text is the document's at that address. maxPageText UTF-16 units make
// at least as many bytes of UTF-8, so the cut in Go decides the length.
var pageText = fmt.Sprintf(`({url: document.URL, text: (document.body ?? document.documentElement)?.innerText?.slice(0, %d) ?? ""})`, maxPageText)

// browser is one DevTools connection to a computer's browser. It implements
// port.Browser.
type browser struct {
	conn      *conn
	transport http.RoundTripper
}

// ActiveTab returns the page in front: the most recently shown page whose
// document is visible.
func (b *browser) ActiveTab(ctx context.Context) (port.BrowserTab, error) {
	t, err := b.frontTab(ctx)
	if err != nil {
		return port.BrowserTab{}, err
	}

	defer b.detach(ctx, t)

	return t.info(ctx)
}

// Navigate loads address in the tab in front and waits for its load event.
func (b *browser) Navigate(ctx context.Context, address string) (port.BrowserTab, error) {
	if err := checkPageURL(address); err != nil {
		return port.BrowserTab{}, err
	}

	t, err := b.frontTab(ctx)
	if err != nil {
		return port.BrowserTab{}, err
	}

	defer b.detach(ctx, t)

	if err := t.load(ctx, address); err != nil {
		return port.BrowserTab{}, err
	}

	return t.info(ctx)
}

// ReadPage returns the address and the text of the page in front, the text
// cut to maxPageText bytes.
func (b *browser) ReadPage(ctx context.Context) (port.BrowserPage, error) {
	t, err := b.frontTab(ctx)
	if err != nil {
		return port.BrowserPage{}, err
	}

	defer b.detach(ctx, t)

	var page struct {
		URL  string `json:"url"`
		Text string `json:"text"`
	}
	if err := t.evaluate(ctx, pageText, &page); err != nil {
		return port.BrowserPage{}, err
	}

	return port.BrowserPage{Tab: port.TabID(t.id), URL: page.URL, Text: port.UntrustedText(truncateUTF8(page.Text, maxPageText))}, nil
}

// Tabs returns the pages the browser has open.
func (b *browser) Tabs(ctx context.Context) ([]port.TabID, error) {
	ids, err := b.pages(ctx)
	if err != nil {
		return nil, err
	}

	tabs := make([]port.TabID, len(ids))
	for i, id := range ids {
		tabs[i] = port.TabID(id)
	}

	return tabs, nil
}

// Close ends the connection; the browser keeps running.
func (b *browser) Close() error {
	return b.conn.close()
}

// pages returns the ids of the pages the browser has open, in the order of
// /json/list: by when they were last shown, which a page cannot change by
// itself, but a tab opened in the background comes first until it is shown.
func (b *browser) pages(ctx context.Context) ([]target.ID, error) {
	// A Browser that has ended dials the guest no more: its computer may be
	// saving or gone.
	if err := b.conn.failure(); err != nil {
		return nil, err
	}

	var targets []struct {
		ID   target.ID `json:"id"`
		Type string    `json:"type"`
	}

	if err := getJSON(ctx, b.transport, "/json/list", &targets); err != nil {
		return nil, err
	}

	var ids []target.ID

	for _, listed := range targets {
		if listed.Type == "page" {
			ids = append(ids, listed.ID)
		}
	}

	return ids, nil
}

// frontTab attaches to the page in front: the first page of pages whose
// document is visible, which passes over a tab opened in the background.
func (b *browser) frontTab(ctx context.Context) (*tab, error) {
	ids, err := b.pages(ctx)
	if err != nil {
		return nil, err
	}

	for _, id := range ids {
		t, err := b.attach(ctx, id)
		if err != nil {
			return nil, err
		}

		visible, err := t.visible(ctx)
		if err == nil && visible {
			return t, nil
		}

		b.detach(ctx, t)

		if err != nil {
			return nil, err
		}
	}

	return nil, fmt.Errorf("cdp: no page is in front: %w", port.ErrNotFound)
}

// attach opens a flat session to the page id and an isolated world on its
// document. The main frame of a page has the page's target id.
func (b *browser) attach(ctx context.Context, id target.ID) (*tab, error) {
	root := session{conn: b.conn}

	attached, err := cdproto.Call(ctx, root, target.AttachToTarget, target.AttachToTargetParams{TargetID: id, Flatten: new(true)})
	if err != nil {
		return nil, err
	}

	t := &tab{root: root, session: session{conn: b.conn, id: attached.SessionID}, id: id}

	world, err := cdproto.Call(ctx, t.session, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{
		FrameID:   cdproto.FrameID(id),
		WorldName: isolatedWorld,
	})
	if err != nil {
		b.detach(ctx, t)

		return nil, err
	}

	t.world = world.ExecutionContextID

	return t, nil
}

// detach ends t's session after the call that used it has returned, so it
// runs even when the call's context has ended. Nothing waits for the outcome:
// a session that stays attached ends with the connection.
func (b *browser) detach(ctx context.Context, t *tab) {
	ctx = context.WithoutCancel(ctx)

	b.conn.afterwards(func() {
		ctx, cancel := context.WithTimeout(ctx, detachTimeout)
		defer cancel()

		_, _ = cdproto.Call(ctx, t.root, target.DetachFromTarget, target.DetachFromTargetParams{SessionID: t.session.id})
	})
}

// tab is a session attached to one page, with an isolated world on the
// document the page had when it was attached.
type tab struct {
	root    session
	session session
	id      target.ID
	world   runtime.ExecutionContextID
}

func (t *tab) info(ctx context.Context) (port.BrowserTab, error) {
	res, err := cdproto.Call(ctx, t.root, target.GetTargetInfo, target.GetTargetInfoParams{TargetID: t.id})
	if err != nil {
		return port.BrowserTab{}, err
	}

	if res.TargetInfo == nil {
		return port.BrowserTab{}, fmt.Errorf("%w: Target.getTargetInfo has no targetInfo", ErrProtocol)
	}

	doc, err := t.document(ctx)
	if err != nil {
		return port.BrowserTab{}, err
	}

	return port.BrowserTab{ID: port.TabID(t.id), URL: res.TargetInfo.URL, Title: port.UntrustedText(res.TargetInfo.Title), Document: doc}, nil
}

// document names the tab's top-level document by its frame and loader. A
// load of another document gets a new loader; a same-document navigation,
// such as history.pushState, keeps it.
func (t *tab) document(ctx context.Context) (string, error) {
	tree, err := cdproto.Call(ctx, t.session, page.GetFrameTree, cdproto.Empty{})
	if err != nil {
		return "", err
	}

	if tree.FrameTree == nil || tree.FrameTree.Frame == nil {
		return "", fmt.Errorf("%w: Page.getFrameTree has no frame", ErrProtocol)
	}

	return documentID(tree.FrameTree.Frame.ID, tree.FrameTree.Frame.LoaderID), nil
}

// documentID is port.BrowserTab.Document of the document loader loaded in
// frame.
func documentID(frame cdproto.FrameID, loader cdproto.LoaderID) string {
	return string(frame) + "/" + string(loader)
}

func (t *tab) visible(ctx context.Context) (bool, error) {
	var visible bool
	err := t.evaluate(ctx, `document.visibilityState === "visible"`, &visible)

	return visible, err
}

// evaluate runs expression in the isolated world and decodes its value into v.
func (t *tab) evaluate(ctx context.Context, expression string, v any) error {
	res, err := cdproto.Call(ctx, t.session, runtime.Evaluate, runtime.EvaluateParams{
		Expression:    expression,
		ContextID:     t.world,
		ReturnByValue: new(true),
	})

	switch {
	case err != nil:
		return err
	case res.ExceptionDetails != nil:
		return fmt.Errorf("cdp: evaluate in the page: %s", res.ExceptionDetails.Text)
	case res.Result == nil:
		return fmt.Errorf("%w: Runtime.evaluate has no result", ErrProtocol)
	}

	if err := json.Unmarshal(res.Result.Value, v, decodeOptions); err != nil {
		return fmt.Errorf("%w: the value of Runtime.evaluate: %w", ErrProtocol, err)
	}

	return nil
}

// load navigates the tab to address and waits, at most loadTimeout, for the
// load event of the document the navigation commits. Lifecycle events name
// their loader, so the load of the document that was there before cannot end
// the wait.
func (t *tab) load(ctx context.Context, address string) error {
	ctx, cancel := context.WithTimeoutCause(ctx, loadTimeout,
		fmt.Errorf("cdp: %s did not finish loading within %v: %w", address, loadTimeout, context.DeadlineExceeded))
	defer cancel()

	if _, err := cdproto.Call(ctx, t.session, page.Enable, page.EnableParams{}); err != nil {
		return err
	}

	if _, err := cdproto.Call(ctx, t.session, page.SetLifecycleEventsEnabled, page.SetLifecycleEventsEnabledParams{Enabled: true}); err != nil {
		return err
	}

	events, unsubscribe := t.session.Subscribe(page.LifecycleEvent.Method)
	defer unsubscribe()

	nav, err := cdproto.Call(ctx, t.session, page.Navigate, page.NavigateParams{URL: address})

	switch {
	case err != nil:
		return err
	case nav.ErrorText != "":
		return fmt.Errorf("cdp: load %s: %s", address, nav.ErrorText)
	case nav.LoaderID == "":
		// A navigation within the document loads nothing.
		return nil
	}

	return t.awaitLoad(ctx, events, nav)
}

func (t *tab) awaitLoad(ctx context.Context, events <-chan jsontext.Value, nav page.NavigateResult) error {
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case raw, ok := <-events:
			if !ok {
				return t.eventsLost()
			}

			if done, err := loaded(raw, nav); done || err != nil {
				return err
			}
		}
	}
}

// loaded says whether raw is the load event of the document nav committed.
func loaded(raw jsontext.Value, nav page.NavigateResult) (bool, error) {
	var ev page.EventLifecycleEvent
	if err := json.Unmarshal(raw, &ev, decodeOptions); err != nil {
		return false, fmt.Errorf("%w: Page.lifecycleEvent: %w", ErrProtocol, err)
	}

	return ev.Name == "load" && ev.FrameID == nav.FrameID && ev.LoaderID == nav.LoaderID, nil
}

// eventsLost says why a subscription ended before its event came.
func (t *tab) eventsLost() error {
	if err := t.session.conn.failure(); err != nil {
		return err
	}

	return fmt.Errorf("cdp: more than %d page events arrived unread", eventBuffer)
}

// checkPageURL accepts an absolute URL that loads a page. Chrome runs a
// javascript: URL given to Page.navigate in the page in front and reports
// net::ERR_ABORTED, so Navigate would evaluate script instead of loading a
// page. url.Parse lowers the scheme and refuses the tabs and newlines Chrome
// would strip from it.
func checkPageURL(address string) error {
	u, err := url.Parse(address)

	switch {
	case err != nil || !u.IsAbs():
		return &port.InvalidError{Field: "url", Reason: "must be an absolute URL such as https://example.com/"}
	case u.Scheme == "javascript":
		return &port.InvalidError{Field: "url", Reason: "must load a page; a javascript: URL runs script in the page instead"}
	default:
		return nil
	}
}

// truncateUTF8 cuts s to at most n bytes without splitting a character.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}

	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}

	return s[:n]
}
