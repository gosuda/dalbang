package anthropic_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"gosuda.org/dalbang/internal/out/anthropic"
	"gosuda.org/dalbang/internal/port"
)

var (
	opus   = port.ModelRef{Provider: port.ProviderAnthropic, ID: "claude-opus-5-5"}
	sonnet = port.ModelRef{Provider: port.ProviderAnthropic, ID: "claude-sonnet-5-5"}
)

// table is the capability table the tests configure: opus may use the
// computer toolset and search the web, sonnet only takes images.
func table() []anthropic.ModelConfig {
	return []anthropic.ModelConfig{
		{ID: opus.ID, Capabilities: port.ModelCapabilities{
			ImageInput: true, Computer: port.ComputerToolset, Search: port.SearchSources{Web: true},
			Screenshot: port.ScreenshotLimit{LongEdge: 2576, Pixels: 3_750_000},
		}},
		{ID: sonnet.ID, Capabilities: port.ModelCapabilities{ImageInput: true, Computer: port.ComputerFunctions}},
	}
}

// fakeAPI is a Messages endpoint that answers every request with reply and
// keeps the request bodies.
type fakeAPI struct {
	mu sync.Mutex
	// +checklocks:mu
	bodies [][]byte
	reply  http.HandlerFunc
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body bytes.Buffer
	_, _ = body.ReadFrom(r.Body)

	f.mu.Lock()
	f.bodies = append(f.bodies, body.Bytes())
	f.mu.Unlock()

	f.reply(w, r)
}

func (f *fakeAPI) body(i int) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.bodies[i]
}

func (f *fakeAPI) requests(t *testing.T) []sentRequest {
	t.Helper()

	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]sentRequest, len(f.bodies))
	for i, b := range f.bodies {
		if err := json.Unmarshal(b, &out[i]); err != nil {
			t.Fatalf("request %d is not JSON: %v", i, err)
		}
	}

	return out
}

// sentRequest is the part of a Messages request body the tests read.
type sentRequest struct {
	Model        string          `json:"model"`
	MaxTokens    int64           `json:"max_tokens"`
	Stream       bool            `json:"stream"`
	CacheControl *cacheControl   `json:"cache_control"`
	System       []sentBlock     `json:"system"`
	Tools        []sentTool      `json:"tools"`
	Messages     []sentMessage   `json:"messages"`
	Thinking     json.RawMessage `json:"thinking"`
}

type cacheControl struct {
	Type string `json:"type"`
}

type sentTool struct {
	Type         string          `json:"type"`
	Name         string          `json:"name"`
	InputSchema  json.RawMessage `json:"input_schema"`
	Configs      json.RawMessage `json:"configs"`
	CacheControl *cacheControl   `json:"cache_control"`
}

type sentMessage struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
}

// sentBlock is one content block, with the fields of every kind the tests
// send.
type sentBlock struct {
	Type         string          `json:"type"`
	Text         string          `json:"text"`
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Input        json.RawMessage `json:"input"`
	ToolsetName  string          `json:"toolset_name"`
	ToolUseID    string          `json:"tool_use_id"`
	IsError      bool            `json:"is_error"`
	Content      []sentBlock     `json:"content"`
	Source       *imageSource    `json:"source"`
	CacheControl *cacheControl   `json:"cache_control"`
}

type imageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

func block(t *testing.T, raw json.RawMessage) sentBlock {
	t.Helper()

	var b sentBlock
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("block %s: %v", raw, err)
	}

	return b
}

// fixture replies with the hand-written stream testdata/name.
func fixture(t *testing.T, name string) http.HandlerFunc {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}

	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(data)
	}
}

// statusReply answers with an API error of the status and type.
func statusReply(status int, errType string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"` + errType + `","message":"no"}}`))
	}
}

// newModel serves reply and returns a Model that talks to it, with a fresh
// random API key, and the blob store it reads images from.
func newModel(t *testing.T, reply http.HandlerFunc) (*anthropic.Model, *fakeAPI, blobStore) {
	t.Helper()

	api := &fakeAPI{reply: reply}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)

	blobs := blobStore{}

	m, err := anthropic.New(anthropic.Config{
		APIKey: rand.Text(), BaseURL: srv.URL, HTTPClient: srv.Client(), Models: table(),
	}, blobs)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return m, api, blobs
}

// collect ranges over an answer and returns its events and its failure.
func collect(ctx context.Context, m port.Model, req port.ModelRequest) ([]port.ModelEvent, error) {
	var events []port.ModelEvent

	for e, err := range m.Generate(ctx, req) {
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

type blobStore map[port.BlobRef][]byte

func (b blobStore) PutBlob(_ context.Context, data []byte) (port.BlobRef, error) {
	ref := port.BlobRefOf(data)
	b[ref] = bytes.Clone(data)

	return ref, nil
}

func (b blobStore) Blob(_ context.Context, ref port.BlobRef) ([]byte, error) {
	data, ok := b[ref]
	if !ok {
		return nil, port.ErrNotFound
	}

	return bytes.Clone(data), nil
}

func (b blobStore) BlobSize(_ context.Context, ref port.BlobRef) (int64, error) {
	data, ok := b[ref]
	if !ok {
		return 0, port.ErrNotFound
	}

	return int64(len(data)), nil
}

func compact(t *testing.T, data []byte) string {
	t.Helper()

	var buf bytes.Buffer
	if err := json.Compact(&buf, data); err != nil {
		t.Fatalf("compact %s: %v", data, err)
	}

	return buf.String()
}
