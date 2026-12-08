// Package media generates images and videos with the providers' HTTP APIs
// and keeps each result in the blob store. It implements port.Media.
//
// The request and answer shapes come from the providers' references:
//
//   - xAI image generation:
//     https://docs.grok.com/developers/rest-api-reference/inference/images.md
//   - xAI video generation and its polling:
//     https://docs.grok.com/developers/rest-api-reference/inference/videos.md
//     and https://docs.grok.com/developers/model-capabilities/video/generation.md
//   - xAI status codes: https://docs.grok.com/developers/debugging.md
//   - OpenAI image generation:
//     https://developers.openai.com/api/reference/resources/images
//   - OpenAI status codes: https://developers.openai.com/api/docs/guides/error-codes
//
// The body of a failed call is read as {"error": {"message": ...}}, the shape
// github.com/openai/openai-go/v4 v4.3.0 decodes (internal/apierror). Neither
// reference gives the status of a prompt refused by moderation; both give
// 400 and 422 for a request whose fields they reject. The deployment fixes
// every field of a generation request but the prompt, so a 400 or 422 to a
// generation request is reported as a declined prompt, with the provider's
// message as the reason. xAI also answers 400 to a wrong API key, which
// this reports as a declined prompt too.
//
// Each image comes back base64-encoded in the generation answer, so the API
// key is sent to the provider's API alone. A video is fetched from the
// temporary HTTPS URL its poll answer names, without the key.
package media

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"gosuda.org/dalbang/internal/port"
)

// ErrProtocol means a provider answered with a body its reference does not
// allow: not JSON, the wrong shape, an unknown status, or bytes that are not
// the kind of media asked for.
var ErrProtocol = errors.New("media: provider protocol violation")

var _ port.Media = (*Media)(nil)

const (
	// maxErrorBody bounds the body of a failed call; a longer one loses its
	// message, not the status that classifies it.
	maxErrorBody = 16 << 10
	// declined is the reason given for a declined prompt whose answer
	// carries no message.
	declined = "the provider declined this prompt"
)

// Model is one provider's model for one kind of media, as XAIImage,
// XAIVideo and OpenAIImage build it.
type Model struct {
	kind     port.MediaKind
	key      string
	name     string
	generate func(ctx context.Context, c caller, prompt string) ([]byte, error)
}

// Media generates media with at most one Model per kind. It implements
// port.Media.
type Media struct {
	transport http.RoundTripper
	blobs     port.BlobStore
	models    map[port.MediaKind]Model
}

// New returns a Media that sends its calls through transport, which follows
// no redirects since no provider call needs one, and stores results in
// blobs. It refuses a model without a key or a name, and two models for
// one kind, since Generate could not tell which the deployment meant.
func New(transport http.RoundTripper, blobs port.BlobStore, models ...Model) (*Media, error) {
	byKind := make(map[port.MediaKind]Model, len(models))
	for _, m := range models {
		if m.key == "" || m.name == "" {
			return nil, fmt.Errorf("media: the %s model needs an API key and a model name", m.kind)
		}
		if _, dup := byKind[m.kind]; dup {
			return nil, fmt.Errorf("media: two %s models configured", m.kind)
		}
		byKind[m.kind] = m
	}

	return &Media{transport: transport, blobs: blobs, models: byKind}, nil
}

// Offers reports whether a model is configured for kind.
func (m *Media) Offers(kind port.MediaKind) bool {
	_, ok := m.models[kind]

	return ok
}

// Generate makes one image or video for req and puts it in the blob store.
func (m *Media) Generate(ctx context.Context, req port.MediaRequest) (port.GeneratedMedia, error) {
	if err := req.Validate(); err != nil {
		return port.GeneratedMedia{}, err
	}
	model, ok := m.models[req.Kind]
	if !ok {
		return port.GeneratedMedia{}, fmt.Errorf("media: no %s model configured: %w", req.Kind, port.ErrNotFound)
	}

	data, err := model.generate(ctx, caller{transport: m.transport, key: model.key}, req.Prompt)
	if err != nil {
		return port.GeneratedMedia{}, err
	}
	mediaType, err := sniff(req.Kind, data)
	if err != nil {
		return port.GeneratedMedia{}, err
	}
	ref, err := m.blobs.PutBlob(ctx, data)
	if err != nil {
		return port.GeneratedMedia{}, fmt.Errorf("media: store %s: %w", req.Kind, err)
	}

	return port.GeneratedMedia{Blob: ref, MediaType: mediaType}, nil
}

// sniff returns the media type of data, judged from its bytes rather than
// from what the provider claims, and fails when they are not of kind.
func sniff(kind port.MediaKind, data []byte) (string, error) {
	if kind == port.MediaVideo {
		// An MP4 file opens with an ISO base media "ftyp" box.
		if len(data) >= 8 && string(data[4:8]) == "ftyp" {
			return "video/mp4", nil
		}

		return "", fmt.Errorf("%w: the video is not MP4", ErrProtocol)
	}
	mediaType := http.DetectContentType(data)
	if !strings.HasPrefix(mediaType, "image/") {
		return "", fmt.Errorf("%w: the image bytes are %s", ErrProtocol, mediaType)
	}

	return mediaType, nil
}

// call is one HTTP call to a provider. A body, when set, is a generation
// request, the only call that carries the prompt, and is sent as JSON. A
// 2xx answer longer than limit is refused.
type call struct {
	method string
	url    string
	body   any
	limit  int64
}

// caller sends a model's calls, with its key when key is set.
type caller struct {
	transport http.RoundTripper
	key       string
}

// json makes c and decodes its answer into out.
func (c caller) json(ctx context.Context, cl call, out any) error {
	body, err := c.send(ctx, cl)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%w: %s answered: %w", ErrProtocol, cl.where(), err)
	}

	return nil
}

// send makes cl and returns the body of a 2xx answer. A failure that
// waiting may cure wraps port.ErrUnavailable, a declined request is an
// *port.InvalidError for the prompt, and a call that ends with ctx fails
// with its cause.
func (c caller) send(ctx context.Context, cl call) ([]byte, error) {
	req, err := c.request(ctx, cl)
	if err != nil {
		return nil, err
	}
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}

		return nil, fmt.Errorf("media: %s: %w: %w", cl.where(), port.ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode/100 != 2 {
		return nil, statusError(cl, resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, cl.limit+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("media: read %s: %w: %w", cl.where(), port.ErrUnavailable, err)
	case int64(len(body)) > cl.limit:
		return nil, fmt.Errorf("%w: %s answered more than %d bytes", ErrProtocol, cl.where(), cl.limit)
	default:
		return body, nil
	}
}

// request builds the HTTP request of cl.
func (c caller) request(ctx context.Context, cl call) (*http.Request, error) {
	var body io.Reader = http.NoBody
	if cl.body != nil {
		payload, err := json.Marshal(cl.body)
		if err != nil {
			return nil, fmt.Errorf("media: encode %s: %w", cl.where(), err)
		}
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, cl.method, cl.url, body)
	if err != nil {
		return nil, fmt.Errorf("media: build %s: %w", cl.where(), err)
	}
	if cl.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}

	return req, nil
}

// where names cl in an error by method, host and path: the query of a
// signed download URL is a credential and stays out of logs.
func (cl call) where() string {
	u, err := url.Parse(cl.url)
	if err != nil {
		return cl.method
	}

	return cl.method + " " + u.Host + u.Path
}

// statusError classifies a non-2xx answer by its status.
func statusError(cl call, resp *http.Response) error {
	where := cl.where()
	switch code := resp.StatusCode; {
	case cl.body != nil && (code == http.StatusBadRequest || code == http.StatusUnprocessableEntity):
		return &port.InvalidError{Field: "prompt", Reason: errorMessage(resp.Body)}
	case code == http.StatusTooManyRequests || code >= 500:
		return fmt.Errorf("media: %s answered %d: %w", where, code, port.ErrUnavailable)
	default:
		return fmt.Errorf("media: %s answered %d", where, code)
	}
}

// errorMessage returns the message of a failed call's body, or declined
// when the body carries none.
func errorMessage(body io.Reader) string {
	var failure struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	data, err := io.ReadAll(io.LimitReader(body, maxErrorBody))
	if err != nil || json.Unmarshal(data, &failure) != nil || strings.TrimSpace(failure.Error.Message) == "" {
		return declined
	}

	return failure.Error.Message
}
