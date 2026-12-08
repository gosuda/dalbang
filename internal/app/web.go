package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

// maxPageText caps the text of a page the browser tool returns.
const maxPageText = 128 << 10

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
	Effect:      port.EffectWrite,
	Untrusted:   true,
	run: func(ctx context.Context, env *taskEnv, a browserArgs) (toolResult, error) {
		_, r, err := env.computer(ctx)
		if err != nil {
			return toolResult{}, err
		}

		b, err := env.r.a.browsers.DialBrowser(ctx, r.comp)
		if err != nil {
			return toolResult{}, fmt.Errorf("connect to the browser: %w", err)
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

			return textResult(cutText(string(text), maxPageText)), nil
		}
	},
	describe: func(a browserArgs) (string, string) { return "Use the browser", a.URL },
}

func tabResult(tab port.BrowserTab) toolResult {
	return textResult(fmt.Sprintf("URL: %s\nTitle: %s", tab.URL, tab.Title))
}

// cutText cuts s to at most n bytes without splitting a character, and says
// so.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}

	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}

	return s[:n] + "\n[the rest was cut]"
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

		var b strings.Builder
		fmt.Fprintf(&b, "URL: %s\nTitle: %s\n\n%s", page.URL, page.Title, page.Markdown)

		if page.Truncated {
			b.WriteString("\n[the rest of the page was cut]")
		}

		return textResult(b.String()), nil
	},
	describe: func(a fetchArgs) (string, string) { return "Fetch a page", a.URL },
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
	{port.MediaImage, newMediaTool("generate_image", "Make an image from a prompt.", port.MediaImage)},
	{port.MediaVideo, newMediaTool("generate_video", "Make a short video from a prompt.", port.MediaVideo)},
}

func newMediaTool(name port.ToolName, description string, kind port.MediaKind) tool {
	return typedTool[mediaArgs]{
		Name: name, Description: description, Effect: port.EffectExternal,
		run: func(ctx context.Context, env *taskEnv, a mediaArgs) (toolResult, error) {
			made, err := env.r.a.media.Generate(ctx, port.MediaRequest{Kind: kind, Prompt: a.Prompt})
			if err != nil {
				return toolResult{}, err
			}

			res := textResult(fmt.Sprintf("Made the %s %s (%s).", kind, made.Blob, made.MediaType))
			if made.MediaType == "image/png" && env.caps.ImageInput {
				res.parts = append(res.parts, port.ImagePart{PNG: made.Blob})
			}

			return res, nil
		},
		describe: func(mediaArgs) (string, string) { return fmt.Sprintf("Make %s", kind), "" },
	}
}
