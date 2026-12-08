package responses_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/out/responses"
	"gosuda.org/dalbang/internal/port"
)

// The models the tests configure: two of OpenAI's, so a continuation can
// meet a model of its own provider that did not make it, and one of xAI's.
var (
	gpt     = port.ModelRef{Provider: port.ProviderOpenAI, ID: "gpt-5.5"}
	gptMini = port.ModelRef{Provider: port.ProviderOpenAI, ID: "gpt-5.5-mini"}
	grok    = port.ModelRef{Provider: port.ProviderXAI, ID: "grok-4.7"}
)

var screenshotLimit = port.ScreenshotLimit{LongEdge: 1568, Pixels: 1_200_000}

func configOf(provider port.Provider) []responses.ModelConfig {
	if provider == port.ProviderXAI {
		return []responses.ModelConfig{{ID: grok.ID, Capabilities: port.ModelCapabilities{
			ImageInput: true, Computer: port.ComputerFunctions, Screenshot: screenshotLimit,
			Search: port.SearchSources{Web: true, X: true},
		}}}
	}

	return []responses.ModelConfig{
		{ID: gpt.ID, Capabilities: port.ModelCapabilities{
			ImageInput: true, Computer: port.ComputerActions, Screenshot: screenshotLimit,
			Search: port.SearchSources{Web: true},
		}},
		{ID: gptMini.ID, Capabilities: port.ModelCapabilities{ImageInput: true, Screenshot: screenshotLimit}},
	}
}

// sent is one request the fake provider received.
type sent struct {
	Path          string
	Authorization string
	Body          []byte
}

// sentBody is the part of a request body these tests read.
type sentBody struct {
	Model              string            `json:"model"`
	Instructions       string            `json:"instructions"`
	Store              *bool             `json:"store"`
	Stream             bool              `json:"stream"`
	Include            []string          `json:"include"`
	MaxOutputTokens    int64             `json:"max_output_tokens"`
	PreviousResponseID *string           `json:"previous_response_id"`
	Tools              []json.RawMessage `json:"tools"`
	Input              []json.RawMessage `json:"input"`
}

// provider is a fake Responses API endpoint that records each request and
// answers it with reply.
type provider struct {
	t   *testing.T
	key string
	mu  sync.Mutex
	// +checklocks:mu
	sent  []sent
	reply http.HandlerFunc
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		p.t.Errorf("read request body: %v", err)
	}

	p.mu.Lock()
	p.sent = append(p.sent, sent{Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), Body: body})
	p.mu.Unlock()

	p.reply(w, r)
}

func (p *provider) requests() []sent {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]sent(nil), p.sent...)
}

// only returns the one request sent, checked for what every request must
// carry: the provider keeps nothing, and the encrypted reasoning comes back.
func (p *provider) only() sentBody {
	p.t.Helper()

	reqs := p.requests()
	if len(reqs) != 1 {
		p.t.Fatalf("the provider got %d requests, want 1", len(reqs))
	}

	r := reqs[0]
	if r.Path != "/v1/responses" || r.Authorization != "Bearer "+p.key {
		p.t.Errorf("request to %q with Authorization %q, want /v1/responses with the configured key", r.Path, r.Authorization)
	}

	var b sentBody
	if err := json.Unmarshal(r.Body, &b); err != nil {
		p.t.Fatalf("the request body is not JSON: %v\n%s", err, r.Body)
	}

	checkStateless(p.t, b)

	return b
}

func checkStateless(t *testing.T, b sentBody) {
	t.Helper()

	if b.Store == nil || *b.Store || !b.Stream || b.PreviousResponseID != nil {
		t.Errorf("store %v, stream %v, previous_response_id %v: want store false, a stream and no previous response", b.Store, b.Stream, b.PreviousResponseID)
	}

	if !reflect.DeepEqual(b.Include, []string{"reasoning.encrypted_content"}) {
		t.Errorf("include = %q, want [reasoning.encrypted_content]", b.Include)
	}
}

// newModel returns a Model of provider p that reaches a fake endpoint
// answering with reply, and reads images from blobs.
func newModel(t *testing.T, p port.Provider, blobs port.BlobStore, reply http.HandlerFunc) (*responses.Model, *provider) {
	t.Helper()

	fake := &provider{t: t, key: rand.Text(), reply: reply}
	srv := httptest.NewTLSServer(fake)
	t.Cleanup(srv.Close)

	m, err := responses.New(responses.Config{
		Provider: p, APIKey: fake.key, BaseURL: srv.URL + "/v1", HTTPClient: srv.Client(), Models: configOf(p),
	}, blobs)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return m, fake
}

// fixture answers with the event stream in testdata/name.
func fixture(t *testing.T, name string) http.HandlerFunc {
	t.Helper()

	stream, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	return streamOf(string(stream))
}

func streamOf(stream string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}
}

// completed is a stream that ends at once with a completed response
// holding items, each a JSON object.
func completed(items ...string) string {
	output := "[" + string(bytes.Join(toBytes(items), []byte(","))) + "]"

	return "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":1,\"response\":" +
		"{\"id\":\"resp_x\",\"object\":\"response\",\"created_at\":1765180800,\"model\":\"gpt-5.5\",\"status\":\"completed\"," +
		"\"output\":" + output + ",\"usage\":{\"input_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":0},\"output_tokens\":5," +
		"\"output_tokens_details\":{\"reasoning_tokens\":0},\"total_tokens\":15}}}\n\n"
}

func toBytes(ss []string) [][]byte {
	out := make([][]byte, len(ss))
	for i, s := range ss {
		out[i] = []byte(s)
	}

	return out
}

// collect ranges over an answer and returns its events and its failure,
// checking that a failure is the last value yielded.
func collect(t *testing.T, seq iter.Seq2[port.ModelEvent, error]) ([]port.ModelEvent, error) {
	t.Helper()

	var (
		events []port.ModelEvent
		failed error
	)

	for e, err := range seq {
		if failed != nil {
			t.Fatalf("a value after the failure %v: %#v, %v", failed, e, err)
		}

		if err != nil {
			failed = err
			continue
		}

		events = append(events, e)
	}

	return events, failed
}

// jsonEqual reports whether a and b hold the same JSON value.
func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()

	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, a)
	}

	if err := json.Unmarshal(b, &vb); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}

	return reflect.DeepEqual(va, vb)
}

// checkEvents compares got with want: a continuation's bytes as JSON
// values, everything else exactly.
func checkEvents(t *testing.T, got, want []port.ModelEvent) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d:\n got %#v\nwant %#v", len(got), len(want), got, want)
	}

	for i := range want {
		if !sameEvent(t, got[i], want[i]) {
			t.Errorf("event %d:\n got %#v\nwant %#v", i, got[i], want[i])
		}
	}
}

func sameEvent(t *testing.T, got, want port.ModelEvent) bool {
	t.Helper()

	switch w := want.(type) {
	case port.Continuation:
		g, ok := got.(port.Continuation)
		return ok && sameContinuation(t, g, w)
	case port.TextPart:
		g, ok := got.(port.TextPart)
		return ok && sameText(t, g, w)
	case port.ToolCallPart:
		g, ok := got.(port.ToolCallPart)
		return ok && sameCall(t, g, w)
	default:
		return reflect.DeepEqual(got, want)
	}
}

func sameText(t *testing.T, got, want port.TextPart) bool {
	t.Helper()

	return got.Text == want.Text && reflect.DeepEqual(got.Citations, want.Citations) && sameContinuation(t, got.Native, want.Native)
}

func sameCall(t *testing.T, got, want port.ToolCallPart) bool {
	t.Helper()

	return got.Call.ID == want.Call.ID && got.Call.Name == want.Call.Name &&
		jsonEqual(t, got.Call.Args, want.Call.Args) && sameContinuation(t, got.Native, want.Native)
}

func sameContinuation(t *testing.T, got, want port.Continuation) bool {
	t.Helper()

	if len(want.Data) == 0 {
		return len(got.Data) == 0
	}

	return got.Producer == want.Producer && len(got.Data) > 0 && jsonEqual(t, got.Data, want.Data)
}

func native(model port.ModelRef, item string) port.Continuation {
	return port.Continuation{Producer: model, Data: []byte(item)}
}

// screenshot stores a small PNG in blobs and returns its ref and bytes.
func screenshot(t *testing.T, blobs *memrepo.Repo) (port.BlobRef, []byte) {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(1, 1, color.RGBA{R: 0xff, A: 0xff})

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}

	ref, err := blobs.PutBlob(t.Context(), buf.Bytes())
	if err != nil {
		t.Fatalf("PutBlob: %v", err)
	}

	return ref, buf.Bytes()
}

// checkInternal asserts that err is a failure without a port code, which
// no retry gets past.
func checkInternal(t *testing.T, err error) {
	t.Helper()

	if err == nil {
		t.Fatal("no failure, want an internal one")
	}

	if code, _ := port.Classify(err); code != port.CodeInternal {
		t.Errorf("failure %v has code %s, want an internal failure", err, code)
	}
}

var errNotCalled = errors.New("the provider must not be called")

func refuse(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		t.Error(errNotCalled)
		w.WriteHeader(http.StatusTeapot)
	}
}
