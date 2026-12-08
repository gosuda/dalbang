package responses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	sdk "github.com/openai/openai-go/v4/responses"

	"gosuda.org/dalbang/internal/port"
)

// progressEvents report work whose result also comes in the response that
// ends the stream, so they carry nothing an answer needs.
var progressEvents = map[string]bool{
	"response.created":                       true,
	"response.queued":                        true,
	"response.in_progress":                   true,
	"response.output_item.added":             true,
	"response.output_item.done":              true,
	"response.content_part.added":            true,
	"response.content_part.done":             true,
	"response.output_text.done":              true,
	"response.output_text.annotation.added":  true,
	"response.refusal.done":                  true,
	"response.function_call_arguments.delta": true,
	"response.function_call_arguments.done":  true,
	"response.reasoning_summary_part.added":  true,
	"response.reasoning_summary_part.done":   true,
	"response.reasoning_summary_text.delta":  true,
	"response.reasoning_summary_text.done":   true,
	"response.reasoning_text.delta":          true,
	"response.reasoning_text.done":           true,
	"response.web_search_call.in_progress":   true,
	"response.web_search_call.searching":     true,
	"response.web_search_call.completed":     true,
	"response.custom_tool_call_input.delta":  true,
	"response.custom_tool_call_input.done":   true,
}

// errProtocol marks a stream that broke the Responses API's rules or held
// what no part can carry.
var errProtocol = errors.New("responses: protocol violation")

// answer reads one stream into model events.
type answer struct {
	model    port.ModelRef
	provider port.Provider
	// computer is whether the request offered the built-in computer tool.
	computer bool
}

// next turns one stream event into model events, and reports done once the
// event ended the answer. The parts come from the response that ends the
// stream, which holds every output item whole and in order.
func (a answer) next(ev sdk.ResponseStreamEventUnion) (events []port.ModelEvent, done bool, err error) {
	switch ev.Type {
	case "response.output_text.delta", "response.refusal.delta":
		return []port.ModelEvent{port.TextDelta{Text: ev.Delta}}, false, nil
	case "response.completed", "response.incomplete":
		events, err := a.finish(ev.Type == "response.incomplete", ev.Response)
		return events, true, err
	case "response.failed":
		return nil, true, codeFailure(a.provider, string(ev.Response.Error.Code), ev.Response.Error.Message)
	case "error":
		return nil, true, codeFailure(a.provider, ev.Code, ev.Message)
	default:
		if progressEvents[ev.Type] {
			return nil, false, nil
		}

		return nil, true, fmt.Errorf("%w: unknown event %q", errProtocol, ev.Type)
	}
}

func (a answer) finish(incomplete bool, resp sdk.Response) ([]port.ModelEvent, error) {
	events := make([]port.ModelEvent, 0, len(resp.Output)+2)

	var calls, refused bool

	cut := incomplete && resp.IncompleteDetails.Reason == maxOutputTokens

	for i, item := range resp.Output {
		part, refusal, err := a.part(item, cut)
		if err != nil {
			return nil, fmt.Errorf("output item %d: %w", i, err)
		}

		_, call := part.(port.ToolCallPart)
		calls = calls || call
		refused = refused || refusal

		events = append(events, part)
	}

	stop, err := stopReason(incomplete, resp.IncompleteDetails.Reason, calls, refused)
	if err != nil {
		return nil, err
	}

	usage := port.TokenUsage{
		Input:       resp.Usage.InputTokens,
		CachedInput: resp.Usage.InputTokensDetails.CachedTokens,
		Output:      resp.Usage.OutputTokens,
	}

	return append(events, usage, stop), nil
}

// maxOutputTokens is the reason of a response the output cap cut short.
const maxOutputTokens = "max_output_tokens"

func stopReason(incomplete bool, reason string, calls, refused bool) (port.StopReason, error) {
	switch {
	case incomplete && reason == maxOutputTokens:
		return port.StopMaxTokens, nil
	case incomplete && reason == "content_filter":
		return port.StopRefusal, nil
	case incomplete:
		return "", fmt.Errorf("%w: an answer cut short for the reason %q", errProtocol, reason)
	case refused:
		return port.StopRefusal, nil
	case calls:
		return port.StopToolUse, nil
	default:
		return port.StopEndTurn, nil
	}
}

// The parts of a message item this adapter reads; the item itself goes
// back whole as the Native of its TextPart.
type (
	messageItem struct {
		Role    string           `json:"role"`
		Content []messageContent `json:"content"`
	}

	messageContent struct {
		Type        string       `json:"type"`
		Text        string       `json:"text"`
		Refusal     string       `json:"refusal"`
		Annotations []annotation `json:"annotations"`
	}

	annotation struct {
		Type  string `json:"type"`
		URL   string `json:"url"`
		Title string `json:"title"`
	}

	functionCallItem struct {
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
)

// part turns one output item into the part that keeps it, and reports
// whether it is the model's refusal. cut is whether the output cap cut the
// response short.
func (a answer) part(item sdk.ResponseOutputItemUnion, cut bool) (port.ModelEvent, bool, error) {
	raw := []byte(item.RawJSON())
	native := port.Continuation{Producer: a.model, Data: raw}

	switch item.Type {
	case "message":
		return a.message(raw, native)
	case "reasoning", "web_search_call":
		return native, false, nil
	case "custom_tool_call":
		// xAI reports its X search as a custom tool call; this adapter
		// offers no custom tools of its own.
		if a.provider != port.ProviderXAI {
			return nil, false, fmt.Errorf("%w: a custom tool call, but no custom tool was offered", errProtocol)
		}

		return native, false, nil
	case "function_call":
		call, err := functionCallOf(raw, native, cut)

		return call, false, err
	case "computer_call":
		if !a.computer {
			return nil, false, fmt.Errorf("%w: a computer call, but the computer tool was not offered", errProtocol)
		}

		call, err := computerCallOf(raw)

		return port.ToolCallPart{Call: call, Native: native}, false, err
	default:
		return nil, false, fmt.Errorf("%w: an output item of type %q", errProtocol, item.Type)
	}
}

// functionCallOf reads a function call item. The output cap can cut a call
// in its arguments; such a call keeps empty arguments and leaves out its
// item, which is not valid to send back, since the agent loop answers it
// as not run anyway.
func functionCallOf(raw []byte, native port.Continuation, cut bool) (port.ToolCallPart, error) {
	var fc functionCallItem
	if err := json.Unmarshal(raw, &fc); err != nil {
		return port.ToolCallPart{}, fmt.Errorf("%w: function call: %w", errProtocol, err)
	}

	call := port.ToolCall{ID: port.ToolCallID(fc.CallID), Name: port.ToolName(fc.Name), Args: json.RawMessage(fc.Arguments)}

	switch {
	case fc.CallID == "":
		return port.ToolCallPart{}, fmt.Errorf("%w: a function call has no call ID", errProtocol)
	case json.Valid(call.Args):
		return port.ToolCallPart{Call: call, Native: native}, nil
	case cut:
		call.Args = json.RawMessage(`{}`)

		return port.ToolCallPart{Call: call}, nil
	default:
		return port.ToolCallPart{}, fmt.Errorf("%w: function call %q has arguments that are not JSON", errProtocol, fc.CallID)
	}
}

func (a answer) message(raw []byte, native port.Continuation) (port.ModelEvent, bool, error) {
	var msg messageItem
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil, false, fmt.Errorf("%w: message: %w", errProtocol, err)
	}

	if msg.Role != "assistant" {
		return nil, false, fmt.Errorf("%w: a message of role %q", errProtocol, msg.Role)
	}

	text := port.TextPart{Native: native}

	var refused bool

	for _, c := range msg.Content {
		switch c.Type {
		case "output_text":
			text.Text += c.Text

			cited, err := citationsOf(c.Annotations)
			if err != nil {
				return nil, false, err
			}

			text.Citations = append(text.Citations, cited...)
		case "refusal":
			text.Text += c.Refusal
			refused = true
		default:
			return nil, false, fmt.Errorf("%w: message content of type %q", errProtocol, c.Type)
		}
	}

	return text, refused, nil
}

// citationsOf keeps the sources a text cites. The adapter offers no file
// search, so only a URL citation can come.
func citationsOf(annotations []annotation) ([]port.Citation, error) {
	out := make([]port.Citation, 0, len(annotations))

	for _, an := range annotations {
		if an.Type != "url_citation" || an.URL == "" {
			return nil, fmt.Errorf("%w: an annotation of type %q with URL %q", errProtocol, an.Type, an.URL)
		}

		out = append(out, port.Citation{URL: port.UntrustedText(an.URL), Title: port.UntrustedText(an.Title)})
	}

	return out, nil
}

// unavailableCodes are the error codes of a stream that a later try may
// get past.
var unavailableCodes = map[string]bool{
	"server_error":        true,
	"rate_limit_exceeded": true,
}

func codeFailure(provider port.Provider, code, message string) error {
	if unavailableCodes[code] {
		return fmt.Errorf("%w: %s: %s: %s", port.ErrUnavailable, provider, code, message)
	}

	return fmt.Errorf("responses: %s failed the answer: %s: %s", provider, code, message)
}

// failure turns err into the error Generate yields: the cause of ctx once
// ctx has ended, an error wrapping port.ErrUnavailable for a provider that
// cannot be reached, is overloaded or limits the rate, and err otherwise.
func (m *Model) failure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	if apiErr, ok := errors.AsType[*sdk.Error](err); ok {
		if apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= http.StatusInternalServerError {
			return fmt.Errorf("%w: %s answered %d", port.ErrUnavailable, m.provider, apiErr.StatusCode)
		}

		return fmt.Errorf("responses: %s answered %d: %s", m.provider, apiErr.StatusCode, apiErr.Message)
	}

	if _, ok := errors.AsType[net.Error](err); ok || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: %s: %w", port.ErrUnavailable, m.provider, err)
	}

	return err
}
