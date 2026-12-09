package media_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/out/media"
	"gosuda.org/dalbang/internal/port"
)

// transport stands in for the network. serve hands every request the
// adapter makes to a handler in the test, whatever its host, so a test sees
// the exact URL the adapter built and no request leaves the process.
type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func serve(h http.HandlerFunc) transport {
	return func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		rec := httptest.NewRecorder()
		h(rec, r)

		return rec.Result(), nil
	}
}

// unreachable fails the test on any request: the call must not reach a
// provider.
func unreachable(t *testing.T) transport {
	t.Helper()

	return func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL)

		return nil, errors.New("unreachable")
	}
}

func newMedia(t *testing.T, rt http.RoundTripper, models ...media.Model) (*media.Media, *memrepo.Repo) {
	t.Helper()
	repo := memrepo.New()
	m, err := media.New(rt, repo, models...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return m, repo
}

// Hand-written fixtures: tiny real images encoded here, standing in for
// what a provider renders.
func encodeFixture(t *testing.T, encode func(*bytes.Buffer, image.Image) error) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := encode(&buf, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

func pngFixture(t *testing.T) []byte {
	t.Helper()

	return encodeFixture(t, func(b *bytes.Buffer, img image.Image) error { return png.Encode(b, img) })
}

func jpegFixture(t *testing.T) []byte {
	t.Helper()

	return encodeFixture(t, func(b *bytes.Buffer, img image.Image) error { return jpeg.Encode(b, img, nil) })
}

func imageAnswer(data []byte) string {
	return fmt.Sprintf(`{"data":[{"b64_json":%q,"mime_type":"image/png"}]}`, base64.StdEncoding.EncodeToString(data))
}

func checkStored(t *testing.T, repo *memrepo.Repo, got port.GeneratedMedia, want []byte) {
	t.Helper()
	if got.Blob != port.BlobRefOf(want) {
		t.Fatalf("Generate = %+v, want blob %s", got, port.BlobRefOf(want))
	}
	stored, err := repo.Blob(t.Context(), got.Blob)
	if err != nil || !bytes.Equal(stored, want) {
		t.Fatalf("stored blob = %d bytes, %v; want the generated %d bytes", len(stored), err, len(want))
	}
}

// imageRequest is what an image generation call carries; ResponseFormat is
// nil when the field is absent.
type imageRequest struct {
	Model          string  `json:"model"`
	Prompt         string  `json:"prompt"`
	ResponseFormat *string `json:"response_format"`
}

func TestGenerate_imageStoresProviderBytes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		model      func(key string) media.Model
		url        string
		wantFormat string // response_format sent, "" when absent
		image      []byte
		mediaType  string
	}{
		{
			name:       "xAI asks for base64",
			model:      func(key string) media.Model { return media.XAIImage(key, "grok-imagine-image-2.0") },
			url:        "https://api.x.ai/v1/images/generations",
			wantFormat: "b64_json",
			image:      jpegFixture(t),
			mediaType:  "image/jpeg", // the answer claims PNG; the bytes decide
		},
		{
			name:      "OpenAI GPT image models answer base64 unasked",
			model:     func(key string) media.Model { return media.OpenAIImage(key, "gpt-image-2") },
			url:       "https://api.openai.com/v1/images/generations",
			image:     pngFixture(t),
			mediaType: "image/png",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			key := rand.Text()
			model := tt.model(key)
			var got imageRequest
			m, repo := newMedia(t, serve(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.String() != tt.url {
					t.Errorf("request %s %s, want POST %s", r.Method, r.URL, tt.url)
				}
				if r.Header.Get("Authorization") != "Bearer "+key {
					t.Errorf("Authorization = %q, want the key", r.Header.Get("Authorization"))
				}
				if err := json.UnmarshalRead(r.Body, &got); err != nil {
					t.Errorf("request body: %v", err)
				}
				fmt.Fprint(w, imageAnswer(tt.image))
			}), model)

			out, err := m.Generate(t.Context(), port.MediaRequest{Kind: port.MediaImage, Prompt: "a lighthouse at dusk"})
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			checkStored(t, repo, out, tt.image)
			if out.MediaType != tt.mediaType {
				t.Errorf("MediaType = %q, want %q", out.MediaType, tt.mediaType)
			}
			if got.Prompt != "a lighthouse at dusk" || got.Model == "" {
				t.Errorf("request = %+v, want the prompt and the configured model", got)
			}
			if format := deref(got.ResponseFormat); format != tt.wantFormat {
				t.Errorf("response_format = %q, want %q", format, tt.wantFormat)
			}
		})
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}

func TestGenerate_classifiesFailedCalls(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
		body   string
		check  func(t *testing.T, err error)
	}{
		{"declined with a message", http.StatusBadRequest, `{"error":{"message":"Your prompt was rejected by the safety system."}}`, wantInvalid("Your prompt was rejected by the safety system.")},
		{"declined without a message", http.StatusUnprocessableEntity, `not json`, wantInvalid("the provider declined this prompt")},
		{"rate limited", http.StatusTooManyRequests, "", wantCode(port.CodeUnavailable)},
		{"server failure", http.StatusInternalServerError, "", wantCode(port.CodeUnavailable)},
		{"overloaded", http.StatusServiceUnavailable, "", wantCode(port.CodeUnavailable)},
		{"xAI overloaded", 529, "", wantCode(port.CodeUnavailable)},
		{"bad key", http.StatusUnauthorized, `{"error":{"message":"Incorrect API key"}}`, wantCode(port.CodeInternal)},
		{"forbidden", http.StatusForbidden, "", wantCode(port.CodeInternal)},
		{"unknown model", http.StatusNotFound, "", wantCode(port.CodeInternal)},
	}
	for _, tt := range tests {
		for _, model := range []func(string) media.Model{
			func(key string) media.Model { return media.XAIImage(key, "grok-imagine-image-2.0") },
			func(key string) media.Model { return media.OpenAIImage(key, "gpt-image-2") },
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				key := rand.Text()
				m, _ := newMedia(t, serve(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tt.status)
					fmt.Fprint(w, tt.body)
				}), model(key))

				_, err := m.Generate(t.Context(), port.MediaRequest{Kind: port.MediaImage, Prompt: "a lighthouse"})
				tt.check(t, err)
				if err != nil && strings.Contains(err.Error(), key) {
					t.Errorf("error %q carries the API key", err)
				}
			})
		}
	}
}

func TestGenerate_unreachableProviderIsUnavailable(t *testing.T) {
	t.Parallel()
	m, _ := newMedia(t, transport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	}), media.XAIImage(rand.Text(), "grok-imagine-image-2.0"))

	_, err := m.Generate(t.Context(), port.MediaRequest{Kind: port.MediaImage, Prompt: "a lighthouse"})
	wantCode(port.CodeUnavailable)(t, err)
}

func TestGenerate_rejectsMalformedImageAnswers(t *testing.T) {
	t.Parallel()
	one := base64.StdEncoding.EncodeToString(pngFixture(t))

	for name, body := range map[string]string{
		"not JSON":          `<html>`,
		"no image":          `{"data":[]}`,
		"two images":        fmt.Sprintf(`{"data":[{"b64_json":%q},{"b64_json":%q}]}`, one, one),
		"a URL, not base64": `{"data":[{"url":"https://example.com/a.png"}]}`,
		"broken base64":     `{"data":[{"b64_json":"!!!"}]}`,
		"text, not image":   imageAnswer([]byte("just some text, no picture")),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, _ := newMedia(t, serve(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, body)
			}), media.OpenAIImage(rand.Text(), "gpt-image-2"))

			_, err := m.Generate(t.Context(), port.MediaRequest{Kind: port.MediaImage, Prompt: "a lighthouse"})
			if !errors.Is(err, media.ErrProtocol) {
				t.Fatalf("Generate error = %v, want ErrProtocol", err)
			}
		})
	}
}

func TestGenerate_refusesBeforeCallingProvider(t *testing.T) {
	t.Parallel()
	m, _ := newMedia(t, unreachable(t), media.XAIImage(rand.Text(), "grok-imagine-image-2.0"))

	_, err := m.Generate(t.Context(), port.MediaRequest{Kind: port.MediaVideo, Prompt: "a wave"})
	if !errors.Is(err, port.ErrNotFound) {
		t.Errorf("unconfigured kind: error = %v, want ErrNotFound", err)
	}
	_, err = m.Generate(t.Context(), port.MediaRequest{Kind: port.MediaImage})
	if invalid, ok := errors.AsType[*port.InvalidError](err); !ok || invalid.Field != "prompt" {
		t.Errorf("empty prompt: error = %v, want an InvalidError for prompt", err)
	}
}

func TestNew_offersEachConfiguredKindOnce(t *testing.T) {
	t.Parallel()
	key := rand.Text()
	m, _ := newMedia(t, unreachable(t), media.OpenAIImage(key, "gpt-image-2"))
	if !m.Offers(port.MediaImage) || m.Offers(port.MediaVideo) {
		t.Errorf("Offers(image, video) = %v, %v; want true, false", m.Offers(port.MediaImage), m.Offers(port.MediaVideo))
	}

	for name, models := range map[string][]media.Model{
		"two image models": {media.OpenAIImage(key, "gpt-image-2"), media.XAIImage(key, "grok-imagine-image-2.0")},
		"no key":           {media.XAIVideo("", "grok-imagine-video-1.5")},
		"no model name":    {media.XAIImage(key, "")},
	} {
		if _, err := media.New(unreachable(t), memrepo.New(), models...); err == nil {
			t.Errorf("New with %s succeeded, want an error", name)
		}
	}
}

func wantInvalid(reason string) func(*testing.T, error) {
	return func(t *testing.T, err error) {
		t.Helper()
		invalid, ok := errors.AsType[*port.InvalidError](err)
		if !ok || invalid.Field != "prompt" || invalid.Reason != reason {
			t.Fatalf("error = %v, want an InvalidError for prompt with reason %q", err, reason)
		}
	}
}

func wantCode(code port.Code) func(*testing.T, error) {
	return func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("error = nil, want code %s", code)
		}
		if got, _ := port.Classify(err); got != code {
			t.Fatalf("error %v has code %s, want %s", err, got, code)
		}
	}
}

// Generate ends with the caller's context, whatever the call is waiting on.
func TestGenerate_endsWithCallerContext(t *testing.T) {
	t.Parallel()
	stop := errors.New("caller stopped")
	ctx, cancel := context.WithCancelCause(t.Context())
	m, _ := newMedia(t, transport(func(r *http.Request) (*http.Response, error) {
		cancel(stop)

		return nil, r.Context().Err()
	}), media.XAIImage(rand.Text(), "grok-imagine-image-2.0"))

	_, err := m.Generate(ctx, port.MediaRequest{Kind: port.MediaImage, Prompt: "a lighthouse"})
	if !errors.Is(err, stop) {
		t.Fatalf("Generate error = %v, want the caller's cause", err)
	}
}
