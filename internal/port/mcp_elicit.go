package port

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// MCPElicitationID identifies one question an MCP server put to a person
// during a tool call; like every ID here it is opaque.
type MCPElicitationID string

// MCPElicitMode says how an MCP server asks a person.
type MCPElicitMode string

const (
	// ElicitForm: the person fills in a form of the server's fields in a
	// client, and the answer goes to the server. A form is for what is not
	// secret: its text fields are plain, email, uri, date or date-time, so
	// none is a password.
	ElicitForm MCPElicitMode = "form"
	// ElicitURL: the person opens an https page of the server's in their
	// browser, for anything secret; what they enter there reaches the
	// server alone, never dalbang or the model.
	ElicitURL MCPElicitMode = "url"
)

// MCPElicitation is what an MCP server asks, all of it from the server.
type MCPElicitation struct {
	Mode    MCPElicitMode
	Message UntrustedText
	// Fields is the JSON schema of a form's answer: an object of fields
	// of primitive types.
	Fields json.RawMessage
	// URL is the page a URL-mode question asks the person to open.
	URL string
}

// Askable refuses a question a client cannot put to a person as docs/api.md
// promises it: a URL question whose page is not https, or a form whose
// schema is not an object of fields of the types a form shows, each list of
// choices all strings. A client reads the question as the contract says,
// and the server declines one that breaks it without asking anyone.
func (e MCPElicitation) Askable() error {
	if e.Mode == ElicitURL {
		return CheckHTTPSURL("url", e.URL)
	}

	type choices struct {
		Enum []any `json:"enum"`
	}

	// Text fields that are not strings fail to decode.
	var schema struct {
		Properties map[string]struct {
			Type        string   `json:"type"`
			Title       string   `json:"title"`
			Description string   `json:"description"`
			Enum        []any    `json:"enum"`
			Items       *choices `json:"items"`
		} `json:"properties"`
		Required []string `json:"required"`
	}

	if err := json.Unmarshal(e.Fields, &schema); err != nil {
		return &InvalidError{Field: "fields", Reason: "must be the JSON schema of an object"}
	}

	for name, f := range schema.Properties {
		listed := f.Enum
		if f.Items != nil {
			listed = append(listed, f.Items.Enum...)
		}

		if !slices.Contains([]string{"string", "number", "integer", "boolean", "array"}, f.Type) ||
			slices.ContainsFunc(listed, func(c any) bool { _, ok := c.(string); return !ok }) {
			return &InvalidError{Field: "fields", Reason: fmt.Sprintf("the field %q is not of a type a form shows", name)}
		}
	}

	return nil
}

// MCPElicitAction is how a person answers.
type MCPElicitAction string

const (
	// ElicitAccept: the person submitted the form, or finished on the page.
	ElicitAccept  MCPElicitAction = "accept"
	ElicitDecline MCPElicitAction = "decline"
	// ElicitCancel: the question was dismissed: also what a server is told
	// of one that lapsed or whose task stopped.
	ElicitCancel MCPElicitAction = "cancel"
)

const maxElicitContentBytes = 64 << 10

// MCPElicitAnswer is a person's answer to one question. Content, a JSON
// object of the form's fields, comes only with a form's accept.
type MCPElicitAnswer struct {
	Action  MCPElicitAction
	Content json.RawMessage
}

// Validate accepts a known action, and content only with accept, as one
// JSON object of at most 64 KiB.
func (a MCPElicitAnswer) Validate() error {
	switch {
	case !slices.Contains([]MCPElicitAction{ElicitAccept, ElicitDecline, ElicitCancel}, a.Action):
		return &InvalidError{Field: "action", Reason: "must be accept, decline or cancel"}
	case len(a.Content) > 0 && (a.Action != ElicitAccept || len(a.Content) > maxElicitContentBytes ||
		!bytes.HasPrefix(bytes.TrimSpace(a.Content), []byte("{")) || !json.Valid(a.Content)):
		return &InvalidError{Field: "content", Reason: "must be one JSON object of the form's fields, only with accept"}
	default:
		return nil
	}
}

// elicitField is what a form's schema says of one field.
type elicitField struct {
	Type string            `json:"type"`
	Enum []json.RawMessage `json:"enum"`
}

// Fits reports whether a answers e: a form's accept with content of fields
// e names, each of its type and among its choices, every required field
// given; anything else without content. It fails with an *InvalidError for
// content.
func (a MCPElicitAnswer) Fits(e MCPElicitation) error {
	if a.Action != ElicitAccept || e.Mode != ElicitForm {
		return nil
	}

	var (
		schema struct {
			Properties map[string]elicitField `json:"properties"`
			Required   []string               `json:"required"`
		}
		content map[string]json.RawMessage
	)

	if json.Unmarshal(e.Fields, &schema) != nil || json.Unmarshal(a.Content, &content) != nil {
		return &InvalidError{Field: "content", Reason: "must be a JSON object of the form's fields"}
	}

	if i := slices.IndexFunc(schema.Required, func(name string) bool { _, ok := content[name]; return !ok }); i >= 0 {
		return &InvalidError{Field: "content", Reason: fmt.Sprintf("must give the field %q", schema.Required[i])}
	}

	for name, value := range content {
		field, ok := schema.Properties[name]
		if !ok || !field.holds(value) {
			return &InvalidError{Field: "content", Reason: fmt.Sprintf("the field %q is not one of the form's, or not of its type", name)}
		}
	}

	return nil
}

// holds reports whether value is of f's type and among its choices.
func (f elicitField) holds(value json.RawMessage) bool {
	var v any
	if json.Unmarshal(value, &v) != nil || len(f.Enum) > 0 && !slices.ContainsFunc(f.Enum, func(c json.RawMessage) bool { return sameJSON(c, value) }) {
		return false
	}

	return f.typed(v)
}

// typed reports whether v, a decoded JSON value, is of f's type.
func (f elicitField) typed(v any) bool {
	switch v := v.(type) {
	case string:
		return f.Type == "string" || f.Type == ""
	case bool:
		return f.Type == "boolean"
	case float64:
		return f.Type == "number" || f.Type == "integer" && v == float64(int64(v))
	case []any:
		return f.Type == "array"
	default:
		return false
	}
}

// sameJSON reports whether a and b are the same JSON value, whatever their
// spacing.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}

	xs, _ := json.Marshal(x)
	ys, _ := json.Marshal(y)

	return bytes.Equal(xs, ys)
}

// MCPElicitationRequested is the payload of mcp.elicitation_requested: an
// MCP server asks the person during one of a task's tool calls. It holds
// no answer. The question closes with mcp.elicitation_closed, or, when the
// server stopped first, with the next tool.finished of its task.
type MCPElicitationRequested struct {
	ID      MCPElicitationID `json:"elicitation_id"`
	Task    TaskID           `json:"task_id"`
	Server  MCPServerName    `json:"server"`
	Mode    MCPElicitMode    `json:"mode"`
	Message UntrustedText    `json:"message"`
	Fields  json.RawMessage  `json:"fields,omitempty"`
	URL     string           `json:"url,omitempty"`
	// ExpiresAt is when the question lapses: with the call that asks.
	ExpiresAt time.Time `json:"expires_at"`
}

// MCPElicitationOutcome says how a question closed.
type MCPElicitationOutcome string

const (
	ElicitationAccepted  MCPElicitationOutcome = "accepted"
	ElicitationDeclined  MCPElicitationOutcome = "declined"
	ElicitationCancelled MCPElicitationOutcome = "cancelled"
	// ElicitationExpired: it lapsed unanswered.
	ElicitationExpired MCPElicitationOutcome = "expired"
	// ElicitationStopped: the task stopped while it waited.
	ElicitationStopped MCPElicitationOutcome = "stopped"
)

// MCPElicitationClosed is the payload of mcp.elicitation_closed. It holds
// how the question closed, never the answer.
type MCPElicitationClosed struct {
	ID      MCPElicitationID      `json:"elicitation_id"`
	Task    TaskID                `json:"task_id"`
	Outcome MCPElicitationOutcome `json:"outcome"`
}

// MCPElicitations is how a person answers what an MCP server asks during
// a call of their bot's.
type MCPElicitations interface {
	// AnswerMCPElicitation gives a to p's waiting question id. The first
	// answer wins: a question that closed, lapsed or is not p's fails as an
	// unknown one does, with ErrNotFound. Content that does not fit the
	// form fails with an *InvalidError for content.
	AnswerMCPElicitation(ctx context.Context, p Principal, id MCPElicitationID, a MCPElicitAnswer) error
}
