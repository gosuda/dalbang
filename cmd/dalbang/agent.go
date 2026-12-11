package main

import (
	"context"
	"fmt"
	"iter"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/out/anthropic"
	"gosuda.org/dalbang/internal/out/botframework"
	"gosuda.org/dalbang/internal/out/cdp"
	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/out/fetch"
	"gosuda.org/dalbang/internal/out/imap"
	mcpout "gosuda.org/dalbang/internal/out/mcp"
	"gosuda.org/dalbang/internal/out/media"
	"gosuda.org/dalbang/internal/out/oidc"
	"gosuda.org/dalbang/internal/out/otel"
	"gosuda.org/dalbang/internal/out/realtime"
	"gosuda.org/dalbang/internal/out/responses"
	"gosuda.org/dalbang/internal/out/slack"
	"gosuda.org/dalbang/internal/out/smtp"
	"gosuda.org/dalbang/internal/out/speech"
	"gosuda.org/dalbang/internal/out/webpush"
	"gosuda.org/dalbang/internal/out/x"
	"gosuda.org/dalbang/internal/port"
)

// agentFor builds what the app runs bots with, on the blob store the server
// opened.
type agentFor func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error)

// agent builds the bots' models, media and tools from c. A provider without
// an API key offers nothing, and each one left out is logged, so a server
// with no key still serves everything but bots.
func (c config) agent(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
	models, err := c.models(blobs, logger)
	if err != nil {
		return app.Agent{}, err
	}

	ag := app.Agent{
		Model: models, Web: fetch.New(), Mail: imap.New(egress.System(), nil), Browsers: cdp.Dialer{}, Budget: c.MonthlyTokenBudget,
		MCP: c.mcp(), SSO: c.sso(),
	}

	if ag.Channels, err = c.channels(); err != nil {
		return app.Agent{}, err
	}

	if c.Telemetry.Endpoint != "" {
		ag.Telemetry = otel.New(c.Telemetry.Endpoint, c.Telemetry.headers, http.DefaultTransport, buildVersion())
	}

	if ag.Notices, err = c.notices(); err != nil {
		return app.Agent{}, err
	}

	// checkAutoReviewModel has parsed it; empty leaves each bot's own model.
	if ref, err := parseModel(c.AutoReviewModel); err == nil {
		ag.ReviewModel = ref
	}

	if ag.Speech, ag.Realtime, err = c.voice(); err != nil {
		return app.Agent{}, err
	}

	mediaModels := c.mediaModels(logger)
	if len(mediaModels) > 0 {
		if ag.Media, err = media.New(http.DefaultTransport, blobs, mediaModels...); err != nil {
			return app.Agent{}, err
		}
	}

	return ag, nil
}

// voice builds the speech endpoint and the realtime model of c; nil for
// each that c leaves out.
func (c config) voice() (port.Speech, port.Realtime, error) {
	var (
		sp port.Speech
		rt port.Realtime
	)

	if c.Speech.BaseURL != "" {
		s, err := speech.New(http.DefaultTransport, c.Speech.speechConfig())
		if err != nil {
			return nil, nil, err
		}
		sp = s
	}

	// resolve has checked the realtime model; empty offers none.
	if ref, err := parseModel(c.Speech.RealtimeModel); err == nil {
		r, err := realtime.New(c.Speech.realtimeConfig(ref, c.Providers.of(ref.Provider)))
		if err != nil {
			return nil, nil, err
		}
		rt = r
	}

	return sp, rt, nil
}

// mcp builds the client of the MCP servers accounts connect, which reaches
// public addresses only, with the OAuth redirect at the API's landing route
// on the public origin, where it was before sign-ins finished in a session,
// so no client registered since needs another; without one, no OAuth sign-in
// can return.
func (c config) mcp() app.MCP {
	client := mcpout.New(mcpout.Transport(egress.System()), buildVersion())
	ag := app.MCP{Client: client, OAuth: client}

	// listen.resolve has checked the origin.
	if origin, err := c.Listen.http().Origin(); err == nil && origin != "" {
		ag.RedirectURI = origin + "/v1/mcp/oauth/callback"
	}

	return ag
}

// channels builds the adapters of the channels and meetings. Slack and
// Bot Framework reach public addresses only; Teams activities reach the
// server at the public origin, which Bot Framework needs to be HTTPS. X is
// on when the operator configured its account.
func (c config) channels() (app.Channels, error) {
	transport := mcpout.Transport(egress.System())
	ch := app.Channels{Slack: slack.New(transport), BotFramework: botframework.New(transport), SMTP: smtp.New(egress.System(), nil), Meetings: cdp.Dialer{}}

	if c.X.AccountID == "" {
		return ch, nil
	}

	var err error

	if ch.X, ch.Secrets, err = c.xAdapter(http.DefaultTransport); err != nil {
		return app.Channels{}, err
	}

	// x.resolve has required the origin, and listen.resolve has checked it.
	if origin, err := c.Listen.http().Origin(); err == nil {
		ch.XRedirectURI = origin + "/v1/x/oauth/callback"
	}

	return ch, nil
}

// xAdapter builds the adapter of the deployment's X account over transport,
// and the secrets of the deployment's own that the scrubber asks for: the
// three the operator set, and the tokens X has given the adapter since. It
// fails when the adapter cannot use the account's stored refresh token.
func (c config) xAdapter(transport http.RoundTripper) (*x.Client, func() []port.Secret, error) {
	client, err := x.New(x.Config{
		AccountID: c.X.AccountID, ClientID: c.X.ClientID, ClientSecret: c.X.clientSecret, BearerToken: c.X.bearerToken,
		Tokens: c.xTokenStore(),
	}, transport)
	if err != nil {
		return nil, nil, fmt.Errorf("%w; to sign the account in again, set its new refresh token and delete %s from the data directory", err, xTokensFile)
	}

	configured := []port.Secret{c.X.clientSecret, c.X.bearerToken, c.X.refreshToken}

	return client, func() []port.Secret {
		given := slices.DeleteFunc(client.Issued(), func(t port.Secret) bool { return slices.ContainsFunc(configured, t.Equal) })

		return slices.Concat(configured, given)
	}, nil
}

// sso builds the client of the providers teams sign in with, which
// reaches public addresses only, with the callback and the web client at
// the API's public origin; without one, no sign-in can return, and the
// server offers no single sign-on.
func (c config) sso() app.SSO {
	// listen.resolve has checked the origin.
	origin, err := c.Listen.http().Origin()
	if err != nil || origin == "" {
		return app.SSO{}
	}

	return app.SSO{OIDC: oidc.New(oidc.Transport(egress.System())), RedirectURI: origin + "/v1/sso/callback", WebReturn: origin + "/"}
}

// notices builds the escalation's channels: Web Push, which reaches push
// services at public addresses only and which browsers offer only on an
// https origin, and the relay's notification email, when mail has a host.
func (c config) notices() (app.Notices, error) {
	// listen.resolve has checked the origin.
	origin, _ := c.Listen.http().Origin()
	n := app.Notices{Origin: origin}

	if c.Mail.mailer != nil {
		n.Mailer = c.Mail.mailer
	}

	if strings.HasPrefix(origin, "https://") {
		pusher, err := webpush.New(webpush.Transport(egress.System()), origin)
		if err != nil {
			return app.Notices{}, err
		}

		n.Pusher = pusher
	}

	return n, nil
}

// models builds the adapter of each provider with a key, and offers their
// models with the default first.
func (c config) models(blobs port.BlobStore, logger *slog.Logger) (*offeredModels, error) {
	offered := &offeredModels{by: map[port.Provider]port.Model{}}

	for _, n := range c.Providers.named() {
		m, err := n.p.model(port.Provider(n.name), blobs, logger)
		if err != nil {
			return nil, fmt.Errorf("providers.%s: %w", n.name, err)
		}

		if m != nil {
			offered.by[port.Provider(n.name)] = m
			offered.order = append(offered.order, m.Offered()...)
		}
	}

	if def, err := parseModel(c.DefaultModel); err == nil {
		if i := slices.Index(offered.order, def); i > 0 {
			offered.order = slices.Insert(slices.Delete(offered.order, i, i+1), 0, def)
		}
	}

	if len(offered.order) == 0 {
		logger.Warn("no model is offered, so no bot can be created: set a provider's API key and list its models",
			slog.String("example", envName("providers.xai.api_key")))
	}

	return offered, nil
}

// model builds the adapter of provider name: Anthropic's Messages API, or
// the Responses API of xAI and OpenAI. A provider without a key or without
// models, whose key pays only for the realtime or media models, has none,
// and nil comes back.
func (p provider) model(name port.Provider, blobs port.BlobStore, logger *slog.Logger) (port.Model, error) {
	switch {
	case p.APIKey == "" && len(p.Models) > 0:
		logger.Warn("a provider lists models but has no API key, so they are not offered", slog.String("provider", string(name)))

		return nil, nil
	case p.APIKey == "" || len(p.Models) == 0:
		return nil, nil
	}

	if name == port.ProviderAnthropic {
		table := make([]anthropic.ModelConfig, len(p.Models))
		for i, m := range p.Models {
			table[i] = anthropic.ModelConfig{ID: m.ID, Capabilities: m.capabilities()}
		}

		return anthropic.New(anthropic.Config{APIKey: p.APIKey, BaseURL: p.BaseURL, Models: table}, blobs)
	}

	table := make([]responses.ModelConfig, len(p.Models))
	for i, m := range p.Models {
		table[i] = responses.ModelConfig{ID: m.ID, Capabilities: m.capabilities()}
	}

	return responses.New(responses.Config{Provider: name, APIKey: p.APIKey, BaseURL: p.BaseURL, Models: table}, blobs)
}

// mediaModels returns the media models whose provider has a key; check
// has made sure each names a provider that makes its kind.
func (c config) mediaModels(logger *slog.Logger) []media.Model {
	kinds := []struct {
		key, model string
		build      map[port.Provider]func(key, model string) media.Model
	}{
		{"media.image", c.Media.Image, map[port.Provider]func(string, string) media.Model{
			port.ProviderXAI: media.XAIImage, port.ProviderOpenAI: media.OpenAIImage,
		}},
		{"media.video", c.Media.Video, map[port.Provider]func(string, string) media.Model{
			port.ProviderXAI: media.XAIVideo,
		}},
	}

	var models []media.Model

	for _, k := range kinds {
		ref, err := parseModel(k.model)
		if err != nil {
			continue
		}

		key := c.Providers.of(ref.Provider).APIKey
		if key == "" {
			logger.Warn("a media model's provider has no API key, so it is not offered", slog.String("setting", k.key))

			continue
		}

		models = append(models, k.build[ref.Provider](key, ref.ID))
	}

	return models
}

// offeredModels is the deployment's port.Model: it sends each request to
// the adapter of its model's provider.
type offeredModels struct {
	// order is every offered model, the default first, then in the order
	// the config lists them.
	order []port.ModelRef
	by    map[port.Provider]port.Model
}

var _ port.Model = (*offeredModels)(nil)

func (o *offeredModels) Offered() []port.ModelRef { return slices.Clone(o.order) }

func (o *offeredModels) Capabilities(model port.ModelRef) (port.ModelCapabilities, error) {
	m, ok := o.by[model.Provider]
	if !ok {
		return port.ModelCapabilities{}, fmt.Errorf("model %s/%s: %w", model.Provider, model.ID, port.ErrNotFound)
	}

	return m.Capabilities(model)
}

func (o *offeredModels) Generate(ctx context.Context, req port.ModelRequest) iter.Seq2[port.ModelEvent, error] {
	m, ok := o.by[req.Model.Provider]
	if !ok {
		return func(yield func(port.ModelEvent, error) bool) {
			yield(nil, fmt.Errorf("model %s/%s is not offered", req.Model.Provider, req.Model.ID))
		}
	}

	return m.Generate(ctx, req)
}
