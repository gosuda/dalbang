package port_test

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	mathrand "math/rand/v2"
	"strings"
	"testing"
	"unicode"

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

type nestedArgs struct {
	URL    string            `json:"url"`
	Fields map[string]string `json:"fields"`
	Steps  []struct {
		Name string `json:"name"`
	} `json:"steps"`
}

func (nestedArgs) JSONSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }

func (nestedArgs) Validate() error { return nil }

// randomCase spells name with each letter in a random case.
func randomCase(r *mathrand.Rand, name string) string {
	b := []byte(name)
	for i := range b {
		if r.IntN(3) == 0 {
			b[i] = byte(unicode.ToUpper(rune(b[i])))
		}
	}

	return string(b)
}

// randomObject writes an object of 1 to 4 members whose names come from
// pool in random case, with values from value, and reports whether two of
// its names are the same but for case: the oracle, kept as the object is
// built rather than read back from the JSON.
func randomObject(r *mathrand.Rand, b *strings.Builder, pool []string, value func(name string) bool) bool {
	seen := map[string]bool{}
	repeated := false

	b.WriteByte('{')

	for i := range 1 + r.IntN(4) {
		name := pool[r.IntN(len(pool))]
		repeated = repeated || seen[name]
		seen[name] = true

		if i > 0 {
			b.WriteByte(',')
		}

		fmt.Fprintf(b, "%q:", randomCase(r, name))
		repeated = value(name) || repeated
	}

	b.WriteByte('}')

	return repeated
}

// TestTool_decodeRefusesRepeatedMembers: arguments that name a member twice,
// in any case and at any depth, never decode. The decoder keeps the last of
// them while Auto Review reads the raw JSON and may take the first, so the
// value that runs would differ from the one reviewed.
func TestTool_decodeRefusesRepeatedMembers(t *testing.T) {
	tool := port.Tool[nestedArgs]{Name: "nested", Effect: port.EffectWrite}
	r := mathrand.New(mathrand.NewPCG(3, 4))

	for range 3000 {
		var b strings.Builder

		repeated := randomObject(r, &b, []string{"url", "fields", "steps"}, func(name string) bool {
			switch name {
			case "fields":
				return randomObject(r, &b, []string{"password", "user"}, func(string) bool { b.WriteString(`"x"`); return false })
			case "steps":
				b.WriteByte('[')
				defer b.WriteByte(']')

				return randomObject(r, &b, []string{"name"}, func(string) bool { b.WriteString(`"s"`); return false })
			default:
				b.WriteString(`"https://example.com"`)

				return false
			}
		})

		_, err := tool.Decode(json.RawMessage(b.String()))
		if field := rejectedField(t, err); (field == "arguments") != repeated {
			t.Fatalf("Decode(%s) = %v, want refused %v", b.String(), err, repeated)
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
