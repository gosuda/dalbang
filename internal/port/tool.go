package port

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// ToolName names a tool as models call it.
type ToolName string

// ComputerToolName is the computer tool. Whether a model gets it as a
// function or through its provider's built-in tool, its calls reach the
// agent loop under this name.
const ComputerToolName ToolName = "computer"

// ToolCallID pairs a tool call with its result. The provider issues it, and
// it is unique within the transcript that holds the call.
type ToolCallID string

// ToolSpec is a tool as a model is shown it.
type ToolSpec struct {
	Name        ToolName
	Description string
	// Parameters is the JSON Schema of the tool's arguments object.
	Parameters json.RawMessage
}

// ToolCall is one call of a tool by a model.
type ToolCall struct {
	ID   ToolCallID
	Name ToolName
	// Args is the arguments object exactly as the model sent it, for the
	// decoder of the tool's argument type.
	Args json.RawMessage
}

// EffectClass is the most a call of a tool can do. The approval rules decide
// by it which calls ask first.
type EffectClass string

const (
	// EffectRead: it looks and changes nothing, as a screenshot or reading
	// a page does.
	EffectRead EffectClass = "read"
	// EffectWrite: it changes the account's computer: the screen, files or
	// programs.
	EffectWrite EffectClass = "write"
	// EffectExternal: it can reach the world outside the computer, and
	// spend money, leave traces or carry data out there: from the server, as
	// fetching a page or generating an image does, or from the computer, as
	// a command, a page load or input to its programs can.
	EffectExternal EffectClass = "external"
	// EffectGated: it can do what cannot be undone or speaks for the
	// person, such as sending, posting or paying. Every call asks first.
	EffectGated EffectClass = "gated"
)

// ToolArgs is the argument type of a tool: a struct that a model's
// arguments decode into, so tool code never handles map[string]any.
type ToolArgs interface {
	// JSONSchema returns the schema the model is shown, which describes
	// exactly what decodes. It must not depend on the value it is called on,
	// since it is called on the zero value.
	JSONSchema() json.RawMessage

	// Validate checks what the schema cannot say, and fails with an
	// *InvalidError naming the argument.
	Validate() error
}

// Tool describes a tool whose arguments are an A. Running it is the agent
// loop's business.
type Tool[A ToolArgs] struct {
	Name        ToolName
	Description string
	Effect      EffectClass
	// Untrusted marks a tool whose results carry outside content, such as
	// the text of a page (Invariant 5).
	Untrusted bool
}

// Spec returns the tool as a model is shown it.
func (t Tool[A]) Spec() ToolSpec {
	var zero A

	return ToolSpec{Name: t.Name, Description: t.Description, Parameters: zero.JSONSchema()}
}

// Decode turns the arguments of a call into an A: one JSON object with no
// field that A lacks and nothing after it, which then passes A's Validate.
// No object in it may name a member twice, in any letter case: the decoder
// keeps the last of such members while Auto Review, which reads the raw
// arguments, can take the first, so the value that runs would not be the
// one reviewed. It fails with an *InvalidError, which the model gets back as
// a failed result so it can call again.
func (Tool[A]) Decode(args json.RawMessage) (A, error) {
	var zero, a A

	if !bytes.HasPrefix(bytes.TrimLeft(args, " \t\r\n"), []byte("{")) {
		return zero, &InvalidError{Field: "arguments", Reason: "must be a JSON object"}
	}

	if repeated, ok := repeatedMember(args); ok {
		return zero, &InvalidError{Field: "arguments", Reason: fmt.Sprintf("must name each member once, in one letter case; %q comes twice", repeated)}
	}

	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&a); err != nil {
		return zero, &InvalidError{Field: "arguments", Reason: fmt.Sprintf("must match the schema: %v", err)}
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return zero, &InvalidError{Field: "arguments", Reason: "must hold one JSON object and nothing after it"}
	}

	if err := a.Validate(); err != nil {
		return zero, err
	}

	return a, nil
}

// repeatedMember returns a member name that an object in args holds twice,
// compared as encoding/json matches names to fields: without regard to
// case. Text that is not JSON has none; Decode reports it.
func repeatedMember(args []byte) (string, bool) {
	if !json.Valid(args) {
		return "", false
	}

	return repeatedIn(json.NewDecoder(bytes.NewReader(args)))
}

// repeatedIn reads the next value of dec, which holds valid JSON, and
// returns a name an object in it holds twice.
func repeatedIn(dec *json.Decoder) (string, bool) {
	tok, err := dec.Token()
	if err != nil || (tok != json.Delim('{') && tok != json.Delim('[')) {
		return "", false
	}

	var names []string

	for dec.More() {
		if tok == json.Delim('{') {
			name, ok := nextName(dec, names)
			if ok {
				return name, true
			}

			names = append(names, name)
		}

		if name, ok := repeatedIn(dec); ok {
			return name, true
		}
	}

	_, _ = dec.Token()

	return "", false
}

// nextName reads the next member name of an object and reports whether the
// object holds it already among names.
func nextName(dec *json.Decoder, names []string) (string, bool) {
	tok, err := dec.Token()
	name, _ := tok.(string)

	return name, err == nil && slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) })
}

// CallDigest names a frozen tool call without revealing it: an HMAC-SHA-256,
// under a key only the server holds, of the tool's name and the call's exact
// argument bytes. Being keyed, it cannot be tested against guessed
// arguments, so events may carry it where the arguments could hold a
// secret. An approval binds to it, so a decision covers only the call that
// was frozen when its card was raised.
type CallDigest [sha256.Size]byte

// MarshalText encodes d in lowercase hex.
func (d CallDigest) MarshalText() ([]byte, error) {
	return hex.AppendEncode(nil, d[:]), nil
}

// UnmarshalText decodes what MarshalText encodes, and nothing shorter or
// longer.
func (d *CallDigest) UnmarshalText(text []byte) error {
	var got CallDigest

	if hex.DecodedLen(len(text)) != len(got) {
		return fmt.Errorf("a call digest is %d hex digits, not %d", hex.EncodedLen(len(got)), len(text))
	}

	if _, err := hex.Decode(got[:], text); err != nil {
		return fmt.Errorf("decode call digest: %w", err)
	}

	*d = got

	return nil
}

// ToolCallStatus is where a stored tool call is in its life.
type ToolCallStatus string

const (
	// CallAwaitingApproval: a gated call waits for the decision on its card.
	CallAwaitingApproval ToolCallStatus = "awaiting_approval"
	CallRunning          ToolCallStatus = "running"
	CallSucceeded        ToolCallStatus = "succeeded"
	// CallFailed: it ran and failed, or its arguments did not decode.
	CallFailed ToolCallStatus = "failed"
	// CallDenied: its card was denied or lapsed, so it never ran.
	CallDenied ToolCallStatus = "denied"
)

// ToolCallRecord is a tool call as the agent loop stores it, known by Task
// and ID. The arguments stay in the transcript; the record keeps what the
// loop and the approvals decide by.
type ToolCallRecord struct {
	Task   TaskID
	ID     ToolCallID
	Tool   ToolName
	Effect EffectClass
	Digest CallDigest
	Status ToolCallStatus
	// Approval is the card the call waits for or was decided by, and empty
	// for a call that asked no one.
	Approval ApprovalID
	// ResultBytes is the size of the result's text and images once the call
	// has finished.
	ResultBytes int64
}
