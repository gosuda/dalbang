package port_test

import (
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

type openArgs struct {
	URL string `json:"url"`
}

func (openArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}},"required":["url"],"additionalProperties":false}`)
}

func (a openArgs) Validate() error {
	if !strings.HasPrefix(a.URL, "https://") {
		return &port.InvalidError{Field: "url", Reason: "must be an https URL"}
	}

	return nil
}

// TestTool_decodeIsStrict: a tool runs only on arguments its type and
// schema describe. A field the type lacks, a second value smuggled after
// the object, or a null that decodes to the zero value must each come back
// to the model as invalid arguments, never reach the tool half read.
func TestTool_decodeIsStrict(t *testing.T) {
	open := port.Tool[openArgs]{Name: "open", Description: "Open a page.", Effect: port.EffectRead, Untrusted: true}

	cases := []struct {
		name  string
		args  string
		field string
	}{
		{"valid", `{"url":"https://example.com"}`, ""},
		{"valid after whitespace", "\n\t {\"url\":\"https://example.com\"}", ""},
		{"unknown field", `{"url":"https://example.com","method":"POST"}`, "arguments"},
		{"second object", `{"url":"https://example.com"} {"url":"https://evil.example"}`, "arguments"},
		{"null", "null", "arguments"},
		{"array", `[{"url":"https://example.com"}]`, "arguments"},
		{"not JSON", `{"url":`, "arguments"},
		{"wrong type", `{"url":42}`, "arguments"},
		{"fails Validate", `{"url":"http://example.com"}`, "url"},
	}

	for _, tc := range cases {
		got, err := open.Decode(json.RawMessage(tc.args))
		if field := rejectedField(t, err); field != tc.field {
			t.Errorf("%s: rejected field %q (%v), want %q", tc.name, field, err, tc.field)
		}

		if err != nil && got != (openArgs{}) {
			t.Errorf("%s: Decode returned %+v with its error, want the zero value", tc.name, got)
		}
	}
}

// TestCallDigest_textRefusesWrongShape: events carry digests as text, and a
// truncated or garbled digest read back from the log must not become a
// digest that some other call could match.
func TestCallDigest_textRefusesWrongShape(t *testing.T) {
	var d port.CallDigest
	copy(d[:], rand.Text())

	text, err := d.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText: %v", err)
	}

	for _, bad := range []string{"", string(text[:62]), string(text) + "00", "zz" + string(text[2:])} {
		var got port.CallDigest
		if err := got.UnmarshalText([]byte(bad)); err == nil {
			t.Errorf("UnmarshalText(%q) = %x, want an error", bad, got)
		}
	}

	var back port.CallDigest
	if err := back.UnmarshalText(text); err != nil || back != d {
		t.Errorf("UnmarshalText(%s) = %x, %v; want %x", text, back, err, d)
	}
}
