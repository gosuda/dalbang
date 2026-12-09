package anthropic_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"gosuda.org/dalbang/internal/out/anthropic"
	"gosuda.org/dalbang/internal/port"
)

// TestGenerate_pauseTurn: a paused search answer yields its search blocks as
// continuations and its cited text with citations and the block as Native.
// Sending the transcript again, the answer appended and stored on the way,
// sends those blocks unchanged, with the web search tool still offered.
func TestGenerate_pauseTurn(t *testing.T) {
	t.Parallel()

	m, _, _ := newModel(t, fixture(t, "search.sse"))

	req := request(opus, userText("news?"))
	req.Search = port.SearchSources{Web: true}

	events, err := collect(t.Context(), m, req)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	search := port.Continuation{Producer: opus, Data: []byte(`{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"dalbang release"}}`)}
	results := port.Continuation{Producer: opus, Data: []byte(`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://news.example/a","title":"Release notes","encrypted_content":"enc-content-1","page_age":null}]}`)}
	cited := port.TextPart{
		Text:      "It shipped.",
		Native:    port.Continuation{Producer: opus, Data: []byte(`{"type":"text","text":"It shipped.","citations":[{"type":"web_search_result_location","url":"https://news.example/a","title":"Release notes","cited_text":"v1 shipped","encrypted_index":"enc-index-1"}]}`)},
		Citations: []port.Citation{{URL: "https://news.example/a", Title: "Release notes"}},
	}
	want := []port.ModelEvent{
		port.TokenUsage{Input: 7, Output: 1},
		search, results,
		port.TextDelta{Text: "It shipped."},
		cited,
		port.TokenUsage{Input: 7, Output: 30},
		port.StopPaused,
	}

	if got := normalize(t, events); !reflect.DeepEqual(got, want) {
		t.Fatalf("events =\n%#v\nwant\n%#v", got, want)
	}

	answer := port.Message{Role: port.MessageAssistant, Parts: []port.Part{events[1].(port.Part), events[2].(port.Part), events[4].(port.Part)}}
	resumed := req
	resumed.Transcript = append(slices.Clone(req.Transcript), roundTrip(t, answer))

	sent, _ := send(t, resumed)

	if got, want := compactAll(t, sent.Messages[1].Content), []string{string(search.Data), string(results.Data), string(cited.Native.Data)}; !slices.Equal(got, want) {
		t.Errorf("the paused answer went back as\n%v\nwant\n%v", got, want)
	}

	if len(sent.Tools) != 1 || sent.Tools[0].Type != "web_search_20250305" || sent.Tools[0].Name != "web_search" {
		t.Errorf("tools = %+v, want web search", sent.Tools)
	}
}

// roundTrip stores msg as the transcript store does and loads it back.
func roundTrip(t *testing.T, msg port.Message) port.Message {
	t.Helper()

	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("store: %v", err)
	}

	var out port.Message
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("load: %v", err)
	}

	return out
}

// TestGenerate_failures: a failure is the last value; an overloaded API, a
// limited rate, a server error and a stream cut short are ErrUnavailable,
// and the rest is internal.
func TestGenerate_failures(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		reply func(t *testing.T) http.HandlerFunc
		want  port.Code
	}{
		{"overloaded mid-stream", func(t *testing.T) http.HandlerFunc { return fixture(t, "overloaded.sse") }, port.CodeUnavailable},
		{"cut short", func(t *testing.T) http.HandlerFunc { return fixture(t, "cut.sse") }, port.CodeUnavailable},
		{"unknown block", func(t *testing.T) http.HandlerFunc { return fixture(t, "unknown_block.sse") }, port.CodeInternal},
		{"429", func(*testing.T) http.HandlerFunc { return statusReply(429, "rate_limit_error") }, port.CodeUnavailable},
		{"529", func(*testing.T) http.HandlerFunc { return statusReply(529, "overloaded_error") }, port.CodeUnavailable},
		{"500", func(*testing.T) http.HandlerFunc { return statusReply(500, "api_error") }, port.CodeUnavailable},
		{"503", func(*testing.T) http.HandlerFunc { return statusReply(503, "api_error") }, port.CodeUnavailable},
		{"502 from a proxy", func(*testing.T) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "bad gateway", http.StatusBadGateway) }
		}, port.CodeUnavailable},
		{"400", func(*testing.T) http.HandlerFunc { return statusReply(400, "invalid_request_error") }, port.CodeInternal},
		{"401", func(*testing.T) http.HandlerFunc { return statusReply(401, "authentication_error") }, port.CodeInternal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			m, _, _ := newModel(t, tc.reply(t))

			var last error

			n := 0
			for _, err := range m.Generate(t.Context(), request(opus, userText("hi"))) {
				if last != nil {
					t.Fatal("a value after the failure")
				}

				last = err
				n++
			}

			if last == nil {
				t.Fatalf("no failure after %d values", n)
			}

			if code, _ := port.Classify(last); code != tc.want {
				t.Errorf("code = %s, want %s: %v", code, tc.want, last)
			}
		})
	}
}

// TestGenerate_streamReset: a stream the API resets over HTTP/2 after it
// began, as an edge does when it drops a connection, is ErrUnavailable.
func TestGenerate_streamReset(t *testing.T) {
	t.Parallel()

	api := &fakeAPI{reply: func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("the request came over %s, want HTTP/2", r.Proto)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-5-5\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n"))
		_ = http.NewResponseController(w).Flush()

		panic(http.ErrAbortHandler)
	}}
	srv := httptest.NewUnstartedServer(api)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	m, err := anthropic.New(anthropic.Config{APIKey: rand.Text(), BaseURL: srv.URL, HTTPClient: srv.Client(), Models: table()}, blobStore{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, err = collect(t.Context(), m, request(opus, userText("hi")))
	if code, _ := port.Classify(err); code != port.CodeUnavailable {
		t.Errorf("failed with %v (code %s), want code unavailable", err, code)
	}
}

// TestGenerate_unreachable: an API that cannot be reached is ErrUnavailable.
func TestGenerate_unreachable(t *testing.T) {
	t.Parallel()

	refuse := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	})

	m, err := anthropic.New(anthropic.Config{
		APIKey: rand.Text(), BaseURL: "http://api.invalid", HTTPClient: &http.Client{Transport: refuse}, Models: table(),
	}, blobStore{})
	if err != nil {
		t.Fatal(err)
	}

	_, err = collect(t.Context(), m, request(opus, userText("hi")))
	if !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// hang streams the start of an answer and then nothing, until the request
// ends, which it reports on ended.
func hang(t *testing.T, ended chan<- struct{}) http.HandlerFunc {
	t.Helper()

	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-5-5\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(ended)
	}
}

// TestGenerate_contextEnds: when ctx ends mid-answer, the last value is the
// cause of ctx and the request ends.
func TestGenerate_contextEnds(t *testing.T) {
	t.Parallel()

	ended := make(chan struct{})
	m, _, _ := newModel(t, hang(t, ended))

	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)

	cause := errors.New("the person stopped the task")

	var last error

	for e, err := range m.Generate(ctx, request(opus, userText("hi"))) {
		if _, ok := e.(port.TokenUsage); ok {
			cancel(cause)
		}

		last = err
	}

	if !errors.Is(last, cause) {
		t.Errorf("last value = %v, want the cause of ctx", last)
	}

	<-ended
}

// TestGenerate_breakCancels: leaving the loop ends the request.
func TestGenerate_breakCancels(t *testing.T) {
	t.Parallel()

	ended := make(chan struct{})
	m, _, _ := newModel(t, hang(t, ended))

	for range m.Generate(t.Context(), request(opus, userText("hi"))) {
		break
	}

	<-ended
}

// TestGenerate_cacheBreakpoints: the last tool, the instructions and the
// transcript's end are cache breakpoints, and no request asks the API to
// retry or names a model it was not given.
func TestGenerate_cacheBreakpoints(t *testing.T) {
	t.Parallel()

	req := request(opus, userText("hi"))
	req.Instructions = "Be brief."
	req.Search = port.SearchSources{Web: true}
	req.Tools = []port.ToolSpec{
		{Name: "read_page", Description: "Read a page.", Parameters: []byte(`{"type":"object","properties":{"url":{"type":"string"}},"required":["url"],"additionalProperties":false}`)},
	}

	sent, _ := send(t, req)

	got := fmt.Sprintf("model=%s max_tokens=%d stream=%v top=%v system=%s/%v tools=%s/%v,%s/%v",
		sent.Model, sent.MaxTokens, sent.Stream, sent.CacheControl != nil,
		sent.System[0].Text, sent.System[0].CacheControl != nil,
		sent.Tools[0].Name, sent.Tools[0].CacheControl != nil, sent.Tools[1].Type, sent.Tools[1].CacheControl != nil)
	if want := "model=claude-opus-5-5 max_tokens=4096 stream=true top=true system=Be brief./true tools=read_page/false,web_search_20250305/true"; got != want {
		t.Errorf("sent %s\nwant %s", got, want)
	}

	if got := compact(t, sent.Tools[0].InputSchema); got != compact(t, req.Tools[0].Parameters) {
		t.Errorf("schema = %s, want it as the tool wrote it", got)
	}
}

// TestGenerate_refusesBeyondCapabilities: a request the model's row does not
// allow fails as internal and reaches no API.
func TestGenerate_refusesBeyondCapabilities(t *testing.T) {
	t.Parallel()

	search := request(sonnet, userText("hi"))
	search.Search = port.SearchSources{Web: true}

	computer := request(sonnet, userText("hi"))
	computer.Computer = true

	noCap := request(opus, userText("hi"))
	noCap.MaxOutputTokens = 0

	for name, req := range map[string]port.ModelRequest{
		"search beyond the row":      search,
		"computer the row lacks":     computer,
		"no output cap":              noCap,
		"model not offered":          request(port.ModelRef{Provider: port.ProviderAnthropic, ID: "claude-haiku-5-5"}, userText("hi")),
		"model of another provider":  request(port.ModelRef{Provider: port.ProviderOpenAI, ID: opus.ID}, userText("hi")),
		"image the blob store lacks": request(opus, port.Message{Role: port.MessageUser, Parts: []port.Part{port.ImagePart{PNG: port.BlobRefOf([]byte("gone"))}}}),
	} {
		m, api, _ := newModel(t, fixture(t, "refusal.sse"))

		_, err := collect(t.Context(), m, req)
		if code, _ := port.Classify(err); err == nil || code != port.CodeInternal {
			t.Errorf("%s: err = %v, want an internal error", name, err)
		}

		if n := len(api.requests(t)); n != 0 {
			t.Errorf("%s: %d requests reached the API", name, n)
		}
	}
}

// TestModel_table: the capability table comes back as configured, and a
// model it lacks is ErrNotFound.
func TestModel_table(t *testing.T) {
	t.Parallel()

	m, _, _ := newModel(t, fixture(t, "refusal.sse"))

	if got := m.Offered(); !slices.Equal(got, []port.ModelRef{opus, sonnet}) {
		t.Errorf("Offered = %v", got)
	}

	caps, err := m.Capabilities(opus)
	if err != nil || caps != table()[0].Capabilities {
		t.Errorf("Capabilities(opus) = %+v, %v", caps, err)
	}

	if _, err := m.Capabilities(port.ModelRef{Provider: port.ProviderXAI, ID: opus.ID}); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("Capabilities of xai's model = %v, want ErrNotFound", err)
	}
}

// TestNew_rejectsTable: a table that claims what Claude does not do, or
// lists a model twice, is refused.
func TestNew_rejectsTable(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]anthropic.ModelConfig{
		"actions computer": {ID: "claude-x", Capabilities: port.ModelCapabilities{Computer: port.ComputerActions}},
		"search of X":      {ID: "claude-x", Capabilities: port.ModelCapabilities{Computer: port.ComputerFunctions, Search: port.SearchSources{X: true}}},
		"bad ID":           {ID: "claude x", Capabilities: port.ModelCapabilities{Computer: port.ComputerFunctions}},
		"listed twice":     table()[0],
	} {
		if _, err := anthropic.New(anthropic.Config{APIKey: rand.Text(), Models: append(table(), row)}, blobStore{}); err == nil {
			t.Errorf("%s: New took the table", name)
		}
	}

	if _, err := anthropic.New(anthropic.Config{Models: table()}, blobStore{}); err == nil {
		t.Error("New took no API key")
	}
}

// TestNew_acceptsNoComputer: a row with no computer use, as a config that
// leaves computer empty or out gives, is a model offered without the
// computer, not a table to refuse.
func TestNew_acceptsNoComputer(t *testing.T) {
	t.Parallel()

	haiku := port.ModelRef{Provider: port.ProviderAnthropic, ID: "claude-haiku-5-5"}
	row := anthropic.ModelConfig{ID: haiku.ID, Capabilities: port.ModelCapabilities{Search: port.SearchSources{Web: true}}}

	m, err := anthropic.New(anthropic.Config{APIKey: rand.Text(), Models: append(table(), row)}, blobStore{})
	if err != nil {
		t.Fatalf("New refused a model without the computer: %v", err)
	}

	if caps, err := m.Capabilities(haiku); err != nil || caps != row.Capabilities {
		t.Errorf("Capabilities(%v) = %+v, %v; want %+v", haiku, caps, err, row.Capabilities)
	}
}
