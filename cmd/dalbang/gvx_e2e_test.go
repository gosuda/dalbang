//go:build linux

package main

import (
	"crypto/rand"
	"log/slog"
	nethttp "net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// TestAgent_onGVX runs a bot's tools on a real desktop through serve's own
// wiring: computers.image set, so the app drives a gvx host, and the agent
// built as serve builds it. Each tool's effect is checked through another
// tool or through the page: the files tool writes a page, the shell serves
// it and reads the file back, the browser opens the page (starting
// Chromium, which nothing else has opened) and reads its text, and one
// computer call of several actions clicks into the page's field, which
// fills the window, and types, which the page shows in its title. The
// scripted model reads screenshots 48 pixels wide, so (24, 15) is the middle
// of the 1280x800 desktop.
func TestAgent_onGVX(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the tools on a real guest")
	}

	dir := gvxDataDir(t)
	comps, err := config{DataDir: dir, Computers: computers{Image: os.Getenv("DALBANG_IMAGE"), Platform: os.Getenv("DALBANG_PLATFORM")}}.
		computers(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		t.Fatalf("computers: %v", err)
	}

	m := scripted()
	s := startInProcess(t, dir, comps, withModel(m))
	_, ada := s.claim(t)
	bot := s.createBot(t, ada)
	events := watchBot(t, s, bot, ada)

	token := strings.ToLower(rand.Text()[:12])
	page := "<!doctype html><title>start</title><h1>" + token + "</h1>" +
		"<input autofocus style=\"position: fixed; inset: 0; width: 100%; height: 100%\" oninput=\"document.title = 'typed ' + this.value\">"

	m.Script(
		model.Calls(computerCall("look", map[string]any{"actions": []map[string]any{{"type": "screenshot"}}})),
		allowReview,
		model.Calls(model.Call("write", "write_file", map[string]string{"path": "/workspace/site/index.html", "content": page})),
		allowReview,
		model.Calls(model.Call("serve", "shell", map[string]string{
			"command": "setsid -f python3 -m http.server 8000 --bind 127.0.0.1 --directory /workspace/site </dev/null >/dev/null 2>&1; sleep 2; cat /workspace/site/index.html",
		})),
		allowReview,
		model.Calls(model.Call("open", "browser", map[string]string{"action": "navigate", "url": "http://127.0.0.1:8000/"})),
		model.Calls(model.Call("read", "browser", map[string]string{"action": "read_page"})),
		allowReview,
		model.Calls(computerCall("type", map[string]any{"actions": []map[string]any{
			{"type": "click", "at": map[string]int{"x": 24, "y": 15}},
			{"type": "type", "text": "dal"},
			{"type": "key", "keys": []string{"End"}},
			{"type": "wait", "seconds": 1},
		}})),
		allowReview,
		model.Calls(model.Call("title", "browser", map[string]string{"action": "active_tab"})),
		allowReview,
		model.Calls(model.Call("list", "files", map[string]string{"action": "list", "path": "/workspace/site"})),
		allowReview,
		model.Text("Done."),
	)

	task := s.post(t, ada, bot, "check every tool on the computer")

	// A page addressed by IP has no canonical target, so opening it asks
	// first, without Auto Review; ada allows it on its card.
	seen := events.until(t, func(e eventFrame) bool { return e.Kind == port.KindApprovalRequested })
	card := decodePayload[port.ApprovalCard](t, seen[len(seen)-1])
	s.expect(t, post("/v1/approvals/"+string(card.ID)+"/decision", map[string]string{"verdict": "allow_once"}).as(ada.AccessToken), nethttp.StatusNoContent)
	seen = append(seen, events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, task) })...)

	reqs := m.Requests()
	results, images := toolResults(reqs[len(reqs)-1])

	for _, call := range []port.ToolCallID{"look", "write", "serve", "open", "read", "type", "title", "list"} {
		if got := callStatus(t, seen, call); got != port.CallSucceeded {
			t.Errorf("call %s ended %q, want succeeded: %q", call, got, results[call])
		}
	}

	wants := map[port.ToolCallID]string{
		"serve": token,              // the shell read what the files tool wrote
		"open":  "Title: start",     // the browser opened the page the shell served
		"read":  token,              // and read its text
		"type":  "",                 // the computer call answers with the screen
		"title": "Title: typed dal", // the keystrokes reached the page's field
		"list":  "index.html",
	}
	for call, want := range wants {
		if !strings.Contains(results[call], want) {
			t.Errorf("result of %s = %q, want it to contain %q", call, results[call], want)
		}
	}

	if !images["type"] {
		t.Error("the computer call's result has no screenshot")
	}
}

// gvxDataDir is a fresh data directory short enough for the control socket
// paths under it, which t.TempDir is not always. A DALBANG_LAYER_CACHE is
// linked in as the host's layer cache, so a warm cache is reused.
func gvxDataDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "dal")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	if cache := os.Getenv("DALBANG_LAYER_CACHE"); cache != "" {
		if err := os.Mkdir(filepath.Join(dir, "computers"), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.Symlink(cache, filepath.Join(dir, "computers", "layers")); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

// toolResults is the text of each tool result in req's transcript, and
// whether it carries an image.
func toolResults(req port.ModelRequest) (map[port.ToolCallID]string, map[port.ToolCallID]bool) {
	texts, images := map[port.ToolCallID]string{}, map[port.ToolCallID]bool{}

	for _, msg := range req.Transcript {
		for _, r := range msg.Parts {
			if r, ok := r.(port.ToolResultPart); ok {
				texts[r.CallID], images[r.CallID] = resultParts(r)
			}
		}
	}

	return texts, images
}

func resultParts(r port.ToolResultPart) (text string, image bool) {
	for _, p := range r.Parts {
		switch p := p.(type) {
		case port.TextPart:
			text += p.Text
		case port.ImagePart:
			image = true
		}
	}

	return text, image
}
