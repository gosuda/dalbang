package media_test

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/out/media"
	"gosuda.org/dalbang/internal/port"
)

const (
	startURL = "https://api.x.ai/v1/videos/generations"
	// The request ID holds a space and a slash, so the poll URL shows that
	// the adapter escapes it as one path segment.
	requestID = "req 1/a"
	pollURL   = "https://api.x.ai/v1/videos/req%201%2Fa"
	videoURL  = "https://vidgen.x.ai/xai-vidgen-bucket/xai-video-1.mp4"
)

// mp4Fixture is a hand-written stand-in for a rendered video: an ISO base
// media "ftyp" box naming the mp42 brand, then filler.
var mp4Fixture = []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom rendered frames")

// fakeVideoAPI answers like xAI's video endpoints: each poll takes the next
// answer of polls (the last one repeats), and the download serves
// mp4Fixture. It records when each poll came.
type fakeVideoAPI struct {
	t     *testing.T
	key   string
	polls []func(http.ResponseWriter)
	start time.Time
	at    []time.Duration
	// downloads counts the requests for videoURL.
	downloads int
}

func newVideoAPI(t *testing.T, polls ...func(http.ResponseWriter)) *fakeVideoAPI {
	t.Helper()

	return &fakeVideoAPI{t: t, key: rand.Text(), polls: polls, start: time.Now()}
}

func (f *fakeVideoAPI) serve(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	switch r.Method + " " + r.URL.String() {
	case http.MethodPost + " " + startURL:
		var req struct {
			Model  string `json:"model"`
			Prompt string `json:"prompt"`
		}
		if err := json.UnmarshalRead(r.Body, &req); err != nil || req.Model != "grok-imagine-video-1.5" || req.Prompt != "a wave breaking" {
			f.t.Errorf("start request = %+v, %v; want the model and the prompt", req, err)
		}
		f.checkKey(auth)
		fmt.Fprintf(w, `{"request_id":%q}`, requestID)
	case http.MethodGet + " " + pollURL:
		f.checkKey(auth)
		f.at = append(f.at, time.Since(f.start))
		f.polls[min(len(f.at), len(f.polls))-1](w)
	case http.MethodGet + " " + videoURL:
		if auth != "" {
			f.t.Errorf("the video download carries Authorization %q; the key goes to the API alone", auth)
		}
		f.downloads++
		w.Write(mp4Fixture)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeVideoAPI) checkKey(auth string) {
	if auth != "Bearer "+f.key {
		f.t.Errorf("Authorization = %q, want the key", auth)
	}
}

func (f *fakeVideoAPI) generate(t *testing.T) (port.GeneratedMedia, error) {
	t.Helper()
	m, _ := newMedia(t, serve(f.serve), media.XAIVideo(f.key, "grok-imagine-video-1.5"))

	return m.Generate(t.Context(), port.MediaRequest{Kind: port.MediaVideo, Prompt: "a wave breaking"})
}

func answer(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

var (
	pending = answer(http.StatusOK, `{"status":"pending","progress":40}`)
	done    = answer(http.StatusOK, fmt.Sprintf(`{"status":"done","video":{"url":%q,"duration":8,"respect_moderation":true},"progress":100}`, videoURL))
)

func TestXAIVideo_pollsWithDoublingWaitThenStoresVideo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		api := newVideoAPI(t,
			answer(http.StatusAccepted, `{"status":"pending","progress":0}`),
			answer(http.StatusServiceUnavailable, ""), // a poll that meets an overload is retried
			pending,
			pending,
			done,
		)
		m, repo := newMedia(t, serve(api.serve), media.XAIVideo(api.key, "grok-imagine-video-1.5"))

		out, err := m.Generate(t.Context(), port.MediaRequest{Kind: port.MediaVideo, Prompt: "a wave breaking"})
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		checkStored(t, repo, out, mp4Fixture)
		if out.MediaType != "video/mp4" {
			t.Errorf("MediaType = %q, want video/mp4", out.MediaType)
		}

		// Waits of 2, 4, 8, 10 and 10 seconds: doubling from 2s, at most 10s.
		want := []time.Duration{2 * time.Second, 6 * time.Second, 14 * time.Second, 24 * time.Second, 34 * time.Second}
		if !slices.Equal(api.at, want) {
			t.Errorf("polls at %v, want %v", api.at, want)
		}
	})
}

func TestXAIVideo_givesUpAfterTenMinutes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		api := newVideoAPI(t, pending)

		_, err := api.generate(t)
		wantCode(port.CodeUnavailable)(t, err)
		if took := time.Since(api.start); took != 10*time.Minute {
			t.Errorf("gave up after %v, want 10m", took)
		}
	})
}

func TestXAIVideo_endsWithCallerContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		api := newVideoAPI(t, pending)
		stop := errors.New("caller stopped")
		ctx, cancel := context.WithCancelCause(t.Context())
		time.AfterFunc(5*time.Second, func() { cancel(stop) })
		m, _ := newMedia(t, serve(api.serve), media.XAIVideo(api.key, "grok-imagine-video-1.5"))

		_, err := m.Generate(ctx, port.MediaRequest{Kind: port.MediaVideo, Prompt: "a wave breaking"})
		if !errors.Is(err, stop) {
			t.Fatalf("Generate error = %v, want the caller's cause", err)
		}
		if took := time.Since(api.start); took != 5*time.Second {
			t.Errorf("returned after %v, want 5s", took)
		}
	})
}

func TestXAIVideo_classifiesUnfinishedVideos(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		poll  func(http.ResponseWriter)
		check func(*testing.T, error)
	}{
		{
			name:  "prompt declined",
			poll:  answer(http.StatusOK, `{"status":"failed","error":{"code":"invalid_argument","message":"Prompt cannot be empty. Please provide a prompt."}}`),
			check: wantInvalid("Prompt cannot be empty. Please provide a prompt."),
		},
		{
			name:  "overloaded mid-render",
			poll:  answer(http.StatusOK, `{"status":"failed","error":{"code":"service_unavailable","message":"overloaded"}}`),
			check: wantCode(port.CodeUnavailable),
		},
		{
			name:  "internal failure",
			poll:  answer(http.StatusOK, `{"status":"failed","error":{"code":"internal_error","message":"boom"}}`),
			check: wantCode(port.CodeUnavailable),
		},
		{
			name:  "deployment lacks permission",
			poll:  answer(http.StatusOK, `{"status":"failed","error":{"code":"permission_denied","message":"no access"}}`),
			check: wantCode(port.CodeInternal),
		},
		{
			name:  "withheld by moderation",
			poll:  answer(http.StatusOK, `{"status":"done","video":{"url":"","duration":8,"respect_moderation":false}}`),
			check: wantInvalid("the provider's moderation withheld the video"),
		},
		{
			name:  "unknown status",
			poll:  answer(http.StatusOK, `{"status":"expired"}`),
			check: wantProtocol,
		},
		{
			name:  "plain HTTP video URL",
			poll:  answer(http.StatusOK, `{"status":"done","video":{"url":"http://vidgen.x.ai/v.mp4","duration":8,"respect_moderation":true}}`),
			check: wantProtocol,
		},
		{
			name:  "poll answer over its bound",
			poll:  answer(http.StatusOK, `{"status":"pending"}`+strings.Repeat(" ", 1<<20)),
			check: wantProtocol,
		},
		{
			name:  "poll answered 400",
			poll:  answer(http.StatusBadRequest, `{"error":{"message":"unknown request id"}}`),
			check: wantCode(port.CodeInternal),
		},
		{
			name:  "poll refused",
			poll:  answer(http.StatusUnauthorized, ""),
			check: wantCode(port.CodeInternal),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				api := newVideoAPI(t, tt.poll)

				_, err := api.generate(t)
				tt.check(t, err)
				if len(api.at) != 1 || api.downloads != 0 {
					t.Errorf("%d polls and %d downloads, want one poll and no download", len(api.at), api.downloads)
				}
			})
		})
	}
}

func TestXAIVideo_rejectsBadStartAndDownload(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		serve func(api *fakeVideoAPI) http.HandlerFunc
		check func(*testing.T, error)
	}{
		{
			name: "start declined",
			serve: func(*fakeVideoAPI) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					answer(http.StatusBadRequest, `{"error":{"message":"prompt too long"}}`)(w)
				}
			},
			check: wantInvalid("prompt too long"),
		},
		{
			name: "start without request_id",
			serve: func(*fakeVideoAPI) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { answer(http.StatusOK, `{}`)(w) }
			},
			check: wantProtocol,
		},
		{
			name: "download is not MP4",
			serve: func(api *fakeVideoAPI) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.URL.String() == videoURL {
						fmt.Fprint(w, "<html>expired</html>")

						return
					}
					api.serve(w, r)
				}
			},
			check: wantProtocol,
		},
		{
			name: "download answered 400",
			serve: func(api *fakeVideoAPI) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.URL.String() == videoURL {
						w.WriteHeader(http.StatusBadRequest)

						return
					}
					api.serve(w, r)
				}
			},
			check: wantCode(port.CodeInternal),
		},
		{
			name: "download refused",
			serve: func(api *fakeVideoAPI) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.URL.String() == videoURL {
						w.WriteHeader(http.StatusForbidden)

						return
					}
					api.serve(w, r)
				}
			},
			check: wantCode(port.CodeInternal),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				api := newVideoAPI(t, done)
				m, _ := newMedia(t, serve(tt.serve(api)), media.XAIVideo(api.key, "grok-imagine-video-1.5"))

				_, err := m.Generate(t.Context(), port.MediaRequest{Kind: port.MediaVideo, Prompt: "a wave breaking"})
				tt.check(t, err)
			})
		})
	}
}

func wantProtocol(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, media.ErrProtocol) {
		t.Fatalf("error = %v, want ErrProtocol", err)
	}
}
