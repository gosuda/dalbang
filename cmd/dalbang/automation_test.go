package main

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	nethttp "net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

// untaintedModel is a model without web search, so a turn reads no outside
// content unless a tool gives it some, and Auto Review on reviewModel.
func untaintedModel() *model.Model {
	return model.New(port.ModelCapabilities{}, scriptedModel, reviewModel)
}

// withReviewed builds the agent as serve does, with m as the bots' model
// and Auto Review's.
func withReviewed(m *model.Model) agentFor {
	return func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Model, ag.ReviewModel = m, reviewModel

		return ag, err
	}
}

// TestMemory_entryReachesTheNextTask: what a bot remembers in one task is in
// the instructions of the next task's model request, and the owner reads
// it as an active entry. Only the instructions are checked: the remember
// call itself is in the bot's transcript, which every later request
// carries.
func TestMemory_entryReachesTheNextTask(t *testing.T) {
	m := untaintedModel()
	s := startInProcess(t, t.TempDir(), app.Computers{}, withReviewed(m))
	_, ada := s.claim(t)
	bot := s.createBot(t, ada)
	events := watchBot(t, s, bot, ada)
	fact := "Ada's invoices go to " + rand.Text()

	m.Script(model.Calls(model.Call("call-remember", "remember", map[string]string{"kind": "fact", "text": fact})), allowReview, model.Text("Noted."))
	first := s.post(t, ada, bot, "Remember where my invoices go")

	if seen := events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, first) }); callStatus(t, seen, "call-remember") != port.CallSucceeded {
		t.Fatalf("remember ended %q, want succeeded", callStatus(t, seen, "call-remember"))
	}

	before := len(m.Requests())
	m.Script(model.Text("Sent."))
	second := s.post(t, ada, bot, "Send this month's invoice")
	events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, second) })

	if reqs := m.Requests(); strings.Contains(reqs[0].Instructions, fact) || len(reqs) != before+1 || !strings.Contains(reqs[before].Instructions, fact) {
		t.Errorf("the next task's request has instructions %q, want them to hold the remembered fact", reqs[len(reqs)-1].Instructions)
	}

	type entryBody struct {
		Text      string `json:"text"`
		State     string `json:"state"`
		Untrusted bool   `json:"untrusted"`
	}

	memory := decodeAnswer[struct {
		Entries []entryBody `json:"entries"`
	}](t, s.expect(t, get("/v1/bots/"+string(bot)+"/memory").as(ada.AccessToken), nethttp.StatusOK))
	if want := []entryBody{{Text: fact, State: "active"}}; !slices.Equal(memory.Entries, want) {
		t.Errorf("the bot's memory is %+v, want %+v", memory.Entries, want)
	}
}

// TestMCP_writeToolAsksAndReadToolRunsOnARule drives a stdio MCP server on
// the account's computer through serve's MCP wiring. Its read-only tool is
// read and its tool that says nothing of itself is external, as the spec's
// defaults make it. Every turn offered an MCP server's tools is tainted, so
// the external call raises a card though Auto Review allows it, and runs
// only on the person's allow; the read call runs on the account's Allow
// rule though Auto Review asks, so only the rule explains the run. The
// external call comes first, before any MCP result is in the transcript,
// so only the offer of the server's tools taints its turn.
func TestMCP_writeToolAsksAndReadToolRunsOnARule(t *testing.T) {
	guest := &mcpGuest{}
	m := untaintedModel()
	s := startInProcess(t, t.TempDir(), app.Computers{Host: computer.NewHost(testDesktop(), guest.exec), Screens: rfb.Dialer{}}, withReviewed(m))
	_, ada := s.claim(t)
	s.change(t, ada, "wake", computerBody{State: "ready"})

	type toolBody struct {
		Name   string `json:"name"`
		Effect string `json:"effect"`
	}

	conn := decodeAnswer[struct {
		Server struct {
			State string     `json:"state"`
			Tools []toolBody `json:"tools"`
		} `json:"server"`
	}](t, s.expect(t, post("/v1/mcp-servers", map[string]any{
		"name": "notes", "enabled": true, "transport": map[string]any{"kind": "stdio", "command": []string{"mcp-notes"}}, "auth": map[string]string{"kind": "none"},
	}).as(ada.AccessToken), nethttp.StatusCreated))

	slices.SortFunc(conn.Server.Tools, func(a, b toolBody) int { return strings.Compare(a.Name, b.Name) })
	if want := []toolBody{{"lookup", "read"}, {"save", "external"}}; conn.Server.State != "ready" || !slices.Equal(conn.Server.Tools, want) {
		t.Fatalf("the server is %+v, want ready with tools %+v", conn.Server, want)
	}

	s.expect(t, post("/v1/rules", map[string]any{"kind": "allow", "scope": map[string]string{"tool": "mcp_notes_lookup"}}).as(ada.AccessToken), nethttp.StatusCreated)

	m.Script(model.Calls(model.Call("call-save", "mcp_notes_save", map[string]any{})), allowReview,
		model.Calls(model.Call("call-lookup", "mcp_notes_lookup", map[string]any{})), askReview, model.Text("Saved."))

	// decideOnly fails on a second card, so the lookup runs on its rule.
	card := s.decideOnly(t, ada, "Save a note, then look my notes up", func(card port.ApprovalCard) decisionBody {
		if card.Call != "call-save" || card.Taint == "" {
			t.Errorf("the card %+v, want one for call-save that its tainted turn raised", card)
		}

		if got := guest.called(); len(got) != 0 {
			t.Errorf("before the card was decided the server ran %v, want nothing", got)
		}

		return decisionBody{Verdict: port.VerdictAllowOnce}
	})

	if got := guest.called(); !slices.Equal(got, []string{"save", "lookup"}) {
		t.Errorf("after the allow on card %s the server ran %v, want save, then lookup", card.ID, got)
	}
}

// mcpGuest is a computer whose command mcp-notes serves an MCP server, built
// with the SDK dalbang's client uses, on its standard input and output. Its
// tool lookup says it only reads; save says nothing of itself. It keeps the
// name of each tool called.
type mcpGuest struct {
	mu sync.Mutex
	// +checklocks:mu
	calls []string
}

func (g *mcpGuest) exec(ctx context.Context, spec port.ExecSpec) (int, error) {
	if len(spec.Argv) == 0 || spec.Argv[0] != "mcp-notes" {
		return 127, nil
	}

	readOnly := true
	s := sdk.NewServer(&sdk.Implementation{Name: "notes", Version: "1"}, nil)
	sdk.AddTool(s, &sdk.Tool{Name: "lookup", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: readOnly}}, g.tool("lookup"))
	sdk.AddTool(s, &sdk.Tool{Name: "save"}, g.tool("save"))

	session, err := s.Connect(ctx, &sdk.IOTransport{Reader: spec.Stdin, Writer: nopCloser{spec.Stdout}}, nil)
	if err != nil {
		return 0, err
	}

	_ = session.Wait()

	return 0, nil
}

func (g *mcpGuest) tool(name string) sdk.ToolHandlerFor[struct{}, any] {
	return func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, any, error) {
		g.mu.Lock()
		defer g.mu.Unlock()

		g.calls = append(g.calls, name)

		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: name + " done"}}}, nil, nil
	}
}

func (g *mcpGuest) called() []string {
	g.mu.Lock()
	defer g.mu.Unlock()

	return slices.Clone(g.calls)
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// pagePolicy is the Content-Security-Policy docs/api.md gives /p/{id}.
const pagePolicy = "sandbox; default-src 'none'; img-src data: https:; style-src 'unsafe-inline'"

// TestPages_servedByAccess: a bot publishes a link page and an account page.
// Anyone reads the link page, served with the sandbox policy; a request
// without a session gets 404 for the account page, which a signed-in
// account reads.
func TestPages_servedByAccess(t *testing.T) {
	m := untaintedModel()
	s := startInProcess(t, t.TempDir(), app.Computers{}, withReviewed(m))
	_, ada := s.claim(t)
	bot := s.createBot(t, ada)
	events := watchBot(t, s, bot, ada)

	publish := func(id port.ToolCallID, title string, access string) model.Answer {
		return model.Calls(model.Call(id, "publish_page", map[string]string{"title": title, "format": "markdown", "body": "# " + title, "access": access}))
	}
	m.Script(publish("call-link", "Shared", "link"), allowReview, publish("call-account", "Inside", "account"), allowReview, model.Text("Published."))

	task := s.post(t, ada, bot, "Publish the reports")
	seen := events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, task) })

	for _, call := range []port.ToolCallID{"call-link", "call-account"} {
		if got := callStatus(t, seen, call); got != port.CallSucceeded {
			t.Fatalf("%s ended %q, want succeeded", call, got)
		}
	}

	type pageBody struct {
		Title  string `json:"title"`
		Access string `json:"access"`
		URL    string `json:"url"`
	}

	pages := decodeAnswer[struct {
		Pages []pageBody `json:"pages"`
	}](t, s.expect(t, get("/v1/pages").as(ada.AccessToken), nethttp.StatusOK)).Pages
	if len(pages) != 2 || pages[0].Access != "link" || pages[1].Access != "account" {
		t.Fatalf("pages %+v, want the link page and the account page", pages)
	}

	link := s.page(t, pages[0].URL, "", nethttp.StatusOK)
	if got := link.Header.Get("Content-Security-Policy"); got != pagePolicy || link.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("the link page has policy %q, nosniff %q; want %q and nosniff", got, link.Header.Get("X-Content-Type-Options"), pagePolicy)
	}

	s.page(t, pages[1].URL, "", nethttp.StatusNotFound)
	s.page(t, pages[1].URL, ada.AccessToken, nethttp.StatusOK)
}

// page GETs the page at path, with bearer unless it is empty, and requires
// status want.
func (s *inProcess) page(t *testing.T, path, bearer string, want int) *nethttp.Response {
	t.Helper()

	resp, err := nethttp.DefaultClient.Do(get(path).as(bearer).build(t, s.base))
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}

	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != want {
		t.Fatalf("GET %s with bearer %t: status %d, want %d", path, bearer != "", resp.StatusCode, want)
	}

	return resp
}
