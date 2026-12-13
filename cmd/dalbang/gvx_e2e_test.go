//go:build linux

package main

import (
	"bytes"
	"crypto/rand"
	"io/fs"
	"log/slog"
	"maps"
	nethttp "net/http"
	"os"
	"path/filepath"
	"slices"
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
// Chromium, which nothing else has opened) and reads its text, and, after a
// fresh screenshot, since a call a person allows runs only on the screen it
// was planned on, one computer call of several actions clicks into the
// page's field, which fills the window, and types, which the page shows in
// its title. The
// Files routes upload, list and download on the guest and refuse the link
// to /etc the shell planted. Then the
// computer hibernates to a checkpoint sealed with the owner's key and wakes
// from it with the page still open. The scripted model reads screenshots 48
// pixels wide, so (24, 15) is the middle of the 1280x800 desktop.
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
			"command": "ln -s /etc /workspace/etc-link; setsid -f python3 -m http.server 8000 --bind 127.0.0.1 --directory /workspace/site </dev/null >/dev/null 2>&1; sleep 2; cat /workspace/site/index.html",
		})),
		allowReview,
		model.Calls(model.Call("open", "browser", map[string]string{"action": "navigate", "url": "http://127.0.0.1:8000/"})),
		model.Calls(model.Call("read", "browser", map[string]string{"action": "read_page"})),
		model.Calls(computerCall("see", map[string]any{"actions": []map[string]any{{"type": "screenshot"}}})),
		allowReview,
		model.Calls(computerCall("type", map[string]any{"actions": []map[string]any{
			{"type": "click", "at": map[string]int{"x": 24, "y": 15}},
			{"type": "type", "text": "dal"},
			{"type": "key", "keys": []string{"End"}},
			{"type": "wait", "seconds": 1},
		}})),
		allowReview,
		model.Calls(model.Call("title", "browser", map[string]string{"action": "active_tab"})),
		model.Calls(model.Call("list", "files", map[string]string{"action": "list", "path": "/workspace/site"})),
		allowReview,
		model.Text("Done."),
	)

	task := s.post(t, ada, bot, "check every tool on the computer")

	// A page addressed by IP has no canonical target, so opening it, reading
	// it and showing its tab ask first, without Auto Review. The first
	// screenshot is outside content, so the shell command and the typing,
	// which can reach the network, ask too. Ada allows each card.
	var asked []port.ToolCallID

	allowCards := func(e eventFrame) bool {
		if e.Kind == port.KindApprovalRequested {
			card := decodePayload[port.ApprovalCard](t, e)
			asked = append(asked, card.Call)
			s.expect(t, post("/v1/approvals/"+string(card.ID)+"/decision", map[string]string{"verdict": "allow_once"}).as(ada.AccessToken), nethttp.StatusNoContent)
		}

		return isTaskEnd(t, e, task)
	}

	seen := events.until(t, allowCards)
	if !slices.Equal(asked, []port.ToolCallID{"serve", "open", "read", "type", "title"}) {
		t.Errorf("the task asked for %v, want serve, open, read, type and title", asked)
	}

	wantToolsWorked(t, seen, m.Requests(), token)

	// The shell planted /workspace/etc-link, a link to the guest's /etc,
	// whose password file names root.
	wantFilesRoutes(t, s.api, ada.AccessToken, "root:x:0:0:")

	// Hibernation seals the checkpoint, guest memory and all, with ada's key
	// before it reaches the disk, and a wake restores it: the page and what
	// was typed into it are still open.
	s.expect(t, post("/v1/computer/hibernate", nil).as(ada.AccessToken), nethttp.StatusOK)
	wantSealedCheckpoints(t, filepath.Join(dir, "computers", "checkpoints"), token)

	woke := decodeAnswer[computerBody](t, s.expect(t, post("/v1/computer/wake", nil).as(ada.AccessToken), nethttp.StatusOK))
	if woke.State != "ready" || woke.Detail == "cold_boot_fallback" {
		t.Fatalf("the wake after hibernate answered %+v, want ready from the checkpoint", woke)
	}

	m.Script(model.Calls(model.Call("after", "browser", map[string]string{"action": "active_tab"})), model.Text("Still open."))
	task = s.post(t, ada, bot, "is the page still open?")
	events.until(t, allowCards)

	reqs := m.Requests()
	if results := toolResults(reqs[len(reqs)-1]); !strings.Contains(results["after"].text, "Title: typed dal") {
		t.Errorf("after the restore the browser shows %q, want the page typed into before the hibernate", results["after"].text)
	}
}

// TestMeeting_onGVX joins a meeting from the guest's own Chromium through
// serve's wiring: the join asks first, and once allowed it opens the
// browser, which nothing has opened, and drives Google Meet's page over
// DevTools. No meeting admits the bot here, as no host is in one: the
// join of a meeting code nobody started must end with the page refused or
// in a state the adapter does not know, never with a failure to reach the
// browser, and it closes its tab, so the browser shows no meeting page.
func TestMeeting_onGVX(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to join a meeting from a real guest")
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

	const meet = "https://meet.google.com/zzz-zzzz-zzz"

	m.Script(
		model.Calls(model.Call("join", "join_meeting", map[string]string{"url": meet})),
		model.Calls(model.Call("tab", "browser", map[string]string{"action": "active_tab"})),
		model.Text("Done."),
	)

	task := s.post(t, ada, bot, "join the meeting")

	var asked []port.ToolCallID

	seen := events.until(t, func(e eventFrame) bool {
		if e.Kind == port.KindApprovalRequested {
			card := decodePayload[port.ApprovalCard](t, e)
			asked = append(asked, card.Call)
			s.expect(t, post("/v1/approvals/"+string(card.ID)+"/decision", map[string]string{"verdict": "allow_once"}).as(ada.AccessToken), nethttp.StatusNoContent)
		}

		return isTaskEnd(t, e, task)
	})

	if len(asked) == 0 || asked[0] != "join" {
		t.Errorf("the task asked for %v, want the join first", asked)
	}

	results := toolResults(m.Requests()[len(m.Requests())-1])
	join := results["join"].text
	t.Logf("join_meeting: %s; then the browser shows: %s", join, results["tab"].text)

	if callStatus(t, seen, "join") == port.CallSucceeded || strings.Contains(join, "connect to the browser") ||
		!strings.Contains(join, "meeting") {
		t.Errorf("join_meeting of a meeting nobody started answered %q, want a refusal or an unknown page from the browser", join)
	}

	if strings.Contains(results["tab"].text, "meet.google.com") {
		t.Errorf("after the failed join the browser shows %q, want the meeting tab closed", results["tab"].text)
	}
}

// TestRootShell_onGVX: on a real desktop whose owner's team allows root
// commands, the shell runs as the desktop user unless the call says
// as_root, and a root command asks the owner first, without Auto Review,
// then runs as root.
func TestRootShell_onGVX(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the root shell on a real guest")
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
	team := decodeAnswer[teamBody](t, s.expect(t, post("/v1/teams", map[string]string{"name": "Ops", "owner_id": string(s.me(t, ada).ID)}).as(ada.AccessToken), nethttp.StatusCreated)).ID

	policy := port.DefaultTeamPolicy
	policy.RootCommands = true
	s.expect(t, request{method: nethttp.MethodPut, path: "/v1/teams/" + string(team) + "/policy", bearer: ada.AccessToken, body: map[string]any{"name": "Ops", "policy": policy}}, nethttp.StatusOK)

	bot := s.createBot(t, ada)
	events := watchBot(t, s, bot, ada)
	m.Script(
		model.Calls(model.Call("user", "shell", map[string]any{"command": "id -un"})),
		allowReview,
		model.Calls(model.Call("root", "shell", map[string]any{"command": "id -un; echo \"$HOME\"", "as_root": true})),
		model.Text("Done."),
	)

	// The scripted model searches the web, so each shell call asks; only
	// the root one skips Auto Review.
	task := s.post(t, ada, bot, "who runs the shell?")
	reviewed := map[port.ToolCallID]bool{}

	events.until(t, func(e eventFrame) bool {
		if e.Kind == port.KindApprovalRequested {
			card := decodePayload[port.ApprovalCard](t, e)
			reviewed[card.Call] = card.Review != nil
			s.decide(t, ada, card, port.VerdictAllowOnce)
		}

		return isTaskEnd(t, e, task)
	})

	if want := map[port.ToolCallID]bool{"user": true, "root": false}; !maps.Equal(reviewed, want) {
		t.Errorf("cards by call, reviewed or not: %v, want %v", reviewed, want)
	}

	reqs := m.Requests()
	results := toolResults(reqs[len(reqs)-1])

	if user := results["user"].text; !strings.Contains(user, "\nubuntu\n") {
		t.Errorf("a shell call without as_root printed %q, want the desktop user ubuntu", user)
	}

	if root := results["root"].text; !strings.Contains(root, "\nroot\n/root\n") {
		t.Errorf("the allowed root command printed %q, want root with HOME /root", root)
	}
}

// wantToolsWorked checks that every call of the first task succeeded and
// had its effect, as the results in the last of reqs show.
func wantToolsWorked(t *testing.T, seen []eventFrame, reqs []port.ModelRequest, token string) {
	t.Helper()

	results := toolResults(reqs[len(reqs)-1])

	for _, call := range []port.ToolCallID{"look", "write", "serve", "open", "read", "see", "type", "title", "list"} {
		if got := callStatus(t, seen, call); got != port.CallSucceeded {
			t.Errorf("call %s ended %q, want succeeded: %q", call, got, results[call].text)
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
		if !strings.Contains(results[call].text, want) {
			t.Errorf("result of %s = %q, want it to contain %q", call, results[call].text, want)
		}
	}

	if !results["type"].image {
		t.Error("the computer call's result has no screenshot")
	}
}

// wantSealedCheckpoints checks that dir holds at least one checkpoint, and
// that each is an age file in which the page token cannot be read.
func wantSealedCheckpoints(t *testing.T, dir, token string) {
	t.Helper()

	var bundles int

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		bundles++

		if !bytes.HasPrefix(data, []byte("age-encryption.org/v1\n")) || bytes.Contains(data, []byte(token)) {
			t.Errorf("checkpoint %s is not sealed: it is no age file, or the page token reads in it", path)
		}

		return nil
	})
	if err != nil || bundles == 0 {
		t.Fatalf("read the checkpoints: %d found, %v", bundles, err)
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
