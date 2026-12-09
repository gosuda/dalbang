// Package responses implements port.Model over the Responses API, which
// OpenAI and xAI both serve, with github.com/openai/openai-go/v4.
//
// Every request is stateless: store is false, the whole transcript goes each
// time, and the encrypted reasoning is asked for and sent back. The adapter
// writes the request body itself, so an item a provider made goes back byte
// for byte and a tool's schema goes as written; the SDK carries the request
// and decodes the event stream.
package responses

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"slices"

	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/packages/param"
	sdk "github.com/openai/openai-go/v4/responses"

	"gosuda.org/dalbang/internal/out/reach"
	"gosuda.org/dalbang/internal/port"
)

// The public endpoints of the providers that serve the Responses API.
const (
	openAIURL = "https://api.openai.com/v1"
	xAIURL    = "https://api.x.ai/v1"
)

// Config is one provider's account and the models the deployment offers
// from it. The adapter reads nothing from the environment, so an OpenAI key
// in OPENAI_API_KEY never reaches xAI.
type Config struct {
	// Provider is port.ProviderOpenAI or port.ProviderXAI.
	Provider port.Provider
	APIKey   string
	// BaseURL replaces the provider's public endpoint when set, as for a
	// gateway in front of it.
	BaseURL string
	// HTTPClient replaces the SDK's default client when set.
	HTTPClient *http.Client
	// Models are the models offered, in the order Offered lists them.
	Models []ModelConfig
}

// ModelConfig is one offered model and what the deployment says it can do.
type ModelConfig struct {
	ID           string
	Capabilities port.ModelCapabilities
}

// Model sends requests to the models of one provider. It implements
// port.Model.
type Model struct {
	provider port.Provider
	service  sdk.ResponseService
	blobs    port.BlobStore
	models   []ModelConfig
}

var _ port.Model = (*Model)(nil)

// New returns a Model for cfg that reads the images of a transcript from
// blobs. It makes no request.
func New(cfg Config, blobs port.BlobStore) (*Model, error) {
	base, err := baseURL(cfg)
	if err != nil {
		return nil, err
	}

	if err := checkModels(cfg.Provider, cfg.Models); err != nil {
		return nil, err
	}

	// Retrying is the agent loop's decision, so the SDK makes one attempt.
	opts := []option.RequestOption{
		option.WithBaseURL(base),
		option.WithAPIKey(cfg.APIKey),
		option.WithMaxRetries(0),
		option.WithMiddleware(reach.Mark),
	}
	if cfg.HTTPClient != nil {
		opts = append(opts, option.WithHTTPClient(cfg.HTTPClient))
	}

	return &Model{
		provider: cfg.Provider,
		service:  sdk.NewResponseService(opts...),
		blobs:    blobs,
		models:   slices.Clone(cfg.Models),
	}, nil
}

func baseURL(cfg Config) (string, error) {
	var public string

	switch cfg.Provider {
	case port.ProviderOpenAI:
		public = openAIURL
	case port.ProviderXAI:
		public = xAIURL
	case port.ProviderAnthropic:
		return "", fmt.Errorf("responses: %s does not serve the Responses API", cfg.Provider)
	default:
		return "", fmt.Errorf("responses: unknown provider %q", cfg.Provider)
	}

	if cfg.APIKey == "" {
		return "", fmt.Errorf("responses: no API key for %s", cfg.Provider)
	}

	if cfg.BaseURL != "" {
		return cfg.BaseURL, nil
	}

	return public, nil
}

func checkModels(provider port.Provider, models []ModelConfig) error {
	if len(models) == 0 {
		return fmt.Errorf("responses: no models offered from %s", provider)
	}

	for i, mc := range models {
		if err := checkModel(provider, mc); err != nil {
			return fmt.Errorf("responses: model %q: %w", mc.ID, err)
		}

		if slices.ContainsFunc(models[:i], func(o ModelConfig) bool { return o.ID == mc.ID }) {
			return fmt.Errorf("responses: model %q is offered twice", mc.ID)
		}
	}

	return nil
}

// checkModel rejects what the provider cannot do with a model: a computer
// toolset, which only Anthropic has; OpenAI's built-in computer tool or X
// search on another provider; and an image reader without the screenshot
// limit the agent loop scales its images to.
func checkModel(provider port.Provider, mc ModelConfig) error {
	if err := (port.ModelRef{Provider: provider, ID: mc.ID}).Validate(); err != nil {
		return err
	}

	c := mc.Capabilities

	if err := checkComputer(provider, c.Computer); err != nil {
		return err
	}

	if c.Search.X && provider != port.ProviderXAI {
		return fmt.Errorf("%s has no X search", provider)
	}

	if c.ImageInput && (c.Screenshot.LongEdge <= 0 || c.Screenshot.Pixels <= 0) {
		return errors.New("a model that reads images needs a positive screenshot limit")
	}

	return nil
}

// checkComputer accepts a model without the computer, one offered it as a
// function, and OpenAI's built-in tool on OpenAI.
func checkComputer(provider port.Provider, use port.ComputerUse) error {
	switch use {
	case "", port.ComputerFunctions:
		return nil
	case port.ComputerActions:
		if provider != port.ProviderOpenAI {
			return fmt.Errorf("%s has no built-in computer tool", provider)
		}

		return nil
	case port.ComputerToolset:
		return errors.New("the Responses API has no computer toolset")
	default:
		return fmt.Errorf("unknown computer use %q", use)
	}
}

// Offered returns the configured models in their configured order.
func (m *Model) Offered() []port.ModelRef {
	refs := make([]port.ModelRef, len(m.models))
	for i, mc := range m.models {
		refs[i] = port.ModelRef{Provider: m.provider, ID: mc.ID}
	}

	return refs
}

// Capabilities returns the configured capabilities of model, and fails
// with port.ErrNotFound for a model this provider's configuration lacks.
func (m *Model) Capabilities(model port.ModelRef) (port.ModelCapabilities, error) {
	i := m.find(model)
	if i < 0 {
		return port.ModelCapabilities{}, fmt.Errorf("responses: %s model %q: %w", model.Provider, model.ID, port.ErrNotFound)
	}

	return m.models[i].Capabilities, nil
}

func (m *Model) find(model port.ModelRef) int {
	if model.Provider != m.provider {
		return -1
	}

	return slices.IndexFunc(m.models, func(mc ModelConfig) bool { return mc.ID == model.ID })
}

// Generate streams the answer to req as port.Model describes.
func (m *Model) Generate(ctx context.Context, req port.ModelRequest) iter.Seq2[port.ModelEvent, error] {
	return func(yield func(port.ModelEvent, error) bool) {
		// Breaking out of the loop returns here, and the deferred cancel
		// ends the request.
		reqCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		body, err := m.requestBody(reqCtx, req)
		if err != nil {
			yield(nil, m.failure(ctx, err))
			return
		}

		var params sdk.ResponseNewParams
		param.SetJSON(body, &params)

		stream := m.service.NewStreaming(reqCtx, params)
		defer stream.Close()

		a := answer{model: req.Model, provider: m.provider, computer: req.Computer}

		for stream.Next() {
			events, done, err := a.next(stream.Current())
			if err != nil {
				yield(nil, m.failure(ctx, err))
				return
			}

			for _, e := range events {
				if !yield(e, nil) {
					return
				}
			}

			if done {
				return
			}
		}

		if err := stream.Err(); err != nil {
			yield(nil, m.failure(ctx, err))
			return
		}

		yield(nil, m.failure(ctx, fmt.Errorf("%w: the %s stream ended before the answer did", port.ErrUnavailable, m.provider)))
	}
}
