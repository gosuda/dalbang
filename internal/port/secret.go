package port

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
)

// Secret holds a value the model must never see: a vault value, or a value
// a person typed into a Secure Form (Invariant 1). It never prints, marshals
// or logs its value: fmt, slog, encoding/json and encoding/gob show
// "[secret]" or fail. The value lives only in a closure, which reflection
// cannot open, so even a printer that reflects into a struct holding a
// Secret in an unexported field, under any verb, shows a function address. A Secret
// decodes from a JSON string, the one way a value comes in; only Use lets
// code read it. The zero Secret is empty.
type Secret struct {
	value func() []byte
}

const secretMask = "[secret]"

var errSecretMarshal = errors.New("a secret is never encoded")

// NewSecret returns a Secret holding a copy of value.
func NewSecret(value []byte) Secret {
	if len(value) == 0 {
		return Secret{}
	}

	held := append([]byte(nil), value...)

	return Secret{value: func() []byte { return held }}
}

// IsZero reports whether s is empty.
func (s Secret) IsZero() bool {
	return s.value == nil
}

// Maskable reports whether the scrubber can mask s: it holds at least
// MinMaskedBytes. A mask on a shorter value would tell it, so the scrubber
// leaves it alone, and the zero Secret holds none.
func (s Secret) Maskable() bool {
	return len(s.bytes()) >= MinMaskedBytes
}

// bytes returns the held value itself, nil for the zero Secret; callers
// never change or keep it.
func (s Secret) bytes() []byte {
	if s.value == nil {
		return nil
	}

	return s.value()
}

// Use calls fn with a copy of the value and wipes the copy when fn returns,
// so the plaintext lives no longer than the one use that needs it: a seal,
// a fill or an injection into a command's environment. fn must not keep the
// slice.
func (s Secret) Use(fn func(value []byte) error) error {
	value := append([]byte(nil), s.bytes()...)
	defer clear(value)

	return fn(value)
}

// Equal reports whether s and o hold the same value, in time that does not
// depend on where they differ.
func (s Secret) Equal(o Secret) bool {
	return subtle.ConstantTimeCompare(s.bytes(), o.bytes()) == 1
}

// String returns the mask, never the value.
func (Secret) String() string { return secretMask }

// GoString returns the mask, never the value.
func (Secret) GoString() string { return "port.Secret(" + secretMask + ")" }

// Format prints the mask for every verb, so no verb or flag reaches the
// value.
func (Secret) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(secretMask))
}

// LogValue logs the mask.
func (Secret) LogValue() slog.Value { return slog.StringValue(secretMask) }

// MarshalJSON refuses: a secret never leaves the server in JSON.
func (Secret) MarshalJSON() ([]byte, error) { return nil, errSecretMarshal }

// MarshalText refuses, for the encoders that prefer text.
func (Secret) MarshalText() ([]byte, error) { return nil, errSecretMarshal }

// GobEncode refuses.
func (Secret) GobEncode() ([]byte, error) { return nil, errSecretMarshal }

// UnmarshalJSON decodes a JSON string into s; null leaves s empty.
func (s *Secret) UnmarshalJSON(data []byte) error {
	var value *string
	if err := json.Unmarshal(data, &value); err != nil {
		return errors.New("a secret must be a JSON string")
	}

	if value == nil {
		*s = Secret{}

		return nil
	}

	*s = NewSecret([]byte(*value))

	return nil
}
