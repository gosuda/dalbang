package responses

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"gosuda.org/dalbang/internal/port"
)

// The request body. Items and tools are encoded one by one, so an item a
// provider made goes back as its raw bytes.
type (
	requestBody struct {
		Model           string            `json:"model"`
		Instructions    string            `json:"instructions,omitempty"`
		Input           []json.RawMessage `json:"input"`
		Tools           []json.RawMessage `json:"tools,omitempty"`
		Store           bool              `json:"store"`
		Include         []string          `json:"include"`
		MaxOutputTokens int64             `json:"max_output_tokens,omitempty"`
	}

	userMessage struct {
		Type    string            `json:"type"`
		Role    string            `json:"role"`
		Content []json.RawMessage `json:"content"`
	}

	assistantMessage struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		Content string `json:"content"`
	}

	// inputText sends its text even when it is empty, since the provider
	// requires the field.
	inputText struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}

	inputImage struct {
		Type     string `json:"type"`
		ImageURL string `json:"image_url"`
		Detail   string `json:"detail"`
	}

	functionCall struct {
		Type      string `json:"type"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}

	functionCallOutput struct {
		Type   string            `json:"type"`
		CallID string            `json:"call_id"`
		Output []json.RawMessage `json:"output"`
	}

	computerCallOutput struct {
		Type   string             `json:"type"`
		CallID string             `json:"call_id"`
		Output computerScreenshot `json:"output"`
	}

	computerScreenshot struct {
		Type     string `json:"type"`
		ImageURL string `json:"image_url"`
	}

	functionTool struct {
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters"`
		// Strict is false because a strict schema must list every property as
		// required, which the tools' schemas need not do.
		Strict bool `json:"strict"`
	}

	builtinTool struct {
		Type string `json:"type"`
	}

	itemType struct {
		Type string `json:"type"`
	}
)

// includeReasoning asks for the encrypted reasoning that a stateless
// conversation must send back.
var includeReasoning = []string{"reasoning.encrypted_content"}

// imageDetail asks the provider to read an image at the size it was sent:
// the agent loop scales screenshots to the model's limit, and positions the
// model reads off them must stay in that image's pixels.
const imageDetail = "high"

func (m *Model) requestBody(ctx context.Context, req port.ModelRequest) ([]byte, error) {
	if err := m.checkRequest(req); err != nil {
		return nil, err
	}

	tools, err := toolsOf(req)
	if err != nil {
		return nil, err
	}

	in := inputBuilder{blobs: m.blobs, model: req.Model, items: []json.RawMessage{}, calls: map[port.ToolCallID]bool{}}
	for i, msg := range req.Transcript {
		if err := in.message(ctx, msg); err != nil {
			return nil, fmt.Errorf("message %d: %w", i, err)
		}
	}

	// json.Marshal would escape <, > and & inside the items a provider
	// made; the encoder leaves their bytes as they came.
	var body bytes.Buffer

	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)

	err = enc.Encode(requestBody{
		Model:           req.Model.ID,
		Instructions:    req.Instructions,
		Input:           in.items,
		Tools:           tools,
		Include:         includeReasoning,
		MaxOutputTokens: req.MaxOutputTokens,
	})

	return body.Bytes(), err
}

func (m *Model) checkRequest(req port.ModelRequest) error {
	caps, err := m.Capabilities(req.Model)
	if err != nil {
		// A new error, since the agent loop chose the model and the code
		// not_found must not reach its caller.
		return fmt.Errorf("responses: %s model %q is not offered", req.Model.Provider, req.Model.ID)
	}

	if !req.Search.Within(caps.Search) {
		return fmt.Errorf("responses: %s model %q cannot run the searches %+v", req.Model.Provider, req.Model.ID, req.Search)
	}

	if req.Computer && caps.Computer != port.ComputerActions {
		return fmt.Errorf("responses: %s model %q has no built-in computer tool", req.Model.Provider, req.Model.ID)
	}

	return nil
}

func toolsOf(req port.ModelRequest) ([]json.RawMessage, error) {
	var tools []json.RawMessage

	add := func(t any) error {
		raw, err := json.Marshal(t)
		tools = append(tools, raw)

		return err
	}

	var errs []error

	for _, spec := range req.Tools {
		if req.Computer && spec.Name == port.ComputerToolName {
			return nil, errors.New("responses: a request offers the built-in computer tool and a function of the same name")
		}

		if !json.Valid(spec.Parameters) {
			return nil, fmt.Errorf("responses: the parameters of tool %q are not JSON", spec.Name)
		}

		errs = append(errs, add(functionTool{
			Type: "function", Name: string(spec.Name), Description: spec.Description, Parameters: spec.Parameters,
		}))
	}

	if req.Computer {
		errs = append(errs, add(builtinTool{Type: "computer"}))
	}

	if req.Search.Web {
		errs = append(errs, add(builtinTool{Type: "web_search"}))
	}

	if req.Search.X {
		errs = append(errs, add(builtinTool{Type: "x_search"}))
	}

	return tools, errors.Join(errs...)
}

// inputBuilder turns a transcript into input items.
type inputBuilder struct {
	blobs port.BlobStore
	model port.ModelRef
	items []json.RawMessage
	// calls holds every call sent so far, true for one sent as a call of the
	// built-in computer tool, whose result must go back as its output.
	calls map[port.ToolCallID]bool
	// notes holds the text of the computer results of the tool message being
	// built, which goes after them in a message of its own.
	notes []json.RawMessage
}

func (b *inputBuilder) add(item any) error {
	raw, err := json.Marshal(item)
	if err != nil {
		return err
	}

	b.items = append(b.items, raw)

	return nil
}

func (b *inputBuilder) message(ctx context.Context, msg port.Message) error {
	var part func(port.Part) error

	switch msg.Role {
	case port.MessageUser:
		content, err := b.content(ctx, msg.Parts)
		if err != nil {
			return err
		}

		return b.add(userMessage{Type: "message", Role: "user", Content: content})
	case port.MessageAssistant:
		part = b.assistantPart
	case port.MessageTool:
		part = func(p port.Part) error { return b.result(ctx, p) }
	default:
		return fmt.Errorf("unknown role %q", msg.Role)
	}

	for i, p := range msg.Parts {
		if err := part(p); err != nil {
			return fmt.Errorf("part %d: %w", i, err)
		}
	}

	if len(b.notes) == 0 {
		return nil
	}

	notes := b.notes
	b.notes = nil

	return b.add(userMessage{Type: "message", Role: "user", Content: notes})
}

// assistantPart sends what the model made back to it as it came, and what
// another model made from its other fields, leaving out a Continuation.
func (b *inputBuilder) assistantPart(p port.Part) error {
	switch p := p.(type) {
	case port.TextPart:
		if p.Native.ReplaysTo(b.model) {
			b.items = append(b.items, p.Native.Data)
			return nil
		}

		return b.add(assistantMessage{Type: "message", Role: "assistant", Content: p.Text})
	case port.Continuation:
		if p.ReplaysTo(b.model) {
			b.items = append(b.items, p.Data)
		}

		return nil
	case port.ToolCallPart:
		if p.Native.ReplaysTo(b.model) {
			var it itemType
			if err := json.Unmarshal(p.Native.Data, &it); err != nil {
				return fmt.Errorf("the native item of call %q: %w", p.Call.ID, err)
			}

			b.calls[p.Call.ID] = it.Type == "computer_call"
			b.items = append(b.items, p.Native.Data)

			return nil
		}

		b.calls[p.Call.ID] = false

		return b.add(functionCall{
			Type: "function_call", CallID: string(p.Call.ID), Name: string(p.Call.Name), Arguments: string(p.Call.Args),
		})
	default:
		return fmt.Errorf("an assistant message holds a %T", p)
	}
}

// result answers a call sent earlier: a function call with the result's
// text and images, and a call of the built-in computer tool with
// computerOutput.
func (b *inputBuilder) result(ctx context.Context, p port.Part) error {
	r, ok := p.(port.ToolResultPart)
	if !ok {
		return fmt.Errorf("a tool message holds a %T", p)
	}

	computer, sent := b.calls[r.CallID]
	if !sent {
		return fmt.Errorf("a result for call %q, which no earlier message made", r.CallID)
	}

	if !computer {
		content, err := b.content(ctx, r.Parts)
		if err != nil {
			return err
		}

		return b.add(functionCallOutput{Type: "function_call_output", CallID: string(r.CallID), Output: content})
	}

	return b.computerOutput(ctx, r)
}

// computerOutput answers a call of the built-in computer tool. Its
// computer_call_output (openai-go v4 responses.
// ResponseInputItemComputerCallOutputParam) holds one screenshot and no
// text, so the result's text, such as why the call failed, goes in a user
// message after the tool message's outputs, naming the call. A result
// without an image, one for a call the computer was not Ready to answer, is
// answered with a blank screenshot, as port.ComputerActions says.
func (b *inputBuilder) computerOutput(ctx context.Context, r port.ToolResultPart) error {
	var images []port.ImagePart

	for _, p := range r.Parts {
		switch p := p.(type) {
		case port.ImagePart:
			images = append(images, p)
		case port.TextPart:
			if err := b.note(r.CallID, p.Text); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the result of computer call %q holds a %T", r.CallID, p)
		}
	}

	url, err := b.screenshotURL(ctx, r.CallID, images)
	if err != nil {
		return err
	}

	return b.add(computerCallOutput{
		Type: "computer_call_output", CallID: string(r.CallID),
		Output: computerScreenshot{Type: "computer_screenshot", ImageURL: url},
	})
}

// screenshotURL returns the one screenshot of the result of computer call
// id as a data URL, and a blank one when the result holds none.
func (b *inputBuilder) screenshotURL(ctx context.Context, id port.ToolCallID, images []port.ImagePart) (string, error) {
	switch len(images) {
	case 0:
		return blankScreenshot, nil
	case 1:
		return b.dataURL(ctx, images[0].PNG)
	default:
		return "", fmt.Errorf("the result of computer call %q holds %d screenshots, not one", id, len(images))
	}
}

// note keeps text of the result of computer call id for the message after
// the tool message's outputs. That message is a user's, the role a tool's
// output is nearest to: a developer or system message would give text the
// result may echo from the model or the screen the authority of
// instructions. The call's ID marks it as the call's result.
func (b *inputBuilder) note(id port.ToolCallID, text string) error {
	note, err := json.Marshal(inputText{Type: "input_text", Text: fmt.Sprintf("Computer call %s: %s", id, text)})
	b.notes = append(b.notes, note)

	return err
}

// blankScreenshot is a PNG of one black pixel, as a data URL: the
// screenshot of a computer that could show none.
const blankScreenshot = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAACklEQVR4nGNgAAAAAgABSK+kcQAAAABJRU5ErkJggg=="

func (b *inputBuilder) content(ctx context.Context, parts []port.Part) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(parts))

	for i, p := range parts {
		var item any

		switch p := p.(type) {
		case port.TextPart:
			item = inputText{Type: "input_text", Text: p.Text}
		case port.ImagePart:
			url, err := b.dataURL(ctx, p.PNG)
			if err != nil {
				return nil, err
			}

			item = inputImage{Type: "input_image", ImageURL: url, Detail: imageDetail}
		default:
			return nil, fmt.Errorf("part %d is a %T, which goes only in an assistant message", i, p)
		}

		raw, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}

		out = append(out, raw)
	}

	return out, nil
}

func (b *inputBuilder) dataURL(ctx context.Context, ref port.BlobRef) (string, error) {
	png, err := b.blobs.Blob(ctx, ref)
	switch {
	case errors.Is(err, port.ErrNotFound):
		// A new error, since a transcript naming a missing image is an
		// internal fault and the code not_found must not reach the caller.
		return "", fmt.Errorf("responses: image %s is not in the blob store", ref)
	case err != nil:
		return "", fmt.Errorf("read image %s: %w", ref, err)
	}

	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}
