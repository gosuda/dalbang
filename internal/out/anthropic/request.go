package anthropic

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"gosuda.org/dalbang/internal/port"
)

// params builds the request for req. Its prompt cache breakpoints are the
// last tool, the instructions and, through the top-level cache_control, the
// last block of the transcript, so each request reads the cache the one
// before it wrote.
func (m *Model) params(ctx context.Context, req port.ModelRequest) (sdk.MessageNewParams, error) {
	if err := m.check(req); err != nil {
		return sdk.MessageNewParams{}, err
	}

	b := builder{ctx: ctx, model: req.Model, blobs: m.blobs, toolset: map[port.ToolCallID]bool{}}

	messages, err := b.messages(req.Transcript)
	if err != nil {
		return sdk.MessageNewParams{}, err
	}

	p := sdk.MessageNewParams{
		Model:        req.Model.ID,
		MaxTokens:    req.MaxOutputTokens,
		Messages:     messages,
		Tools:        tools(req),
		CacheControl: sdk.NewCacheControlEphemeralParam(),
	}
	if req.Instructions != "" {
		p.System = []sdk.TextBlockParam{{Text: req.Instructions, CacheControl: sdk.NewCacheControlEphemeralParam()}}
	}

	return p, nil
}

// check refuses a request the model's row does not allow. It is the agent
// loop's mistake, so it fails as an internal error.
func (m *Model) check(req port.ModelRequest) error {
	caps, ok := m.lookup(req.Model)

	switch {
	case !ok:
		return fmt.Errorf("anthropic: model %q of %q is not offered", req.Model.ID, req.Model.Provider)
	case req.MaxOutputTokens <= 0:
		return fmt.Errorf("anthropic: MaxOutputTokens is %d; the Messages API needs a positive cap", req.MaxOutputTokens)
	case !req.Search.Within(caps.Search):
		return fmt.Errorf("anthropic: model %q cannot run the searches %+v", req.Model.ID, req.Search)
	case req.Computer && (caps.Computer != port.ComputerToolset || !caps.ImageInput):
		return fmt.Errorf("anthropic: model %q is not offered the computer toolset", req.Model.ID)
	default:
		return nil
	}
}

func tools(req port.ModelRequest) []sdk.ToolUnionParam {
	out := make([]sdk.ToolUnionParam, 0, len(req.Tools)+2)

	for _, t := range req.Tools {
		tool := sdk.ToolParam{
			Name: string(t.Name),
			// The schema goes as the tool wrote it, keywords the SDK has no
			// field for included.
			InputSchema: param.Override[sdk.ToolInputSchemaParam](t.Parameters),
		}
		if t.Description != "" {
			tool.Description = param.NewOpt(t.Description)
		}

		out = append(out, sdk.ToolUnionParam{OfTool: &tool})
	}

	if req.Computer {
		out = append(out, sdk.ToolUnionParam{OfComputerToolset20260801: &sdk.ComputerToolset20260801Param{Configs: computerMembers}})
	}

	if req.Search.Web {
		out = append(out, sdk.ToolUnionParam{OfWebSearchTool20250305: &sdk.WebSearchTool20250305Param{}})
	}

	if len(out) > 0 {
		*out[len(out)-1].GetCacheControl() = sdk.NewCacheControlEphemeralParam()
	}

	return out
}

// computerMembers withholds the members of the computer toolset that the
// computer tool has no action for: holding a key or the left button down
// across calls, reading the pointer's position, and zooming. Every other
// member translates into one action (see memberFields).
var computerMembers = sdk.ComputerToolsetConfigsParam{
	CursorPosition: sdk.ComputerCursorPositionConfigParam{Enabled: param.NewOpt(false)},
	HoldKey:        sdk.ComputerHoldKeyConfigParam{Enabled: param.NewOpt(false)},
	LeftMouseDown:  sdk.ComputerLeftMouseDownConfigParam{Enabled: param.NewOpt(false)},
	LeftMouseUp:    sdk.ComputerLeftMouseUpConfigParam{Enabled: param.NewOpt(false)},
	Zoom:           sdk.ComputerZoomConfigParam{Enabled: param.NewOpt(false)},
}

// builder turns a transcript into the messages of one request to model.
type builder struct {
	ctx   context.Context
	model port.ModelRef
	blobs port.BlobStore
	// toolset holds the calls sent as computer toolset members, whose results
	// must name the toolset.
	toolset map[port.ToolCallID]bool
}

// turn is one message of a request: a user message, which tool messages
// become too, or an assistant message.
type turn struct {
	user   bool
	blocks []sdk.ContentBlockParamUnion
}

// messages converts the transcript in order. A message whose parts all go
// to another model is left out, and neighbours of one role merge into one
// message, as the API takes no two messages of one role in a row.
func (b *builder) messages(transcript []port.Message) ([]sdk.MessageParam, error) {
	var turns []turn

	for i, msg := range transcript {
		blocks, err := b.blocks(msg)
		if err != nil {
			return nil, fmt.Errorf("anthropic: message %d: %w", i, err)
		}

		user := msg.Role != port.MessageAssistant

		switch n := len(turns); {
		case n > 0 && turns[n-1].user == user:
			turns[n-1].blocks = append(turns[n-1].blocks, blocks...)
		case len(blocks) > 0:
			turns = append(turns, turn{user: user, blocks: blocks})
		}
	}

	out := make([]sdk.MessageParam, len(turns))

	for i, t := range turns {
		if t.user {
			out[i] = sdk.NewUserMessage(t.blocks...)
		} else {
			out[i] = sdk.NewAssistantMessage(t.blocks...)
		}
	}

	return out, nil
}

func (b *builder) blocks(msg port.Message) ([]sdk.ContentBlockParamUnion, error) {
	out := make([]sdk.ContentBlockParamUnion, 0, len(msg.Parts))

	for i, p := range msg.Parts {
		block, keep, err := b.block(msg.Role, p)
		if err != nil {
			return nil, fmt.Errorf("part %d: %w", i, err)
		}

		if keep {
			out = append(out, block)
		}
	}

	return out, nil
}

// block encodes one part. It reports keep=false for a part that goes to no
// block: a continuation another model made, and text of whitespace alone,
// which the API refuses.
func (b *builder) block(role port.MessageRole, p port.Part) (sdk.ContentBlockParamUnion, bool, error) {
	switch p := p.(type) {
	case port.TextPart:
		return b.text(role, p)
	case port.ImagePart:
		return b.userImage(role, p)
	case port.Continuation:
		if role != port.MessageAssistant || !p.ReplaysTo(b.model) {
			return sdk.ContentBlockParamUnion{}, false, nil
		}

		return replay(p.Data, "thinking", "redacted_thinking", "server_tool_use", "web_search_tool_result")
	case port.ToolCallPart:
		return b.toolUse(p)
	case port.ToolResultPart:
		result, err := b.toolResult(p)

		return sdk.ContentBlockParamUnion{OfToolResult: result}, err == nil, err
	default:
		return sdk.ContentBlockParamUnion{}, false, fmt.Errorf("a %T in a %s message", p, role)
	}
}

// text sends the model's own text block back when it has one, as its
// citations need, and the text alone otherwise.
func (b *builder) text(role port.MessageRole, p port.TextPart) (sdk.ContentBlockParamUnion, bool, error) {
	if blank(p.Text) {
		return sdk.ContentBlockParamUnion{}, false, nil
	}

	if role == port.MessageAssistant && p.Native.ReplaysTo(b.model) {
		return replay(p.Native.Data, "text")
	}

	return sdk.NewTextBlock(p.Text), true, nil
}

// blank reports whether text is whitespace alone, which the API refuses as a
// text block.
func blank(text string) bool {
	return strings.TrimSpace(text) == ""
}

func (b *builder) userImage(role port.MessageRole, p port.ImagePart) (sdk.ContentBlockParamUnion, bool, error) {
	if role != port.MessageUser {
		return sdk.ContentBlockParamUnion{}, false, fmt.Errorf("an image in a %s message", role)
	}

	image, err := b.image(p.PNG)

	return sdk.ContentBlockParamUnion{OfImage: image}, err == nil, err
}

// blockHead is what replay reads of a stored block.
type blockHead struct {
	Type        string `json:"type"`
	ToolsetName string `json:"toolset_name"`
}

// replay sends a stored block back unchanged, since the API refuses a
// thinking block that differs in a byte. It must be of one of the types.
func replay(data []byte, types ...string) (sdk.ContentBlockParamUnion, bool, error) {
	var head blockHead
	if err := json.Unmarshal(data, &head); err != nil {
		return sdk.ContentBlockParamUnion{}, false, fmt.Errorf("stored block: %w", err)
	}

	raw := json.RawMessage(data)

	var block sdk.ContentBlockParamUnion

	switch {
	case !slices.Contains(types, head.Type):
		return block, false, fmt.Errorf("stored block of type %q where %v belongs", head.Type, types)
	case head.Type == "text":
		block.OfText = new(param.Override[sdk.TextBlockParam](raw))
	case head.Type == "thinking":
		block.OfThinking = new(param.Override[sdk.ThinkingBlockParam](raw))
	case head.Type == "redacted_thinking":
		block.OfRedactedThinking = new(param.Override[sdk.RedactedThinkingBlockParam](raw))
	case head.Type == "server_tool_use":
		block.OfServerToolUse = new(param.Override[sdk.ServerToolUseBlockParam](raw))
	case head.Type == "web_search_tool_result":
		block.OfWebSearchToolResult = new(param.Override[sdk.WebSearchToolResultBlockParam](raw))
	default:
		block.OfToolUse = new(param.Override[sdk.ToolUseBlockParam](raw))
	}

	return block, true, nil
}

// toolUse sends a call back: as the block the model wrote when it is this
// model's, and from the call's fields otherwise.
func (b *builder) toolUse(p port.ToolCallPart) (sdk.ContentBlockParamUnion, bool, error) {
	if !p.Native.ReplaysTo(b.model) {
		return sdk.ContentBlockParamUnion{OfToolUse: &sdk.ToolUseBlockParam{
			ID: string(p.Call.ID), Name: string(p.Call.Name), Input: p.Call.Args,
		}}, true, nil
	}

	var head blockHead
	if err := json.Unmarshal(p.Native.Data, &head); err != nil {
		return sdk.ContentBlockParamUnion{}, false, fmt.Errorf("stored call %q: %w", p.Call.ID, err)
	}

	b.toolset[p.Call.ID] = head.ToolsetName == computerToolset

	return replay(p.Native.Data, "tool_use")
}

func (b *builder) toolResult(p port.ToolResultPart) (*sdk.ToolResultBlockParam, error) {
	result := &sdk.ToolResultBlockParam{ToolUseID: string(p.CallID)}
	if b.toolset[p.CallID] {
		result.ToolsetName = param.NewOpt(computerToolset)
	}

	if p.Failed {
		result.IsError = param.NewOpt(true)
	}

	for i, part := range p.Parts {
		content, keep, err := b.resultContent(part)
		if err != nil {
			return nil, fmt.Errorf("part %d of the result of %q: %w", i, p.CallID, err)
		}

		if keep {
			result.Content = append(result.Content, content)
		}
	}

	return result, nil
}

func (b *builder) resultContent(p port.Part) (sdk.ToolResultBlockParamContentUnion, bool, error) {
	switch p := p.(type) {
	case port.TextPart:
		return sdk.ToolResultBlockParamContentUnion{OfText: &sdk.TextBlockParam{Text: p.Text}}, !blank(p.Text), nil
	case port.ImagePart:
		image, err := b.image(p.PNG)

		return sdk.ToolResultBlockParamContentUnion{OfImage: image}, err == nil, err
	default:
		return sdk.ToolResultBlockParamContentUnion{}, false, fmt.Errorf("a %T", p)
	}
}

// errMissingImage is an image the blob store lacks. The transcript names
// it, so it is an internal error, not the not_found of a client's lookup.
var errMissingImage = errors.New("anthropic: an image of the transcript is not in the blob store")

// image reads a PNG from the blob store.
func (b *builder) image(ref port.BlobRef) (*sdk.ImageBlockParam, error) {
	data, err := b.blobs.Blob(b.ctx, ref)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return nil, fmt.Errorf("%w: %s", errMissingImage, ref)
	case err != nil:
		return nil, fmt.Errorf("read image %s: %w", ref, err)
	}

	return &sdk.ImageBlockParam{Source: sdk.ImageBlockParamSourceUnion{OfBase64: &sdk.Base64ImageSourceParam{
		Data:      base64.StdEncoding.EncodeToString(data),
		MediaType: sdk.Base64ImageSourceMediaTypeImagePNG,
	}}}, nil
}
