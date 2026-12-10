package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// maxPageText caps the text of a page the browser and fetch tools return.
const maxPageText = 128 << 10

const (
	// browserStart bounds the wait for a browser the tool opened to serve
	// its DevTools. Chromium serves them within seconds of its start.
	browserStart = 30 * time.Second
	browserPoll  = 250 * time.Millisecond
)

type browserAction string

const (
	browserNavigate  browserAction = "navigate"
	browserActiveTab browserAction = "active_tab"
	browserReadPage  browserAction = "read_page"
)

type browserArgs struct {
	Action browserAction `json:"action"`
	URL    string        `json:"url,omitempty"`
	// page is the address the tab in front showed when a call on the
	// current page was admitted. Rules matched the call on its target, so
	// the call runs only while the tab stays on that target.
	page string
}

// onAdmittedPage refuses a call on the current page once the tab in front
// shows url, at another target than the page the call was admitted on.
func (a browserArgs) onAdmittedPage(url string) error {
	if callTarget(port.TargetDomain, url) != callTarget(port.TargetDomain, a.page) {
		return errLeftPage
	}

	return nil
}

// onCurrentPage runs a, an action on the current page, with b, and returns
// what it read only while the tab in front stays on the page a was admitted
// on.
func (a browserArgs) onCurrentPage(ctx context.Context, env *taskEnv, b port.Browser) (toolResult, error) {
	if a.Action == browserActiveTab {
		tab, err := b.ActiveTab(ctx)
		if err != nil {
			return toolResult{}, err
		}

		if err := a.onAdmittedPage(tab.URL); err != nil {
			return toolResult{}, err
		}

		return tabResult(tab), nil
	}

	page, err := b.ReadPage(ctx)
	if err != nil {
		return toolResult{}, err
	}

	if err := a.onAdmittedPage(page.URL); err != nil {
		return toolResult{}, err
	}

	shown, err := env.pageText(ctx, page.Text, false)
	if err != nil {
		return toolResult{}, err
	}

	return textResult(shown), nil
}

// errLeftPage refuses a call on the current page whose tab moved to another
// target after the call was admitted.
var errLeftPage = errors.New("the tab in front left the page the call was allowed on, so the call did not run")

func (browserArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"action": {
				"type": "string",
				"enum": ["navigate", "active_tab", "read_page"],
				"description": "navigate the active tab to url, tell which page the active tab shows, or read its text."
			},
			"url": {"type": "string", "description": "The http or https address to navigate to."}
		},
		"required": ["action"],
		"additionalProperties": false
	}`)
}

func (a browserArgs) Validate() error {
	switch a.Action {
	case browserNavigate:
		return checkWebURL(a.URL)
	case browserActiveTab, browserReadPage:
		if a.URL != "" {
			return &port.InvalidError{Field: "url", Reason: "is only for navigate"}
		}

		return nil
	default:
		return &port.InvalidError{Field: "action", Reason: "must be navigate, active_tab or read_page"}
	}
}

func checkWebURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return &port.InvalidError{Field: "url", Reason: "must be an http or https URL"}
	}

	return nil
}

var browserTool = typedTool[browserArgs]{
	Name:        "browser",
	Description: "Drive the computer's web browser: open a page in the active tab, see which page it shows, or read its text.",
	Effect:      port.EffectExternal,
	Untrusted:   true,
	run: func(ctx context.Context, env *taskEnv, a browserArgs) (toolResult, error) {
		m, r, err := env.computer(ctx)
		if err != nil {
			return toolResult{}, err
		}

		b, err := env.browser(ctx, r.comp)
		if err != nil {
			return toolResult{}, err
		}
		defer b.Close()

		// The hold is checked after the read, and a fill holds before it
		// writes, so no read of a page with a short value on it gets past.
		// A failed read is refused too, as its error can quote the page.
		if a.Action != browserNavigate {
			res, err := a.onCurrentPage(ctx, env, b)
			if m.pageHeld() {
				return toolResult{}, errPageHeld
			}

			return res, err
		}

		tab, err := b.Navigate(ctx, a.URL)
		if err != nil {
			return toolResult{}, err
		}

		if m.landed(tab.URL) {
			return toolResult{}, errPageHeld
		}

		return tabResult(tab), nil
	},
	// A card names the page in front by the target rules matched, not by
	// its whole address, which the page writes.
	describe: func(a browserArgs) (string, string) {
		if a.Action == browserNavigate {
			return "Use the browser", a.URL
		}

		return "Use the browser on the page in front", callTarget(port.TargetDomain, a.page).Value
	},
	// A page load reaches its address, and its URL can carry data out.
	effect: func(a browserArgs) port.EffectClass {
		if a.Action == browserNavigate {
			return port.EffectExternal
		}

		return port.EffectWrite
	},
	targets: port.TargetDomain,
	// A call on the current page acts on the page the tab in front shows.
	target: func(a browserArgs) string {
		if a.Action == browserNavigate {
			return a.URL
		}

		return a.page
	},
	resolve: func(ctx context.Context, env *taskEnv, a browserArgs) (browserArgs, bool, error) {
		if a.Action == browserNavigate {
			return a, true, nil
		}

		var err error
		a.page, err = env.frontURL(ctx)

		return a, err == nil, err
	},
}

// errPageHeld refuses what the browser shows of a page while a value a fill
// wrote may be on it unmasked. It quotes nothing of the page.
var errPageHeld = fmt.Errorf("a fill wrote a value shorter than %d bytes, which no mask can hide, "+
	"so the browser shows no page text or address until navigate opens a page at another site than the fill's", port.MinMaskedBytes)

// holdPages holds back every page text and address the browser shows,
// until navigate opens a page outside sites.
func (m *machine) holdPages(sites []string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.shortFills = append(m.shortFills, sites...)
}

// unholdPages takes back what holdPages(sites) held, for a fill that wrote
// nothing.
func (m *machine) unholdPages(sites []string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, site := range sites {
		if i := slices.Index(m.shortFills, site); i >= 0 {
			m.shortFills = slices.Delete(m.shortFills, i, i+1)
		}
	}
}

// heldPages returns the sites holdPages holds, for a checkpoint to keep.
func (m *machine) heldPages() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.shortFills)
}

// restorePageHolds makes sites, the held sites a checkpoint kept, all that
// the computer restored from it holds.
func (m *machine) restorePageHolds(sites []string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.shortFills = slices.Clone(sites)
}

// errScreenHeld refuses the computer while the tab in front may show a
// page a fill wrote vault values into. It quotes nothing of the page.
var errScreenHeld = errors.New("a fill wrote vault values into the page the browser shows in front, and a page can draw them outside " +
	"the fields the fill masked, so the computer shows and does nothing while that page is in front; " +
	"open another page with the browser tool's navigate, or ask the person to take over the screen")

// holdScreen holds back every screenshot while the tab in front shows doc.
func (m *machine) holdScreen(doc string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.filledDocuments = append(m.filledDocuments, doc)
}

// unholdScreen takes back what holdScreen(doc) held, for a fill that wrote
// nothing.
func (m *machine) unholdScreen(doc string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if i := slices.Index(m.filledDocuments, doc); i >= 0 {
		m.filledDocuments = slices.Delete(m.filledDocuments, i, i+1)
	}
}

// screenHeld returns errScreenHeld while the tab in front of r's browser
// shows a document a fill wrote into, and while a fill holds the screen and
// the tab in front cannot be read.
func (env *taskEnv) screenHeld(ctx context.Context, m *machine, r *running) error {
	m.mu.Lock()
	docs := slices.Clone(m.filledDocuments)
	m.mu.Unlock()

	if len(docs) == 0 {
		return nil
	}

	b, err := env.r.a.browsers.DialBrowser(ctx, r.comp)
	if err != nil {
		return cmp.Or(context.Cause(ctx), errScreenHeld)
	}
	defer b.Close()

	tab, err := b.ActiveTab(ctx)
	if err != nil {
		return cmp.Or(context.Cause(ctx), errScreenHeld)
	}

	if slices.Contains(docs, tab.Document) {
		return errScreenHeld
	}

	return nil
}

// pageHeld reports whether a value too short to mask may be on a page the
// browser shows.
func (m *machine) pageHeld() bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.shortFills) > 0
}

// landed ends every hold once navigate took the tab to url, an http or
// https page at none of the held sites, and reports whether a hold stays.
// A fresh load there carries nothing the filled page showed.
func (m *machine) landed(url string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	if checkWebURL(url) == nil && !slices.Contains(m.shortFills, urlDomain(url)) {
		m.shortFills = nil
	}

	return len(m.shortFills) > 0
}

// browser connects to comp's browser. Nothing opens the browser at boot,
// and a person may close it on the live screen, so a browser that does not
// answer is opened, and the tool waits up to browserStart for it to serve.
func (env *taskEnv) browser(ctx context.Context, comp port.Computer) (port.Browser, error) {
	return dialOpening(ctx, comp, env.r.a.browsers.DialBrowser)
}

// dialOpening connects to comp's browser with dial, opening the browser
// when it does not answer and waiting up to browserStart for it to serve:
// the browser tool and the meeting tools connect alike.
func dialOpening[T any](ctx context.Context, comp port.Computer, dial func(context.Context, port.GuestDialer) (T, error)) (T, error) {
	var none T

	b, err := dial(ctx, comp)
	if err == nil {
		return b, nil
	}

	if launchErr := openBrowser(ctx, comp); launchErr != nil {
		return none, fmt.Errorf("connect to the browser: %w; open it: %w", err, launchErr)
	}

	deadline := time.NewTimer(browserStart)
	defer deadline.Stop()

	poll := time.NewTicker(browserPoll)
	defer poll.Stop()

	for {
		select {
		case <-ctx.Done():
			return none, context.Cause(ctx)
		case <-deadline.C:
			return none, fmt.Errorf("the browser did not start within %s: %w", browserStart, err)
		case <-poll.C:
		}

		if b, err = dial(ctx, comp); err == nil {
			return b, nil
		}
	}
}

// openBrowser starts the browser wrapper as the desktop user. The launch
// detaches from its command, since a command still running would block a
// checkpoint.
func openBrowser(ctx context.Context, comp port.Computer) error {
	launch := port.ExecSpec{Argv: []string{"sh", "-c", `setsid -f "$@" </dev/null >/dev/null 2>&1`, "sh", port.GuestBrowserCommand}}

	status, err := comp.Exec(ctx, launch)
	if err == nil && status != 0 {
		return fmt.Errorf("exit status %d", status)
	}

	return err
}

func tabResult(tab port.BrowserTab) toolResult {
	return textResult(fmt.Sprintf("URL: %s\nTitle: %s", tab.URL, tab.Title))
}

// pageText returns text, a page's, with every vault value masked, cut at
// maxPageText bytes, with a note of the cut when it cut, or when more says
// the browser or fetch already left part of the page out. Their cut splits
// no text within the page's first MiB (port.Browser.ReadPage,
// port.WebPage), which holds maxPageText and scrubMargin, so a value that
// starts in what is shown is whole in text.
func (env *taskEnv) pageText(ctx context.Context, text port.UntrustedText, more bool) (string, error) {
	s, err := env.scrubber(ctx)
	if err != nil {
		return "", err
	}

	out, shown := s.scrub([]byte(text), maxPageText)
	if more || shown < len(text) {
		out = append(out, "\n[the rest of the page was cut]"...)
	}

	return string(out), nil
}

type fetchArgs struct {
	URL string `json:"url"`
}

func (fetchArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {"url": {"type": "string", "description": "The http or https address of a public page."}},
		"required": ["url"],
		"additionalProperties": false
	}`)
}

func (a fetchArgs) Validate() error { return checkWebURL(a.URL) }

var fetchTool = typedTool[fetchArgs]{
	Name:        "fetch",
	Description: "Fetch a public web page from the server, without the computer, and read its main text as Markdown.",
	Effect:      port.EffectExternal,
	Untrusted:   true,
	run: func(ctx context.Context, env *taskEnv, a fetchArgs) (toolResult, error) {
		page, err := env.r.a.web.Fetch(ctx, a.URL)
		if err != nil {
			return toolResult{}, err
		}

		text, err := env.pageText(ctx, page.Markdown, page.Truncated)
		if err != nil {
			return toolResult{}, err
		}

		return textResult(fmt.Sprintf("URL: %s\nTitle: %s\n\n%s", page.URL, page.Title, text)), nil
	},
	describe: func(a fetchArgs) (string, string) { return "Fetch a page", a.URL },
	targets:  port.TargetDomain,
	target:   func(a fetchArgs) string { return a.URL },
}

type mediaArgs struct {
	Prompt string `json:"prompt"`
}

func (mediaArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {"prompt": {"type": "string", "description": "What to make, in words."}},
		"required": ["prompt"],
		"additionalProperties": false
	}`)
}

func (a mediaArgs) Validate() error {
	return port.MediaRequest{Kind: port.MediaImage, Prompt: a.Prompt}.Validate()
}

// mediaTool is the tool for one kind of media, offered when the deployment
// makes that kind.
type mediaTool struct {
	kind port.MediaKind
	tool tool
}

var mediaTools = []mediaTool{
	{port.MediaImage, newMediaTool("generate_image", "Make an image from a prompt and save it in ~/Downloads on the computer.", port.MediaImage)},
	{port.MediaVideo, newMediaTool("generate_video", "Make a short video from a prompt and save it in ~/Downloads on the computer.", port.MediaVideo)},
}

func newMediaTool(name port.ToolName, description string, kind port.MediaKind) tool {
	return typedTool[mediaArgs]{
		Name: name, Description: description, Effect: port.EffectExternal,
		run: func(ctx context.Context, env *taskEnv, a mediaArgs) (toolResult, error) {
			made, err := env.r.a.media.Generate(ctx, port.MediaRequest{Kind: kind, Prompt: a.Prompt})
			if err != nil {
				return toolResult{}, err
			}

			saved, err := env.save(ctx, kind, made)
			if err != nil {
				return toolResult{}, err
			}

			res := textResult(fmt.Sprintf("Made the %s %s (%s) and saved it on the computer as %s.", kind, made.Blob, made.MediaType, saved))
			if made.MediaType == "image/png" && env.caps.ImageInput {
				res.parts = append(res.parts, port.ImagePart{PNG: made.Blob})
			}

			return res, nil
		},
		describe: func(mediaArgs) (string, string) { return fmt.Sprintf("Make %s", kind), "" },
	}
}
