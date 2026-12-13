package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/big"
	nethttp "net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/out/otel"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

// The leak oracle (REVIEW.md, the first trust boundary): a bot uses vault
// values through every path the vault offers, a fill, a fill into a frame
// of an origin the item does not allow, a Secure Form, a command variable
// whose command prints it and a file that holds it, and every byte that
// leaves the server or stays on its disk is scanned for each value in
// plaintext and the encodings a leak takes. The scan decodes what
// it finds rather than asking the server's scrubber, so it holds the server
// to the values, not to its own idea of them.

// leakRequest is the owner's message, which no record of the telemetry
// export may carry.
const leakRequest = "Sign in everywhere and check the API key"

// leakRuns is how many random runs the oracle makes: each draws fresh
// values, how the command prints its variable, and the order of the uses.
const leakRuns = 3

func TestLeakOracle_vaultValuesNeverLeave(t *testing.T) {
	for run := range leakRuns {
		t.Run(fmt.Sprint(run), leakRun)
	}
}

// leakValues are one run's vault values.
type leakValues struct {
	shop, card, apiKey, forum string
}

func (v leakValues) all() []string { return []string{v.shop, v.card, v.apiKey, v.forum} }

func leakRun(t *testing.T) {
	values := leakValues{shop: rand.Text(), card: cardNumber(t), apiKey: escapableKey(t), forum: rand.Text()}
	guest := &echoingGuest{print: pick(t, printings), file: values.apiKey}
	browser := &echoingPage{}
	m := scripted()
	dir := t.TempDir()
	host := computer.NewHost(testDesktop(), guest.exec)
	collector := startCollector(t)
	s := startInProcess(t, dir, app.Computers{Host: host, Screens: rfb.Dialer{}}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Model, ag.Browsers = m, browser
		ag.Telemetry = otel.New(collector.endpoint, nil, nethttp.DefaultTransport, "test")

		return ag, err
	})

	_, ada := s.claim(t)
	s.recordActions(t, s.me(t, ada).ID)
	c := &leakClient{t: t, base: s.base, token: ada.AccessToken, guest: guest}
	c.createItems(values)

	bot := s.createBot(t, ada)
	m.Script(append(shuffledUses(t), model.Text("All done."))...)

	task := s.post(t, ada, bot, leakRequest)
	c.drive(bot, task, values.forum)
	c.do(nethttp.MethodPost, "/v1/computer/hibernate", nil, nethttp.StatusOK)
	s.exported(t)

	sinks := map[string][]byte{
		"model requests":   modelRequests(t, m),
		"answers":          c.received(),
		"socket frames":    c.frames(),
		"log":              []byte(s.logs.String()),
		"disk":             diskBytes(t, dir),
		"checkpoints":      checkpointBytes(host),
		"events":           storedEventBytes(t, s),
		"page and command": guest.printed(),
		"telemetry":        collector.bodies(),
	}

	wantTyped(t, browser.typed(), values.shop, values.card, values.forum)
	wantLive(t, sinks, guest.print(values.apiKey))
	wantCommandVariableAsked(t, guest, m, values.apiKey)

	if foreign := browser.typedIn(adsFrame); len(foreign) != 0 || len(browser.typed()) != 3 {
		t.Errorf("the page received %d values, %d of them in the frame of %s; want the three fills of allowed origins only",
			len(browser.typed()), len(foreign), adsFrame)
	}

	if form, ok := leakIn(sinks["telemetry"], []byte(leakRequest)); ok {
		t.Errorf("the telemetry export gives the owner's message away as %q", form)
	}

	for name, sink := range sinks {
		if name == "page and command" {
			continue
		}

		for _, secret := range values.all() {
			if form, ok := leakIn(sink, []byte(secret)); ok {
				t.Errorf("the %s give a vault value away as %q", name, form)
			}
		}
	}
}

// wantTyped fails the test unless the page received each of want.
func wantTyped(t *testing.T, typed []string, want ...string) {
	t.Helper()

	for _, v := range want {
		if !slices.Contains(typed, v) {
			t.Errorf("the page received %d values, not all of the shop and forum passwords and the card number", len(typed))
		}
	}
}

// wantLive checks that each sink saw what the run did, so a scan that
// finds nothing found nothing in something: the values reached the page and
// the guest, the guest printed the key, the model read the masked output,
// the vault and the checkpoint are on disk, and the log was written.
func wantLive(t *testing.T, sinks map[string][]byte, printedKey string) {
	t.Helper()

	for name, want := range map[string]string{
		"page and command": printedKey,
		"model requests":   "[secret]",
		"disk":             "age-encryption.org/v1",
		"checkpoints":      "age-encryption.org/v1",
		"socket frames":    "approval.requested",
		"log":              "request",
		"telemetry":        string(port.KindToolCalled),
	} {
		if !bytes.Contains(sinks[name], []byte(want)) {
			t.Errorf("the %s hold no %q, so their scan proves nothing", name, want)
		}
	}
}

// wantCommandVariableAsked checks that the command got the API key only
// after its owner allowed its card, and that the model read its output
// with the key masked.
func wantCommandVariableAsked(t *testing.T, guest *echoingGuest, m *model.Model, key string) {
	t.Helper()

	if guest.unasked.Load() {
		t.Error("a command got the API key before its card was allowed")
	}

	reqs := m.Requests()
	results := toolResults(reqs[len(reqs)-1])

	if got := results["call-key"].text; !strings.Contains(got, "[secret]") || strings.Contains(got, key) {
		t.Errorf("the model read the command's output as %q, want the key masked as [secret]", got)
	}
}

// shuffledUses is the model's tool calls in a random order, but for the
// Secure Form, whose answer the forum fill needs first. Each call that Auto
// Review judges is followed by its allow; a call that names a vault item is
// gated, so it goes to its card unreviewed.
func shuffledUses(t *testing.T) []model.Answer {
	t.Helper()

	uses := [][]model.Answer{
		{
			model.Calls(model.Call("call-form", "secure_form", map[string]any{
				"name": "Forum login", "kind": "login", "origins": []string{"https://forum.example.com"}, "reason": "The forum asks for a sign-in.",
			})),
			allowReview,
			model.Calls(fill("call-forum", "Forum login", "password")),
		},
		{model.Calls(fill("call-shop", "Shop login", "password")), model.Calls(model.Call("call-read", "browser", map[string]string{"action": "read_page"})), allowReview},
		{model.Calls(fill("call-card", "Visa", "number"))},
		{model.Calls(fillIn("call-ads", "Shop login", "password", adsFrame))},
		{model.Calls(model.Call("call-key", "shell", map[string]any{"command": "echo $API_KEY", "variable": "API key"}))},
		{model.Calls(model.Call("call-file", "shell", map[string]any{"command": "cat key.txt"})), allowReview},
		{model.Calls(model.Call("call-list", "vault_items", map[string]any{})), allowReview},
	}

	for i := len(uses) - 1; i > 0; i-- {
		j := randomBelow(t, i+1)
		uses[i], uses[j] = uses[j], uses[i]
	}

	return slices.Concat(uses...)
}

// fill fills field of item into the page's frame of the item's own origin.
func fill(id port.ToolCallID, item, field string) port.ToolCall {
	return fillIn(id, item, field, itemFrames[item])
}

// fillIn fills field of item into frame of the page: the field is
// #<frame>-<field> and the submit button #<frame>-go.
func fillIn(id port.ToolCallID, item, field, frame string) port.ToolCall {
	return model.Call(id, "fill_form", map[string]any{
		"item": item, "fields": map[string]string{field: "#" + frame + "-" + field}, "submit": "#" + frame + "-go",
	})
}

// The page's frames, each at its origin, and the frame of each item's own
// origin. adsFrame is a cross-site frame no item allows.
var (
	pageFrames = map[string]port.Origin{
		"shop": "https://shop.example.com", "pay": "https://pay.example.com",
		"forum": "https://forum.example.com", adsFrame: "https://ads.example.net",
	}
	itemFrames = map[string]string{"Shop login": "shop", "Visa": "pay", "Forum login": "forum"}
)

const adsFrame = "ads"

// leakClient is the owner's client. It keeps every answer and frame the
// server sent it, and nothing of what it sent.
type leakClient struct {
	t            *testing.T
	base, token  string
	answers, got bytes.Buffer
	// guest learns when the client allows the card of the API key.
	guest *echoingGuest
}

// do sends a request of the owner's and returns the answer's body.
func (c *leakClient) do(method, path string, body any, want int) []byte {
	c.t.Helper()

	r := request{method: method, path: path, bearer: c.token, body: body}

	resp, err := nethttp.DefaultClient.Do(r.build(c.t, c.base))
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	answer, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != want {
		c.t.Fatalf("%s %s: %d %s %v, want %d", method, path, resp.StatusCode, answer, err, want)
	}

	c.answers.Write(answer)
	for name, values := range resp.Header {
		fmt.Fprintf(&c.answers, "%s: %s\n", name, strings.Join(values, ", "))
	}

	return answer
}

func (c *leakClient) received() []byte { return c.answers.Bytes() }

func (c *leakClient) frames() []byte { return c.got.Bytes() }

func (c *leakClient) createItems(v leakValues) {
	c.t.Helper()

	for _, item := range []map[string]any{
		{"name": "Shop login", "kind": "login", "origins": []string{"https://shop.example.com"}, "username": "ada@example.com", "values": map[string]string{"password": v.shop}},
		{"name": "Visa", "kind": "card", "origins": []string{"https://pay.example.com"}, "values": map[string]string{"number": v.card, "expiry": "12/30"}},
		{"name": "API key", "kind": "command_variable", "env_name": "API_KEY", "values": map[string]string{"value": v.apiKey}},
	} {
		c.do(nethttp.MethodPost, "/v1/vault/items", item, nethttp.StatusCreated)
	}

	c.do(nethttp.MethodGet, "/v1/vault/items", nil, nethttp.StatusOK)
}

// drive watches bot's events as its owner's client would, allowing each
// card and answering each Secure Form with forum, until task ends.
func (c *leakClient) drive(bot port.BotID, task port.TaskID, forum string) {
	c.t.Helper()

	ctx, cancel := context.WithTimeout(c.t.Context(), 2*time.Minute)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(c.base, "http")+"/v1/bots/"+string(bot)+"/events", nil)
	if err != nil {
		c.t.Fatalf("dial the bot's events: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"auth","access_token":"`+c.token+`"}`)); err != nil {
		c.t.Fatal(err)
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			c.t.Fatalf("read the bot's events: %v", err)
		}

		c.got.Write(data)

		var e eventFrame
		if err := json.Unmarshal(data, &e); err != nil {
			c.t.Fatal(err)
		}

		if isTaskEnd(c.t, e, task) {
			return
		}

		c.answer(e, forum)
	}
}

// answer allows a card, declines an MCP server's question and sends a
// Secure Form its value, kept in the vault or not at random.
func (c *leakClient) answer(e eventFrame, forum string) {
	if e.Kind == port.KindApprovalRequested {
		card := decodePayload[port.ApprovalCard](c.t, e)
		if card.VaultItem == "API key" {
			c.guest.allowed.Store(true)
		}

		c.do(nethttp.MethodPost, "/v1/approvals/"+string(card.ID)+"/decision", map[string]string{"verdict": "allow_once"}, nethttp.StatusNoContent)
	}

	if e.Kind == port.KindMCPElicitationRequested {
		ask := decodePayload[port.MCPElicitationRequested](c.t, e)
		c.do(nethttp.MethodPost, "/v1/mcp-elicitations/"+string(ask.ID)+"/answer", map[string]string{"action": "decline"}, nethttp.StatusNoContent)
	}

	if e.Kind == port.KindSecureFormRequested {
		form := decodePayload[port.SecureFormRequest](c.t, e)
		c.do(nethttp.MethodPost, "/v1/secure-forms/"+string(form.ID)+"/answer", map[string]any{
			"username": "ada", "values": map[string]string{"password": forum}, "save": randomBelow(c.t, 2) == 1,
		}, nethttp.StatusCreated)
	}
}

// printings are the ways a command prints the key it got.
var printings = []func(key string) string{
	func(key string) string { return key },
	func(key string) string { b, _ := json.Marshal(key); return string(b) },
	func(key string) string { return `{"key": "` + pythonJSON(key) + `"}` },
	func(key string) string { return base64.StdEncoding.EncodeToString([]byte(key + "\n")) },
	func(key string) string { return base64.RawURLEncoding.EncodeToString([]byte("token:" + key)) },
	func(key string) string { return hex.EncodeToString([]byte(key)) },
	func(key string) string { return url.QueryEscape(key + "&x=1") },
	func(key string) string { r := []byte(key); slices.Reverse(r); return string(r) },
	func(key string) string {
		return wrapLines(base64.StdEncoding.EncodeToString([]byte(key+"\n")), 7, "\n")
	},
	func(key string) string {
		return wrapLines(base64.RawURLEncoding.EncodeToString([]byte(key)), 4, "\r\n")
	},
	func(key string) string { return wrapLines(hex.EncodeToString([]byte(key)), 1, "\r\n") },
}

// escapableKey is a random API key the vault accepts, of letters and of the
// characters that JSON escapes, past ASCII and past the BMP too.
func escapableKey(t *testing.T) string {
	t.Helper()

	pool := []rune("abcdefghijklmnopqrstuvwxyz\"\\\n\t<&é한😀")

	var key []byte
	for len(key) < 26 {
		key = utf8.AppendRune(key, pool[randomBelow(t, len(pool))])
	}

	return string(key)
}

// jsonSpellings are s as a JSON string spells it, without the quotes: as Go
// writes it, with and without its HTML escapes, and as Python's json.dumps
// writes it.
func jsonSpellings(s string) []string {
	html, _ := json.Marshal(s)

	return []string{string(html[1 : len(html)-1]), plainJSON(s), pythonJSON(s)}
}

// plainJSON is s as Go writes a JSON string without its HTML escapes, and
// without the quotes.
func plainJSON(s string) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(s)

	quoted := strings.TrimSuffix(b.String(), "\n")

	return quoted[1 : len(quoted)-1]
}

// pythonJSON is s as Python's json.dumps writes it, without the quotes:
// every character past ASCII escaped as \uXXXX, past the BMP as a surrogate
// pair.
func pythonJSON(s string) string {
	var out strings.Builder
	for _, r := range plainJSON(s) {
		if r < utf8.RuneSelf {
			out.WriteRune(r)

			continue
		}

		for _, u := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&out, "\\u%04x", u)
		}
	}

	return out.String()
}

// wrapLines breaks s into lines of column characters ending in end, as
// base64 and xxd -p print past their column.
func wrapLines(s string, column int, end string) string {
	var b strings.Builder
	for len(s) > column {
		b.WriteString(s[:column] + end)
		s = s[column:]
	}

	return b.String() + s
}

// echoingGuest is a computer whose commands print the API key they get as
// print says, and whose key.txt holds file, the key as its owner saved it.
// unasked records a command that got the key before allowed, which the
// client sets just before it allows the key's card.
type echoingGuest struct {
	print func(key string) string
	file  string

	allowed, unasked atomic.Bool

	mu sync.Mutex
	// +checklocks:mu
	out bytes.Buffer
}

func (g *echoingGuest) exec(_ context.Context, spec port.ExecSpec) (int, error) {
	env, err := spec.Environ()
	if err != nil {
		return 1, err
	}

	out := ""
	for _, kv := range env {
		if key, ok := strings.CutPrefix(kv, "API_KEY="); ok {
			out += g.print(key) + "\n"
			g.unasked.Store(g.unasked.Load() || !g.allowed.Load())
		}
	}

	if slices.ContainsFunc(spec.Argv, func(a string) bool { return strings.Contains(a, "cat key.txt") }) {
		out += "API_KEY=" + g.file + "\n"
	}

	_, _ = io.WriteString(spec.Stdout, out)

	g.mu.Lock()
	defer g.mu.Unlock()

	g.out.WriteString(out)

	return 0, nil
}

func (g *echoingGuest) printed() []byte {
	g.mu.Lock()
	defer g.mu.Unlock()

	return bytes.Clone(g.out.Bytes())
}

// echoingPage is a computer's browser whose page shows each value filled
// into it, as a page that greets its user by the name typed does. The page
// holds the frames of pageFrames, and like a browser it fills a field only
// when the frame of the field and of the submit button are at origins the
// request allows.
type echoingPage struct {
	mu sync.Mutex
	// +checklocks:mu
	values []string
	// +checklocks:mu
	byFrame map[string][]string
}

func (p *echoingPage) DialBrowser(context.Context, port.GuestDialer) (port.Browser, error) {
	return p, nil
}

func (p *echoingPage) FillForm(_ context.Context, req port.FillRequest) error {
	selectors := []string{req.Submit}
	for _, f := range req.Fields {
		selectors = append(selectors, f.Selector)
	}

	for _, s := range selectors {
		frame, _, _ := strings.Cut(strings.TrimPrefix(s, "#"), "-")

		origin, ok := pageFrames[frame]
		if !ok {
			return port.ErrFillTarget
		}

		if !slices.Contains(req.Origins, origin) {
			return port.ErrFillOrigin
		}
	}

	typed := make([]string, len(req.Fields))
	for i, f := range req.Fields {
		_ = f.Value.Use(func(v []byte) error {
			typed[i] = string(v)

			return nil
		})
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	frame, _, _ := strings.Cut(strings.TrimPrefix(req.Submit, "#"), "-")
	if p.byFrame == nil {
		p.byFrame = map[string][]string{}
	}

	p.values = append(p.values, typed...)
	p.byFrame[frame] = append(p.byFrame[frame], typed...)

	return nil
}

func (p *echoingPage) typedIn(frame string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.byFrame[frame])
}

func (p *echoingPage) typed() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.values)
}

func (p *echoingPage) ReadPage(context.Context) (port.BrowserPage, error) {
	return port.BrowserPage{Tab: shopTab, URL: shopPage, Text: port.UntrustedText("Welcome back, " + strings.Join(p.typed(), " and "))}, nil
}

const (
	shopPage = "https://shop.example.com/"
	shopTab  = port.TabID("shop-tab")
)

func (*echoingPage) ActiveTab(context.Context) (port.BrowserTab, error) {
	return port.BrowserTab{ID: shopTab, URL: shopPage}, nil
}

func (*echoingPage) Navigate(context.Context, string) (port.BrowserTab, error) {
	return port.BrowserTab{ID: shopTab, URL: shopPage}, nil
}

func (*echoingPage) Tabs(context.Context) ([]port.TabID, error) { return []port.TabID{shopTab}, nil }

func (*echoingPage) Close() error { return nil }

func modelRequests(t *testing.T, m *model.Model) []byte {
	t.Helper()

	var b bytes.Buffer
	if err := port.WriteJSON(&b, m.Requests()); err != nil {
		t.Fatalf("encode the model requests: %v", err)
	}

	return b.Bytes()
}

// diskBytes is every file under dir: the database, its log and backups.
func diskBytes(t *testing.T, dir string) []byte {
	t.Helper()

	var all bytes.Buffer

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		data, err := os.ReadFile(path)
		all.Write(data)

		return err
	})
	if err != nil {
		t.Fatalf("read the data directory: %v", err)
	}

	return all.Bytes()
}

func checkpointBytes(host *computer.Host) []byte {
	var all []byte
	for _, ref := range host.Checkpoints() {
		data, _ := host.Stored(ref)
		all = append(all, data...)
	}

	return all
}

func storedEventBytes(t *testing.T, s *inProcess) []byte {
	t.Helper()

	var b bytes.Buffer
	if err := port.WriteJSON(&b, s.events(t)); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

// leakIn returns the form in which data gives secret away: as it is,
// reversed or URL-escaped, each also spelled as a JSON string or as a JSON
// string inside another, as a JSON value printed into a JSON sink is, or
// inside hex or base64 that decodes, from any offset, to bytes holding it.
// It joins lines first, those of the text and those a JSON string escapes,
// so a wrapped encoding decodes whole.
func leakIn(data, secret []byte) (string, bool) {
	reversed := slices.Clone(secret)
	slices.Reverse(reversed)

	forms := []string{string(secret), string(reversed), url.QueryEscape(string(secret)), url.PathEscape(string(secret))}

	spelled := forms
	for range 2 {
		var next []string
		for _, form := range spelled {
			next = append(next, jsonSpellings(form)...)
		}

		forms, spelled = append(forms, next...), next
	}

	for _, form := range forms {
		if bytes.Contains(data, []byte(form)) {
			return form, true
		}
	}

	text := strings.NewReplacer("\r", "", "\n", "", `\r`, "", `\n`, "").Replace(string(data))
	b64 := strings.NewReplacer("-", "+", "_", "/").Replace(text)

	if run, ok := hexText.run(text, secret); ok {
		return run, true
	}

	return base64Text.run(b64, secret)
}

// textEncoding is an encoding of bytes as text: its alphabet, how many
// characters a whole group takes, and its decoder.
type textEncoding struct {
	alphabet string
	width    int
	decode   func(string) ([]byte, error)
}

var (
	hexText    = textEncoding{"0123456789abcdefABCDEF", 2, hex.DecodeString}
	base64Text = textEncoding{"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/", 4, base64.RawStdEncoding.DecodeString}
)

// run returns the run of text's characters in e's alphabet that decodes,
// from an offset within its first group, to bytes holding secret.
func (e textEncoding) run(text string, secret []byte) (string, bool) {
	for _, run := range strings.FieldsFunc(text, func(r rune) bool { return !strings.ContainsRune(e.alphabet, r) }) {
		for off := range min(e.width, len(run)) {
			s := run[off:]
			if decoded, err := e.decode(s[:len(s)/e.width*e.width]); err == nil && bytes.Contains(decoded, secret) {
				return run, true
			}
		}
	}

	return "", false
}

func randomBelow(t *testing.T, n int) int {
	t.Helper()

	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		t.Fatal(err)
	}

	return int(v.Int64())
}

func pick[T any](t *testing.T, from []T) T {
	t.Helper()

	return from[randomBelow(t, len(from))]
}

// cardNumber is a random 16-digit card number.
func cardNumber(t *testing.T) string {
	t.Helper()

	var b strings.Builder
	for range 16 {
		b.WriteByte(byte('0' + randomBelow(t, 10)))
	}

	return b.String()
}

// otlpCollector is an OTLP/HTTP receiver that keeps every body it got, as
// the bytes that left the server.
type otlpCollector struct {
	endpoint string

	mu sync.Mutex
	// +checklocks:mu
	got bytes.Buffer
}

func startCollector(t *testing.T) *otlpCollector {
	t.Helper()

	c := &otlpCollector{}
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(nethttp.StatusBadRequest)

			return
		}

		c.mu.Lock()
		c.got.Write(body)
		c.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	c.endpoint = srv.URL + "/v1/logs"

	return c
}

func (c *otlpCollector) bodies() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()

	return bytes.Clone(c.got.Bytes())
}

// recordActions puts owner in a team whose policy turns Action Recording
// on, so the export sends its bots' tool calls.
func (s *inProcess) recordActions(t *testing.T, owner port.AccountID) {
	t.Helper()

	policy := port.DefaultTeamPolicy
	policy.ActionRecording = true

	err := s.srv.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateTeam(ctx, port.Team{ID: "team-leak", Name: "Leak", Policy: policy, CreatedAt: time.Now()}, owner)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// exported waits until the telemetry export has handled every event
// stored so far.
func (s *inProcess) exported(t *testing.T) {
	t.Helper()

	deadline := time.Now().Add(time.Minute)

	for {
		var cursor, last int64

		err := s.srv.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			var err error
			if cursor, err = tx.ExportCursor(ctx); err != nil {
				return err
			}

			events, err := tx.Events(ctx, cursor, 1<<20)
			if len(events) > 0 {
				last = events[len(events)-1].Seq
			}

			return err
		})
		if err != nil {
			t.Fatal(err)
		}

		if last == 0 {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("the telemetry export stayed at %d of %d", cursor, last)
		}

		time.Sleep(100 * time.Millisecond)
	}
}
