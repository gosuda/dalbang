package port

import (
	"context"
	"errors"
)

// MediaKind is what Media makes.
type MediaKind string

const (
	MediaImage MediaKind = "image"
	MediaVideo MediaKind = "video"
)

// Media generates images and videos from a prompt with the models the
// deployment configures for each kind, such as xAI Imagine for images and
// video or OpenAI's image models, implemented by internal/out adapters. It
// hides each provider's request shape and its polling for a video that is
// still rendering. A generation acts on the world outside the computer and
// costs money, so the tools that call it are EffectExternal.
type Media interface {
	// Offers reports whether the deployment configured a model for kind;
	// the agent loop offers a media tool only for a kind it offers.
	Offers(kind MediaKind) bool

	// Generate makes one image or video for req and stores it in the blob
	// store the adapter is built with. It returns once the result is
	// stored, waiting for a video as long as ctx allows; when ctx ends
	// first, it fails with its cause. A kind it does not offer fails with
	// ErrNotFound. A prompt the provider declines fails with an
	// *InvalidError for the field prompt whose Reason is the provider's, so
	// the model can write another. A provider that cannot be reached, is
	// overloaded or limits the rate fails with an error wrapping
	// ErrUnavailable.
	Generate(ctx context.Context, req MediaRequest) (GeneratedMedia, error)
}

// MediaRequest asks for one image or video.
type MediaRequest struct {
	Kind   MediaKind
	Prompt string
}

// A prompt is written by the model, so it gets the room of a chat message;
// a provider with a shorter limit declines a longer one through Generate.
const maxPromptRunes = maxChatRunes

// Validate rejects an unknown kind and a prompt that is empty or not text.
func (r MediaRequest) Validate() error {
	var kind error
	if r.Kind != MediaImage && r.Kind != MediaVideo {
		kind = &InvalidError{Field: "kind", Reason: "must be image or video"}
	}

	return errors.Join(kind, required("prompt", r.Prompt), checkText("prompt", r.Prompt, maxPromptRunes))
}

// GeneratedMedia is a generated image or video in the blob store.
type GeneratedMedia struct {
	Blob BlobRef
	// MediaType is the type of the bytes, such as image/png, image/jpeg or
	// video/mp4, for a client to show them by. ImagePart holds PNG only, so
	// an image of another type reaches a model only once it is converted.
	MediaType string
}
