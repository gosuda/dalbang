package media

import (
	"context"
	"fmt"
	"net/http"

	"gosuda.org/dalbang/internal/port"
)

// maxImageAnswer bounds an image generation answer: one image, base64
// encoded, of a few megabytes at the largest resolution either provider
// offers.
const maxImageAnswer = 64 << 20

// XAIImage is an xAI Imagine image model, such as grok-imagine-image-2.0,
// called with key.
func XAIImage(key, model string) Model {
	return Model{kind: port.MediaImage, key: key, name: model, generate: func(ctx context.Context, c caller, prompt string) ([]byte, error) {
		req := struct {
			Model          string `json:"model"`
			Prompt         string `json:"prompt"`
			ResponseFormat string `json:"response_format"`
		}{Model: model, Prompt: prompt, ResponseFormat: "b64_json"}

		return generateImage(ctx, c, "https://api.x.ai/v1/images/generations", req)
	}}
}

// OpenAIImage is an OpenAI GPT image model, such as gpt-image-2, called with
// key. GPT image models always answer base64; the legacy DALL-E models,
// which answer with a URL by default, are not supported.
func OpenAIImage(key, model string) Model {
	return Model{kind: port.MediaImage, key: key, name: model, generate: func(ctx context.Context, c caller, prompt string) ([]byte, error) {
		req := struct {
			Model  string `json:"model"`
			Prompt string `json:"prompt"`
		}{Model: model, Prompt: prompt}

		return generateImage(ctx, c, "https://api.openai.com/v1/images/generations", req)
	}}
}

// generateImage posts req to url and returns the one image of the answer.
// Both providers answer in the shape of OpenAI's ImagesResponse.
func generateImage(ctx context.Context, c caller, url string, req any) ([]byte, error) {
	var answer struct {
		Data []struct {
			Image []byte `json:"b64_json"`
		} `json:"data"`
	}
	if err := c.json(ctx, call{method: http.MethodPost, url: url, body: req, limit: maxImageAnswer}, &answer); err != nil {
		return nil, err
	}
	if len(answer.Data) != 1 || len(answer.Data[0].Image) == 0 {
		return nil, fmt.Errorf("%w: asked for one base64 image, got %d entries", ErrProtocol, len(answer.Data))
	}

	return answer.Data[0].Image, nil
}
