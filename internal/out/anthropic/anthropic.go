// Package anthropic answers model requests with the Claude Messages API. It
// implements port.Model for the provider anthropic.
//
// Every answer streams. Thinking, redacted thinking and the blocks of the
// provider-native web search become Continuation parts that hold the block as
// the API sent it, so each goes back byte for byte, in its place, and only to
// the model that wrote it. A text block that carries citations keeps the
// block as its Native for the same reason.
//
// The computer tool is the toolset computer_toolset_20260801, offered
// without the members the computer tool has no action for. A call of one of
// its members comes out as a call of port.ComputerToolName whose arguments
// hold the one action the member is, such as {"actions":[{"type":"click",
// "at":{"x":10,"y":20},"button":"left"}]}. Its Native is the tool_use block,
// and its result goes back as the tool_result of that member, its text and
// screenshot together, marked as an error when the call failed.
//
// Web search is web_search_20250305. Unlike its later versions it runs in no
// container, so a paused answer resumes from the transcript alone.
package anthropic

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"gosuda.org/dalbang/internal/out/reach"
	"gosuda.org/dalbang/internal/port"
)

// Config says how to reach the API and which models the deployment offers.
// The SDK reads no credential, profile or base URL from the environment or
// the disk.
type Config struct {
	APIKey string
	// BaseURL replaces the public endpoint when set.
	BaseURL string
	// HTTPClient replaces http.DefaultClient when set.
	HTTPClient *http.Client
	// Models are the models offered, in the order clients are shown them.
	Models []ModelConfig
}

// ModelConfig is one row of the capability table: a Claude model ID and what
// the model can do.
type ModelConfig struct {
	ID           string
	Capabilities port.ModelCapabilities
}

// Model sends requests to the Messages API. It implements port.Model.
type Model struct {
	api     sdk.MessageService
	blobs   port.BlobStore
	offered []port.ModelRef
	caps    map[string]port.ModelCapabilities
}

var _ port.Model = (*Model)(nil)

var errNoKey = errors.New("anthropic: no API key")

// New returns a Model for cfg that reads the images of requests from blobs.
// It makes no request, and fails on a table that offers a model twice or
// claims what the API does not do: a computer use other than none, the
// toolset or a function, or a search of X.
func New(cfg Config, blobs port.BlobStore) (*Model, error) {
	if cfg.APIKey == "" {
		return nil, errNoKey
	}

	m := &Model{blobs: blobs, caps: make(map[string]port.ModelCapabilities, len(cfg.Models))}

	for _, mc := range cfg.Models {
		ref := port.ModelRef{Provider: port.ProviderAnthropic, ID: mc.ID}
		if err := ref.Validate(); err != nil {
			return nil, fmt.Errorf("anthropic: model %q: %w", mc.ID, err)
		}

		if _, ok := m.caps[mc.ID]; ok {
			return nil, fmt.Errorf("anthropic: model %q is listed twice", mc.ID)
		}

		if err := checkCapabilities(mc.Capabilities); err != nil {
			return nil, fmt.Errorf("anthropic: model %q: %w", mc.ID, err)
		}

		m.caps[mc.ID] = mc.Capabilities
		m.offered = append(m.offered, ref)
	}

	// Retrying is the agent loop's decision, so the SDK makes one attempt.
	opts := []option.RequestOption{
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(cfg.APIKey),
		option.WithMaxRetries(0),
		option.WithMiddleware(reach.Mark),
	}
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}

	if cfg.HTTPClient != nil {
		opts = append(opts, option.WithHTTPClient(cfg.HTTPClient))
	}

	m.api = sdk.NewClient(opts...).Messages

	return m, nil
}

func checkCapabilities(c port.ModelCapabilities) error {
	switch {
	case c.Computer != "" && c.Computer != port.ComputerToolset && c.Computer != port.ComputerFunctions:
		return fmt.Errorf("computer use %q is not one Claude offers", c.Computer)
	case c.Search.X:
		return errors.New("Claude cannot search X")
	default:
		return nil
	}
}

// Offered returns the models of the configuration, in its order.
func (m *Model) Offered() []port.ModelRef {
	return append([]port.ModelRef(nil), m.offered...)
}

// Capabilities returns the row of model in the configuration, and fails with
// ErrNotFound for a model it does not list.
func (m *Model) Capabilities(model port.ModelRef) (port.ModelCapabilities, error) {
	caps, ok := m.lookup(model)
	if !ok {
		return port.ModelCapabilities{}, fmt.Errorf("anthropic: model %q of %q: %w", model.ID, model.Provider, port.ErrNotFound)
	}

	return caps, nil
}

func (m *Model) lookup(model port.ModelRef) (port.ModelCapabilities, bool) {
	if model.Provider != port.ProviderAnthropic {
		return port.ModelCapabilities{}, false
	}

	caps, ok := m.caps[model.ID]

	return caps, ok
}

// Generate streams the answer to req, as port.Model says.
func (m *Model) Generate(ctx context.Context, req port.ModelRequest) iter.Seq2[port.ModelEvent, error] {
	return func(yield func(port.ModelEvent, error) bool) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()

		params, err := m.params(ctx, req)
		if err != nil {
			yield(nil, failure(ctx, err))
			return
		}

		stream := m.api.NewStreaming(ctx, params)
		defer func() { _ = stream.Close() }()

		a := answer{model: req.Model}
		for stream.Next() {
			events, err := a.read(stream.Current())
			if err != nil {
				yield(nil, err)
				return
			}

			for _, e := range events {
				if !yield(e, nil) {
					return
				}
			}

			if a.stopped {
				return
			}
		}

		if err := stream.Err(); err != nil {
			yield(nil, failure(ctx, err))
			return
		}

		yield(nil, failure(ctx, errCutShort))
	}
}
