package port

import (
	"context"
	"fmt"
	"iter"
	"strings"
)

// Provider names a model API. What one provider makes, such as encrypted
// reasoning, means nothing to the others.
type Provider string

// The providers dalbang talks to.
const (
	ProviderXAI       Provider = "xai"
	ProviderOpenAI    Provider = "openai"
	ProviderAnthropic Provider = "anthropic"
)

func (p Provider) known() bool {
	switch p {
	case ProviderXAI, ProviderOpenAI, ProviderAnthropic:
		return true
	default:
		return false
	}
}

// ModelRef names one model of one provider, such as claude-opus-5-5 of
// anthropic. The deployment chooses the models it offers.
type ModelRef struct {
	Provider Provider `json:"provider"`
	ID       string   `json:"id"`
}

// Provider model IDs are short slugs, so the cap only keeps a pasted
// paragraph out of every request.
const maxModelIDBytes = 128

// Validate rejects an unknown provider and an ID that is empty, longer than
// maxModelIDBytes, or holds anything but printable ASCII without spaces.
func (m ModelRef) Validate() error {
	notSlug := func(r rune) bool { return r <= ' ' || r > '~' }

	switch {
	case !m.Provider.known():
		return &InvalidError{Field: "model", Reason: "must name the provider xai, openai or anthropic"}
	case m.ID == "" || len(m.ID) > maxModelIDBytes || strings.ContainsFunc(m.ID, notSlug):
		return &InvalidError{
			Field:  "model",
			Reason: fmt.Sprintf("must have an ID of 1 to %d printable ASCII characters without spaces", maxModelIDBytes),
		}
	default:
		return nil
	}
}

// Model answers requests with the models of the deployment's providers,
// implemented by internal/out/responses for xAI and OpenAI and by
// internal/out/anthropic. It hides each provider's wire format, its
// continuations and its built-in computer tool.
type Model interface {
	// Offered returns the models the deployment offers: its default model
	// first, then the others in the order its configuration lists them.
	Offered() []ModelRef

	// Capabilities returns what model can do. A model the deployment does
	// not offer fails with ErrNotFound.
	Capabilities(model ModelRef) (ModelCapabilities, error)

	// Generate returns a sequence that, ranged over once, sends req and
	// yields the answer as it arrives. Breaking out of the loop cancels the
	// request.
	//
	// The finished parts, TextPart, Continuation and ToolCallPart, come in
	// the order the model wrote them and make up the assistant message the
	// transcript keeps. TextDelta events show the text of a TextPart while
	// it is written, before the TextPart itself. Each TokenUsage counts the
	// answer so far, so the last one is its total. An answer that arrives
	// whole ends with one StopReason, after everything else. The agent loop
	// runs no tool call before the StopReason. An answer that ended with
	// StopMaxTokens or StopRefusal is kept, but each of its tool calls is
	// answered with a Failed result and never runs, since a call cut short
	// can still parse. Parts yielded before a failure belong to no answer and
	// are not kept. Providers read a transcript that ends with an assistant
	// message as a prefill, which some refuse, so the agent loop follows a cut
	// answer that made no call with a user message; resuming an answer that
	// ended with StopPaused is the one prefill it sends on purpose.
	//
	// A provider item that no part can hold fails the stream rather than
	// being skipped, since the transcript would then be out of step with
	// what the provider made. A failure is the last value yielded: the cause
	// of ctx when ctx ends; an error wrapping ErrUnavailable when the
	// provider cannot be reached, is overloaded or limits the rate, so a
	// later try may succeed; and an internal error otherwise.
	//
	// Each Continuation goes only to the model it ReplaysTo. A Continuation
	// part made by another model is left out of the request, and a TextPart
	// or ToolCallPart whose Native another model made is sent from its other
	// fields. The adapter reads the bytes of each ImagePart from the blob
	// store it is built with.
	Generate(ctx context.Context, req ModelRequest) iter.Seq2[ModelEvent, error]
}

// ModelRequest is one request to a model. It carries the whole transcript
// each time, so no provider holds conversation state for dalbang.
type ModelRequest struct {
	Model ModelRef
	// Instructions are the system instructions.
	Instructions string
	Transcript   []Message
	// Tools are the tools the model may call, among them the computer tool
	// when the model is offered it as a function.
	Tools []ToolSpec
	// Computer offers the model's built-in computer tool, which needs a
	// ModelCapabilities.Computer other than ComputerFunctions; Tools then
	// holds no tool named ComputerToolName. Each call of the built-in tool
	// comes out as a ToolCallPart named ComputerToolName, its arguments
	// translated into the computer tool's own, with the provider's call as
	// its Native. The Native also tells the adapter to send the call's
	// result back as the built-in tool's output.
	Computer bool
	// MaxOutputTokens caps the answer, reasoning included.
	MaxOutputTokens int64
	// Search lets the model run its provider's own searches while it
	// answers, and needs sources the model's ModelCapabilities.Search
	// covers; the adapter fails a request asking for more with an internal
	// error. The provider runs them, so no ToolCallPart comes out for them:
	// what the model cites comes back as the Citations of its TextPart, and
	// what replay needs as Continuation. What a search reads is outside
	// content (Invariant 5), so the agent loop taints every turn whose
	// request set Search, whether or not a search ran.
	Search SearchSources
}

// SearchSources are the searches a provider runs itself, by provider-native
// tools such as xAI's web and X searches.
type SearchSources struct {
	// Web searches the web and reads the pages it finds.
	Web bool
	// X searches posts on X; only xAI offers it.
	X bool
}

// Within reports whether every source s asks for is one of c's, as a
// request's Search must be within its model's capabilities.
func (s SearchSources) Within(c SearchSources) bool {
	return (!s.Web || c.Web) && (!s.X || c.X)
}

// ModelEvent is one event of a model's answer: a TextDelta; a finished part
// of the answer, which is a TextPart, a Continuation or a ToolCallPart; a
// TokenUsage; or the StopReason that ends the answer.
type ModelEvent interface{ modelEvent() }

// TextDelta is the next piece of the text the model is writing, shown as it
// arrives. The TextPart that follows holds the whole text.
type TextDelta struct {
	Text string
}

// StopReason says why an answer ended.
type StopReason string

const (
	// StopEndTurn: the model has finished and waits for the user.
	StopEndTurn StopReason = "end_turn"
	// StopToolUse: the answer holds tool calls and waits for their results.
	StopToolUse StopReason = "tool_use"
	// StopMaxTokens: the output cap or the context window cut the answer
	// short.
	StopMaxTokens StopReason = "max_tokens"
	// StopRefusal: the provider's safety checks declined the request.
	StopRefusal StopReason = "refusal"
	// StopPaused: the provider paused the loop of its own server-side tools,
	// such as web search. Sending the transcript again, with the answer
	// appended, resumes it.
	StopPaused StopReason = "paused"
)

// ModelCapabilities is what one model can do, as far as the agent loop
// plans around it.
type ModelCapabilities struct {
	// ImageInput is whether the model reads images. A model that does not
	// cannot use the computer, whatever Computer says.
	ImageInput bool
	Computer   ComputerUse
	// Screenshot bounds the images the model reads; a larger screenshot is
	// scaled down to fit before it is stored.
	Screenshot ScreenshotLimit
	// Search is the provider-native searches the model can run.
	Search SearchSources
}

// ModelOffer is a model the deployment offers, as a client is shown it to
// choose a bot's model: what it can do, without the limits only the agent
// loop plans around.
type ModelOffer struct {
	Model      ModelRef
	ImageInput bool
	// Computer is whether the model can use the computer, which takes
	// ImageInput as well.
	Computer bool
	Search   SearchSources
}

// ComputerUse is how a model is offered the computer tool.
type ComputerUse string

const (
	// ComputerToolset: the provider's computer toolset, one member tool per
	// action, as Anthropic's computer_toolset_20260801. A result goes back
	// with its text and images, marked as an error when it failed.
	ComputerToolset ComputerUse = "toolset"
	// ComputerActions: one built-in computer tool whose calls carry a list
	// of actions, as OpenAI's computer tool, whose output is one screenshot
	// and nothing else. A result's text, such as why the call failed, goes
	// to the model after the outputs. The agent loop adds the screen to a
	// result that holds no image, as for a call that failed, was cut short
	// or was stopped, when the computer is Ready. Any result still without an
	// image, as when the computer is not Ready or the server stopped, is
	// answered with a blank image, since the output must hold one, and its
	// text says why.
	ComputerActions ComputerUse = "actions"
	// ComputerFunctions: no built-in tool, so the computer tool is offered
	// as a function named ComputerToolName, as for xAI.
	ComputerFunctions ComputerUse = "functions"
)

// ScreenshotLimit is the largest image a model reads: at most LongEdge
// pixels on its longer side and at most Pixels pixels in all.
type ScreenshotLimit struct {
	LongEdge int
	Pixels   int
}

func (TextDelta) modelEvent()    {}
func (TextPart) modelEvent()     {}
func (Continuation) modelEvent() {}
func (ToolCallPart) modelEvent() {}
func (TokenUsage) modelEvent()   {}
func (StopReason) modelEvent()   {}
