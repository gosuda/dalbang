package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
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
}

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
		_, r, err := env.computer(ctx)
		if err != nil {
			return toolResult{}, err
		}

		b, err := env.browser(ctx, r.comp)
		if err != nil {
			return toolResult{}, err
		}
		defer b.Close()

		switch a.Action {
		case browserNavigate:
			tab, err := b.Navigate(ctx, a.URL)
			if err != nil {
				return toolResult{}, err
			}

			return tabResult(tab), nil
		case browserActiveTab:
			tab, err := b.ActiveTab(ctx)
			if err != nil {
				return toolResult{}, err
			}

			return tabResult(tab), nil
		default:
			text, err := b.ReadPage(ctx)
			if err != nil {
				return toolResult{}, err
			}

			shown, err := env.pageText(ctx, text, false)
			if err != nil {
				return toolResult{}, err
			}

			return textResult(shown), nil
		}
	},
	describe: func(a browserArgs) (string, string) { return "Use the browser", a.URL },
	// A page load reaches its address, and its URL can carry data out.
	effect: func(a browserArgs) port.EffectClass {
		if a.Action == browserNavigate {
			return port.EffectExternal
		}

		return port.EffectWrite
	},
	targets: port.TargetDomain,
	target:  func(a browserArgs) string { return a.URL },
}

// browser connects to comp's browser. Nothing opens the browser at boot,
// and a person may close it on the live screen, so a browser that does not
// answer is opened, and the tool waits up to browserStart for it to serve.
func (env *taskEnv) browser(ctx context.Context, comp port.Computer) (port.Browser, error) {
	b, err := env.r.a.browsers.DialBrowser(ctx, comp)
	if err == nil {
		return b, nil
	}

	if launchErr := openBrowser(ctx, comp); launchErr != nil {
		return nil, fmt.Errorf("connect to the browser: %w; open it: %w", err, launchErr)
	}

	deadline := time.NewTimer(browserStart)
	defer deadline.Stop()

	poll := time.NewTicker(browserPoll)
	defer poll.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-deadline.C:
			return nil, fmt.Errorf("the browser did not start within %s: %w", browserStart, err)
		case <-poll.C:
		}

		if b, err = env.r.a.browsers.DialBrowser(ctx, comp); err == nil {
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
