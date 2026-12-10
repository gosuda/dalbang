package port

import (
	"encoding/json"
	"errors"
	"fmt"
)

// BlobRef names bytes in the blob store by their content, so a ref always
// names the same bytes. Like the IDs, it is opaque: store and compare it,
// never parse it.
type BlobRef string

// MessageRole says whose a message is.
type MessageRole string

const (
	MessageUser      MessageRole = "user"
	MessageAssistant MessageRole = "assistant"
	MessageTool      MessageRole = "tool"
)

// Message is one message of a transcript, the conversation a model request
// carries. A user message holds TextPart and ImagePart. An assistant message
// holds TextPart, Continuation and ToolCallPart, in the order the model wrote
// them. A tool message holds a ToolResultPart for every call of the
// assistant message it answers, and comes after that message.
//
// A transcript only grows at its end. A provider binds a continuation to the
// exact messages before it, as Anthropic does for thinking, so no message is
// edited or reordered once a request has carried it, and the only removal is
// a team's retention sweep, which drops a prefix that TranscriptCut allows. A BlobRef
// always names the same bytes, so an image a request carried stays the same
// too. Anthropic binds thinking to the request's instructions and tools as
// well, so changing either mid-conversation loses the thinking before it.
type Message struct {
	Role  MessageRole
	Parts []Part
	// Searched marks an assistant message its model wrote with a
	// provider's own search (ModelRequest.Search), which reads outside
	// content that comes back only inside the message, so every later turn
	// that carries the message is tainted (Invariant 5), whatever model it
	// asks.
	Searched bool
}

// Part is one item of a Message: a TextPart, an ImagePart, a ToolCallPart, a
// ToolResultPart or a Continuation.
type Part interface{ part() }

// TextPart is prose from the user or the model.
type TextPart struct {
	Text string
	// Native is the provider's own item for the text, when the text alone
	// cannot rebuild it, as a Responses message item also carries an id and
	// a phase. The zero Continuation means none.
	Native Continuation
	// Citations are the sources the model cites for the text, from a
	// provider-native search (ModelRequest.Search), in the order the
	// provider gave them. Only the model's text carries them.
	Citations []Citation
}

// Citation is one source a model cites. Both fields come from the source,
// so a client shows them as outside content and opens URL only on a click.
type Citation struct {
	// URL is never empty.
	URL   UntrustedText
	Title UntrustedText
}

// ImagePart is a PNG image in the blob store, such as a screenshot.
type ImagePart struct {
	PNG BlobRef
}

// ToolCallPart is a tool call the model made.
type ToolCallPart struct {
	Call ToolCall
	// Native is the provider's own call item; a call of a built-in computer
	// tool always has one. The zero Continuation means none.
	Native Continuation
}

// ToolResultPart answers the tool call CallID names.
type ToolResultPart struct {
	CallID ToolCallID
	// Parts holds TextPart and ImagePart only.
	Parts []Part
	// Untrusted marks a result that carries outside content, such as the
	// text of a page, mail or a file (Invariant 5). The model gets it as tool
	// output, never as an instruction, and reading it taints the turn.
	Untrusted bool
	// Failed marks a result that reports a failed call, so the model can try
	// another way.
	Failed bool
}

// Continuation is an item a provider needs back byte for byte and no one
// else can read, such as encrypted reasoning, a thinking block with its
// signature, or the provider's own message item. Producer is the provider
// and model that made it. It goes back only to that model and is left out
// of every other request, so it never reaches a model that did not make it.
type Continuation struct {
	Producer ModelRef
	Data     []byte
}

// ReplaysTo reports whether c may be sent to model: only to the model that
// made it. The zero Continuation goes to none.
func (c Continuation) ReplaysTo(model ModelRef) bool {
	return len(c.Data) > 0 && c.Producer == model
}

func (TextPart) part()       {}
func (ImagePart) part()      {}
func (ToolCallPart) part()   {}
func (ToolResultPart) part() {}
func (Continuation) part()   {}

// errMalformed marks a message whose shape breaks the rules of Message, in
// memory or in storage.
var errMalformed = errors.New("malformed message")

// The stored form of a Message: each part under the key of its kind.
type (
	wireMessage struct {
		Role     MessageRole `json:"role"`
		Parts    []wirePart  `json:"parts"`
		Searched bool        `json:"searched,omitempty"`
	}

	wirePart struct {
		Text         *wireText         `json:"text,omitempty"`
		Image        *wireImage        `json:"image,omitempty"`
		ToolCall     *wireToolCall     `json:"tool_call,omitempty"`
		ToolResult   *wireToolResult   `json:"tool_result,omitempty"`
		Continuation *wireContinuation `json:"continuation,omitempty"`
	}

	wireContinuation struct {
		Producer ModelRef `json:"producer"`
		Data     []byte   `json:"data"`
	}

	wireText struct {
		Text      string            `json:"text"`
		Native    *wireContinuation `json:"native,omitempty"`
		Citations []wireCitation    `json:"citations,omitempty"`
	}

	wireCitation struct {
		URL   UntrustedText `json:"url"`
		Title UntrustedText `json:"title,omitempty"`
	}

	wireImage struct {
		PNG BlobRef `json:"png"`
	}

	wireToolCall struct {
		ID   ToolCallID `json:"id"`
		Name ToolName   `json:"name"`
		// Args is a JSON string rather than raw JSON, which encoding/json
		// compacts and HTML-escapes, so the bytes a CallDigest covers survive.
		Args   string            `json:"args"`
		Native *wireContinuation `json:"native,omitempty"`
	}

	wireToolResult struct {
		CallID    ToolCallID `json:"call_id"`
		Parts     []wirePart `json:"parts"`
		Untrusted bool       `json:"untrusted,omitempty"`
		Failed    bool       `json:"failed,omitempty"`
	}
)

// MarshalJSON stores m so that UnmarshalJSON restores every part unchanged,
// the bytes of continuations and tool arguments included. It refuses a
// message that breaks the rules of Message.
func (m Message) MarshalJSON() ([]byte, error) {
	if err := m.Role.check(m.Searched); err != nil {
		return nil, err
	}

	parts, err := wireParts(m.Parts, m.Role.holds)
	if err != nil {
		return nil, err
	}

	return json.Marshal(wireMessage{Role: m.Role, Parts: parts, Searched: m.Searched})
}

// UnmarshalJSON restores a message stored by MarshalJSON, refusing one that
// breaks the rules of Message and a part that is not exactly one kind.
func (m *Message) UnmarshalJSON(data []byte) error {
	var w wireMessage
	if err := json.Unmarshal(data, &w); err != nil {
		return fmt.Errorf("%w: %w", errMalformed, err)
	}

	if err := w.Role.check(w.Searched); err != nil {
		return err
	}

	parts, err := partsOf(w.Parts, w.Role.holds)
	if err != nil {
		return err
	}

	*m = Message{Role: w.Role, Parts: parts, Searched: w.Searched}

	return nil
}

// check refuses a role that is not one, and a message of it marked
// searched that is not the model's.
func (r MessageRole) check(searched bool) error {
	switch {
	case r != MessageUser && r != MessageAssistant && r != MessageTool:
		return fmt.Errorf("%w: role %q", errMalformed, r)
	case searched && r != MessageAssistant:
		return fmt.Errorf("%w: a %s message marked searched", errMalformed, r)
	default:
		return nil
	}
}

// holds reports whether a message of role r may hold p.
func (r MessageRole) holds(p Part) bool {
	switch p := p.(type) {
	case TextPart:
		return r == MessageAssistant || r == MessageUser && len(p.Citations) == 0
	case ImagePart:
		return r == MessageUser
	case ToolCallPart, Continuation:
		return r == MessageAssistant
	case ToolResultPart:
		return r == MessageTool
	default:
		return false
	}
}

// resultHolds reports whether a ToolResultPart may hold p: text without
// citations, which only the model's own text carries, and images.
func resultHolds(p Part) bool {
	switch p := p.(type) {
	case TextPart:
		return len(p.Citations) == 0
	case ImagePart:
		return true
	default:
		return false
	}
}

func wireParts(parts []Part, holds func(Part) bool) ([]wirePart, error) {
	out := make([]wirePart, len(parts))

	for i, p := range parts {
		if !holds(p) {
			return nil, fmt.Errorf("%w: part %d is a %T, which this message cannot hold", errMalformed, i, p)
		}

		w, err := wirePartOf(p)
		if err != nil {
			return nil, fmt.Errorf("part %d: %w", i, err)
		}

		out[i] = w
	}

	return out, nil
}

func wirePartOf(p Part) (wirePart, error) {
	switch p := p.(type) {
	case TextPart:
		return wireTextOf(p)
	case ImagePart:
		return wirePart{Image: &wireImage{PNG: p.PNG}}, nil
	case ToolCallPart:
		if !json.Valid(p.Call.Args) {
			return wirePart{}, fmt.Errorf("%w: the arguments of call %q are not JSON", errMalformed, p.Call.ID)
		}

		return wirePart{ToolCall: &wireToolCall{
			ID: p.Call.ID, Name: p.Call.Name, Args: string(p.Call.Args), Native: wireNative(p.Native),
		}}, nil
	case ToolResultPart:
		parts, err := wireParts(p.Parts, resultHolds)
		if err != nil {
			return wirePart{}, err
		}

		return wirePart{ToolResult: &wireToolResult{
			CallID: p.CallID, Parts: parts, Untrusted: p.Untrusted, Failed: p.Failed,
		}}, nil
	case Continuation:
		if len(p.Data) == 0 {
			return wirePart{}, fmt.Errorf("%w: an empty continuation", errMalformed)
		}

		return wirePart{Continuation: wireNative(p)}, nil
	default:
		return wirePart{}, fmt.Errorf("%w: part %T", errMalformed, p)
	}
}

func wireNative(c Continuation) *wireContinuation {
	if len(c.Data) == 0 {
		return nil
	}

	return &wireContinuation{Producer: c.Producer, Data: c.Data}
}

func partsOf(wire []wirePart, holds func(Part) bool) ([]Part, error) {
	parts := make([]Part, len(wire))

	for i, w := range wire {
		p, err := w.part()
		if err != nil {
			return nil, fmt.Errorf("part %d: %w", i, err)
		}

		if !holds(p) {
			return nil, fmt.Errorf("%w: part %d is a %T, which this message cannot hold", errMalformed, i, p)
		}

		parts[i] = p
	}

	return parts, nil
}

func (w wirePart) part() (Part, error) {
	kinds := 0

	for _, present := range []bool{w.Text != nil, w.Image != nil, w.ToolCall != nil, w.ToolResult != nil, w.Continuation != nil} {
		if present {
			kinds++
		}
	}

	if kinds != 1 {
		return nil, fmt.Errorf("%w: a part must be exactly one kind, not %d", errMalformed, kinds)
	}

	switch {
	case w.Text != nil:
		return w.Text.part()
	case w.Image != nil:
		return ImagePart{PNG: w.Image.PNG}, nil
	case w.ToolCall != nil:
		return w.ToolCall.part()
	case w.ToolResult != nil:
		return w.ToolResult.part()
	default:
		if len(w.Continuation.Data) == 0 {
			return nil, fmt.Errorf("%w: an empty continuation", errMalformed)
		}

		return w.Continuation.continuation(), nil
	}
}

func (w *wireText) part() (Part, error) {
	var citations []Citation
	for i, c := range w.Citations {
		if c.URL == "" {
			return nil, fmt.Errorf("%w: citation %d has no URL", errMalformed, i)
		}

		citations = append(citations, Citation(c))
	}

	return TextPart{Text: w.Text, Native: w.Native.continuation(), Citations: citations}, nil
}

func wireTextOf(p TextPart) (wirePart, error) {
	var citations []wireCitation
	for i, c := range p.Citations {
		if c.URL == "" {
			return wirePart{}, fmt.Errorf("%w: citation %d has no URL", errMalformed, i)
		}

		citations = append(citations, wireCitation(c))
	}

	return wirePart{Text: &wireText{Text: p.Text, Native: wireNative(p.Native), Citations: citations}}, nil
}

func (w *wireToolCall) part() (Part, error) {
	if !json.Valid([]byte(w.Args)) {
		return nil, fmt.Errorf("%w: the arguments of call %q are not JSON", errMalformed, w.ID)
	}

	call := ToolCall{ID: w.ID, Name: w.Name, Args: json.RawMessage(w.Args)}

	return ToolCallPart{Call: call, Native: w.Native.continuation()}, nil
}

func (w *wireToolResult) part() (Part, error) {
	parts, err := partsOf(w.Parts, resultHolds)
	if err != nil {
		return nil, err
	}

	return ToolResultPart{CallID: w.CallID, Parts: parts, Untrusted: w.Untrusted, Failed: w.Failed}, nil
}

func (w *wireContinuation) continuation() Continuation {
	if w == nil {
		return Continuation{}
	}

	return Continuation{Producer: w.Producer, Data: w.Data}
}
