// Package realtime holds spoken conversations with a realtime voice model
// over the provider's realtime WebSocket. It implements port.Realtime for
// xAI's grok-voice models and OpenAI's gpt-realtime models, which share one
// event wire but set a session up differently.
//
// Every route, field and event name comes from these sources:
//
//   - OpenAI: the client and server event types of
//     github.com/openai/openai-go/v4 v4.3.0, package realtime (realtime.go:
//     SessionUpdateEventParam, RealtimeSessionCreateRequestParam,
//     RealtimeAudioConfigInputParam, RealtimeAudioConfigOutputParam,
//     RealtimeFunctionToolParam, ConversationItemCreateEventParam,
//     ConversationItemTruncateEventParam, ResponseCancelEventParam and
//     RealtimeServerEventUnion.AsAny, which lists every server event), its
//     endpoint "realtime" under the API root (realtime_websocket_binding.go)
//     and the model query parameter (realtime_websocket_test.go).
//   - xAI: https://docs.grok.com/developers/rest-api-reference/inference/voice.md
//     (section Realtime), its schema https://docs.grok.com/voice-realtime.ws.json,
//     and https://docs.grok.com/developers/model-capabilities/audio/speech-to-speech.md.
//     The schema nests a function tool under "function", while the guide and
//     xAI's cookbook (examples/voice-agent-phone/xai/src/index.ts in
//     github.com/xai-org/xai-cookbook) send it flat, as OpenAI does; the
//     working code wins, so both providers get the flat shape. By the same
//     rule xAI's response.cancelled, which only the cookbook handles, is
//     consumed. xAI takes audio.input.transcription.model, "grok-transcribe",
//     per the guide's section on OpenAI compatibility, though its schema
//     lists no such field.
//
// Audio is port.Audio both ways: each session asks for audio/pcm at 24 kHz
// in and out, so the adapter only base64-encodes and decodes it.
//
// A session asks for one reply at a time. OpenAI's reference lets one
// response at a time write to the default conversation (the documentation of
// ResponseCreateEventParam: "Only one Response can write to the default
// Conversation at a time"); xAI's reference is silent on it and shares the
// wire, so a session treats both alike. It sends response.create only when no
// reply is under way, as response.created and response.done tell, and holds
// a request made meanwhile until the reply ends.
package realtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/port"
)

// ErrProtocol means the provider sent an event its reference does not
// allow: unknown, not JSON, missing a field, or audio that ends inside a
// sample.
var ErrProtocol = errors.New("realtime: provider protocol violation")

// ProviderError is the provider refusing a session's setup.
type ProviderError struct {
	Type    string
	Code    string
	Message string
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("realtime: the provider reported %s (%s): %s", e.Type, e.Code, e.Message)
}

// The providers' public API roots.
const (
	xAIURL    = "https://api.x.ai/v1"
	openAIURL = "https://api.openai.com/v1"
)

// maxEvent bounds one server event. Audio comes in small deltas, but
// response.done repeats the whole reply's items and transcript.
const maxEvent = 16 << 20

var _ port.Realtime = (*Realtime)(nil)

// Config is the deployment's realtime model.
type Config struct {
	// Model is the realtime model, of xAI or OpenAI.
	Model port.ModelRef
	// APIKey is the key of the model's provider, sent as a bearer token.
	APIKey string
	// BaseURL replaces the provider's API root, /v1 included, when set.
	BaseURL string
	// Voice is the voice the model speaks with; empty, the provider's
	// default.
	Voice string
	// TranscriptionModel transcribes what the person says. OpenAI needs it,
	// since its realtime models transcribe nothing without one; xAI
	// transcribes without one, and grok-transcribe adds live updates.
	TranscriptionModel string
}

// FieldError rejects one field of a Config. Field is its name in snake
// case.
type FieldError struct {
	Field string
	Err   error
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Err.Error() }

func (e *FieldError) Unwrap() error { return e.Err }

// Validate checks that c names a valid model of xAI or OpenAI, a key, a
// usable base URL, and the transcription model OpenAI needs.
func (c Config) Validate() error {
	_, err := c.endpoint()

	return err
}

// endpoint returns the URL of c's realtime WebSocket, which names the model
// in its query and never the key.
func (c Config) endpoint() (string, error) {
	if err := c.check(); err != nil {
		return "", err
	}

	root := map[port.Provider]string{port.ProviderXAI: xAIURL, port.ProviderOpenAI: openAIURL}[c.Model.Provider]
	if c.BaseURL != "" {
		root = c.BaseURL
	}

	u, err := parseRoot(root)
	if err != nil {
		return "", err
	}

	u = u.JoinPath("realtime")
	u.RawQuery = url.Values{"model": {c.Model.ID}}.Encode()

	return u.String(), nil
}

// parseRoot reads an API root, which must be an absolute HTTP or HTTPS URL
// that carries no credentials, query or fragment.
func parseRoot(root string) (*url.URL, error) {
	u, err := url.Parse(root)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, &FieldError{Field: "base_url", Err: errors.New("must be an http or https URL without credentials, query or fragment")}
	}

	return u, nil
}

// check checks every field but the base URL.
func (c Config) check() error {
	switch {
	case c.Model.Validate() != nil:
		return &FieldError{Field: "model", Err: c.Model.Validate()}
	case c.Model.Provider != port.ProviderXAI && c.Model.Provider != port.ProviderOpenAI:
		return &FieldError{Field: "model", Err: fmt.Errorf("%s has no realtime model here; name an xai or openai one", c.Model.Provider)}
	case c.APIKey == "":
		return &FieldError{Field: "api_key", Err: fmt.Errorf("%s needs an API key for its realtime model", c.Model.Provider)}
	case c.Model.Provider == port.ProviderOpenAI && c.TranscriptionModel == "":
		return &FieldError{Field: "transcription_model", Err: errors.New("OpenAI's realtime models transcribe the person only with a transcription model")}
	default:
		return nil
	}
}

// Realtime dials sessions of one realtime model. It implements
// port.Realtime.
type Realtime struct {
	cfg      Config
	endpoint string
	client   *http.Client
	dialect  dialect
}

// New returns the Realtime of cfg.
func New(cfg Config) (*Realtime, error) {
	endpoint, err := cfg.endpoint()
	if err != nil {
		return nil, fmt.Errorf("realtime: %w", err)
	}

	d := openAI
	if cfg.Model.Provider == port.ProviderXAI {
		d = xAI
	}

	return &Realtime{
		cfg:      cfg,
		endpoint: endpoint,
		// The key goes in a header, which no redirect may carry elsewhere.
		client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		dialect: d,
	}, nil
}

// Model returns the configured realtime model.
func (r *Realtime) Model() port.ModelRef { return r.cfg.Model }

// Dial opens a session, sets it up with setup, and returns once the
// provider confirms the setup: a provider that refused it would keep its
// defaults, and with them tools the session must not offer. A provider that
// does not confirm within setupTimeout fails Dial as unavailable. The
// session lasts until ctx ends.
func (r *Realtime) Dial(ctx context.Context, setup port.RealtimeSetup) (port.RealtimeSession, error) {
	update, err := r.dialect.sessionUpdate(setup, r.cfg)
	if err != nil {
		return nil, err
	}

	conn, resp, err := websocket.Dial(ctx, r.endpoint, &websocket.DialOptions{
		HTTPClient: r.client,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + r.cfg.APIKey}},
	})
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}

		return nil, dialError(ctx, resp, err)
	}

	conn.SetReadLimit(maxEvent)

	s := newSession(ctx, conn, r.dialect)
	if err := s.write(ctx, update); err != nil {
		s.abort()

		return nil, err
	}

	if err := s.awaitSetup(ctx); err != nil {
		s.abort()

		return nil, err
	}

	return s, nil
}

// dialError classifies a failed handshake: overload, rate limits and an
// unreachable provider are unavailable, other answers internal.
func dialError(ctx context.Context, resp *http.Response, err error) error {
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case resp == nil:
		return fmt.Errorf("realtime: dial: %w: %w", port.ErrUnavailable, err)
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return fmt.Errorf("realtime: the handshake answered %d: %w", resp.StatusCode, port.ErrUnavailable)
	default:
		return fmt.Errorf("realtime: the handshake answered %d", resp.StatusCode)
	}
}
