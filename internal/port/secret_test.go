package port_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// leakForms are the ways a value commonly shows up when it leaks: as is, in
// hex and base64 of each alphabet, and as Go prints a byte slice. The oracle
// knows nothing of how Secret masks itself.
func leakForms(value []byte) []string {
	return []string{
		string(value),
		hex.EncodeToString(value),
		strings.ToUpper(hex.EncodeToString(value)),
		base64.StdEncoding.EncodeToString(value),
		base64.RawStdEncoding.EncodeToString(value),
		base64.URLEncoding.EncodeToString(value),
		base64.RawURLEncoding.EncodeToString(value),
		strings.Trim(fmt.Sprint([]byte(value)), "[]"),
		fmt.Sprintf("%#v", value),
	}
}

func leaks(t *testing.T, what, out string, value []byte) {
	t.Helper()

	for _, form := range leakForms(value) {
		if strings.Contains(out, form) {
			t.Errorf("%s shows the secret as %q: %q", what, form, out)
		}
	}
}

// holder carries a Secret in an exported and in an unexported field, as a
// struct that a printer reflects into would.
type holder struct {
	Name   string
	Value  port.Secret
	hidden port.Secret
	Spec   port.ExecSpec
}

// TestSecret_neverEncoded: no printer, logger or encoder shows a Secret's
// value, alone or inside other values, and the JSON and gob encoders refuse
// it (Invariant 1).
func TestSecret_neverEncoded(t *testing.T) {
	value := []byte(rand.Text())
	s := port.NewSecret(value)
	h := holder{Name: "login", Value: s, hidden: s, Spec: port.ExecSpec{Secrets: []port.SecretVar{{Name: "API_KEY", Value: s}}}}
	targets := map[string]any{"secret": s, "pointer": &s, "holder": h, "holder pointer": &h, "slice": []port.Secret{s}, "map": map[string]port.Secret{"k": s}}

	for name, v := range targets {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%T"} {
			leaks(t, fmt.Sprintf("%s printed with %s", name, verb), fmt.Sprintf(verb, v), value)
		}

		for _, newHandler := range []func(*bytes.Buffer) slog.Handler{
			func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
			func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
		} {
			var out bytes.Buffer
			slog.New(newHandler(&out)).Info("value", "v", v)
			leaks(t, name+" logged", out.String(), value)
		}

		if out, err := json.Marshal(v); err == nil {
			t.Errorf("json.Marshal of %s succeeded: %s", name, out)
		}

		var out bytes.Buffer
		if err := port.WriteJSON(&out, v); err == nil {
			t.Errorf("WriteJSON of %s succeeded: %s", name, out.String())
		}
		leaks(t, name+" through WriteJSON", out.String(), value)

		out.Reset()
		err := gob.NewEncoder(&out).Encode(v)
		leaks(t, name+" through gob", out.String(), value)
		if name == "secret" && err == nil {
			t.Error("gob encoded a secret")
		}
	}
}

// TestSecret_decodesAndUses: a JSON string decodes into a Secret whose Use
// sees the value, a copy that Use wipes when its function returns, and
// Equal compares values.
func TestSecret_decodesAndUses(t *testing.T) {
	value := rand.Text()

	var in struct {
		Password port.Secret `json:"password"`
	}
	if err := json.Unmarshal([]byte(`{"password":"`+value+`"}`), &in); err != nil {
		t.Fatal(err)
	}

	var kept []byte
	if err := in.Password.Use(func(v []byte) error {
		if string(v) != value {
			t.Errorf("Use saw %q, want the decoded value", v)
		}
		kept = v

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(kept), value) {
		t.Error("the slice Use gave out still holds the value after Use returned")
	}

	if !in.Password.Equal(port.NewSecret([]byte(value))) || in.Password.Equal(port.NewSecret([]byte(value+"x"))) {
		t.Error("Equal does not compare values")
	}
}

// TestSecret_decodesOnlyStrings: null decodes to the empty Secret, and any
// other JSON but a string is refused without being quoted.
func TestSecret_decodesOnlyStrings(t *testing.T) {
	var empty port.Secret
	if err := json.Unmarshal([]byte("null"), &empty); err != nil || !empty.IsZero() {
		t.Errorf("null decoded to a non-empty secret (%v)", err)
	}

	if err := json.Unmarshal([]byte("42"), &empty); err == nil || strings.Contains(err.Error(), "42") {
		t.Errorf("a number decoded into a secret, or its error quotes it: %v", err)
	}
}
