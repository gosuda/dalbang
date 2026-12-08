package media

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	// videoTimeout bounds one video from its request to its download. xAI's
	// SDKs wait 10 minutes by default, as rendering takes up to several.
	videoTimeout = 10 * time.Minute
	// The first poll waits firstPoll, and each later one twice the wait
	// before it, up to maxPoll; xAI's examples poll every 5 seconds.
	firstPoll = 2 * time.Second
	maxPoll   = 10 * time.Second
	// maxPollAnswer bounds a poll answer, which carries no media.
	maxPollAnswer = 1 << 20
	// maxVideo bounds a downloaded video: at most 15 seconds at 1080p.
	maxVideo = 256 << 20
)

// errVideoTimeout ends a video that takes longer than videoTimeout. The
// provider is overloaded, so a later try may succeed.
var errVideoTimeout = fmt.Errorf("media: video not ready after %v: %w", videoTimeout, port.ErrUnavailable)

// pollAnswer is an answer of GET /v1/videos/{request_id}.
type pollAnswer struct {
	Status string `json:"status"`
	Video  struct {
		URL               string `json:"url"`
		RespectModeration bool   `json:"respect_moderation"`
	} `json:"video"`
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// XAIVideo is an xAI Imagine video model, such as grok-imagine-video-1.5,
// called with key. A video renders in the background: Generate starts it,
// polls until it is done, and downloads it.
func XAIVideo(key, model string) Model {
	return Model{kind: port.MediaVideo, key: key, name: model, generate: func(ctx context.Context, c caller, prompt string) ([]byte, error) {
		ctx, cancel := context.WithTimeoutCause(ctx, videoTimeout, errVideoTimeout)
		defer cancel()

		req := struct {
			Model  string `json:"model"`
			Prompt string `json:"prompt"`
		}{Model: model, Prompt: prompt}
		var started struct {
			RequestID string `json:"request_id"`
		}
		start := call{method: http.MethodPost, url: "https://api.x.ai/v1/videos/generations", body: req, limit: maxPollAnswer}
		if err := c.json(ctx, start, &started); err != nil {
			return nil, err
		}
		if started.RequestID == "" {
			return nil, fmt.Errorf("%w: video generation answered no request_id", ErrProtocol)
		}

		videoURL, err := awaitVideo(ctx, c, "https://api.x.ai/v1/videos/"+url.PathEscape(started.RequestID))
		if err != nil {
			return nil, err
		}

		return download(ctx, c.transport, videoURL)
	}}
}

// awaitVideo polls pollURL with a doubling wait until the video has
// finished, and returns its URL. A poll that fails with port.ErrUnavailable
// is retried at the next wait, since the video renders on whatever the poll
// meets.
func awaitVideo(ctx context.Context, c caller, pollURL string) (string, error) {
	poll := call{method: http.MethodGet, url: pollURL, limit: maxPollAnswer}
	for wait := firstPoll; ; wait = min(2*wait, maxPoll) {
		if err := sleep(ctx, wait); err != nil {
			return "", err
		}
		var answer pollAnswer
		err := c.json(ctx, poll, &answer)
		switch {
		case errors.Is(err, port.ErrUnavailable):
			continue
		case err != nil:
			return "", err
		case answer.Status != "pending":
			return answer.video()
		}
	}
}

// sleep waits for d, or fails with ctx's cause when ctx ends first.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-timer.C:
		return nil
	}
}

// video returns the URL of a finished video, or why it has none.
func (a pollAnswer) video() (string, error) {
	switch a.Status {
	case "done":
		if !a.Video.RespectModeration || a.Video.URL == "" {
			return "", &port.InvalidError{Field: "prompt", Reason: "the provider's moderation withheld the video"}
		}

		return a.Video.URL, nil
	case "failed":
		return "", videoFailure(a.Error.Code, a.Error.Message)
	default:
		return "", fmt.Errorf("%w: unknown video status %q", ErrProtocol, a.Status)
	}
}

// videoFailure classifies the error of a failed video by its code.
func videoFailure(code, message string) error {
	switch code {
	case "invalid_argument":
		if message == "" {
			message = declined
		}

		return &port.InvalidError{Field: "prompt", Reason: message}
	case "service_unavailable", "internal_error":
		return fmt.Errorf("media: video failed with %s: %w", code, port.ErrUnavailable)
	default:
		return fmt.Errorf("media: video failed with %s: %s", code, message)
	}
}

// download fetches a finished video. The URL is the provider's temporary
// file, so the request carries no key, and only HTTPS is fetched.
func download(ctx context.Context, transport http.RoundTripper, videoURL string) ([]byte, error) {
	u, err := url.Parse(videoURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%w: video URL %q is not an HTTPS URL", ErrProtocol, videoURL)
	}

	return caller{transport: transport}.send(ctx, call{method: http.MethodGet, url: u.String(), limit: maxVideo})
}
