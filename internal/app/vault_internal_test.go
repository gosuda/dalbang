package app

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/url"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"gosuda.org/dalbang/internal/port"
)

func identity(t *testing.T) *age.HybridIdentity {
	t.Helper()

	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}

	return id
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()

	b := make([]byte, n)
	_, _ = rand.Read(b)

	return b
}

func randomInt(t *testing.T, n int) int {
	t.Helper()

	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		t.Fatal(err)
	}

	return int(v.Int64())
}

// TestSealValues_opensOnlyWithItsKey: for random values of every shape,
// what sealValues stores is an age file that holds no value, opens with the
// owner's key to exactly the values, and does not open with another key.
func TestSealValues_opensOnlyWithItsKey(t *testing.T) {
	owner, other := identity(t), identity(t)

	for range 50 {
		want := map[port.VaultField][]byte{}
		values := port.VaultValues{}

		for _, f := range port.VaultCard.Fields()[:1+randomInt(t, 5)] {
			// Long enough that ciphertext cannot hold one by chance.
			want[f] = randomBytes(t, 16+randomInt(t, 300))
			values[f] = port.NewSecret(want[f])
		}

		sealed, err := sealValues(values, owner)
		if err != nil || sealed.Validate() != nil || slices.ContainsFunc(slices.Collect(maps.Values(want)), func(v []byte) bool { return bytes.Contains(sealed, v) }) {
			t.Fatalf("sealValues = %v; want an age file without the values in plaintext", err)
		}

		wantOpens(t, sealed, owner, want)

		if _, err := openValues(sealed, other); err == nil {
			t.Fatal("another key opened the values")
		}
	}
}

// wantOpens fails the test unless sealed opens with id to want.
func wantOpens(t *testing.T, sealed port.Sealed, id *age.HybridIdentity, want map[port.VaultField][]byte) {
	t.Helper()

	opened, err := openValues(sealed, id)
	if err != nil || len(opened) != len(want) {
		t.Fatalf("openValues = %d values, %v; want %d", len(opened), err, len(want))
	}

	for f, v := range want {
		if !opened[f].Equal(port.NewSecret(v)) {
			t.Errorf("field %s opened to another value", f)
		}
	}
}

// leaks reports whether text gives away secret: in plaintext, reversed, URL
// escaped, or in hex or base64 that decodes to bytes holding it. It decodes
// every run of hex or base64 characters at every alignment, with the text's
// lines joined, so it finds the secret inside a longer encoded text and
// across the line breaks a wrapped one has, and it does not reuse the
// scrubber.
func leaks(text string, secret []byte) bool {
	reversed := slices.Clone(secret)
	slices.Reverse(reversed)

	for _, form := range [][]byte{secret, reversed, []byte(url.QueryEscape(string(secret))), []byte(url.PathEscape(string(secret)))} {
		if strings.Contains(text, string(form)) {
			return true
		}
	}

	joined := strings.NewReplacer("\r", "", "\n", "").Replace(text)
	b64 := strings.NewReplacer("-", "+", "_", "/").Replace(joined)

	return hexText.decodesTo(joined, secret) || base64Text.decodesTo(b64, secret)
}

// textEncoding is an encoding of bytes as text: its alphabet, how many
// characters a whole group takes, and its decoder.
type textEncoding struct {
	alphabet string
	width    int
	decode   func(string) ([]byte, error)
}

var (
	hexText    = textEncoding{"0123456789abcdefABCDEF", 2, hex.DecodeString}
	base64Text = textEncoding{"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/", 4, base64.RawStdEncoding.DecodeString}
)

// decodesTo reports whether some run of text's characters in e's alphabet,
// decoded from any offset within its first group, holds secret.
func (e textEncoding) decodesTo(text string, secret []byte) bool {
	for _, run := range strings.FieldsFunc(text, func(r rune) bool { return !strings.ContainsRune(e.alphabet, r) }) {
		for off := range min(e.width, len(run)) {
			s := run[off:]
			if decoded, err := e.decode(s[:len(s)/e.width*e.width]); err == nil && bytes.Contains(decoded, secret) {
				return true
			}
		}
	}

	return false
}

// encodeAt is one way a command prints a value: an independent list of the
// encodings the scrubber must catch, with lead and trail bytes the encoding
// sees around the value.
var encodeAt = []func(lead, v, trail []byte) string{
	func(lead, v, trail []byte) string { return string(v) },
	func(lead, v, trail []byte) string { r := slices.Clone(v); slices.Reverse(r); return string(r) },
	func(lead, v, trail []byte) string { return hex.EncodeToString(slices.Concat(lead, v, trail)) },
	func(lead, v, trail []byte) string {
		return strings.ToUpper(hex.EncodeToString(slices.Concat(lead, v, trail)))
	},
	func(lead, v, trail []byte) string { return url.QueryEscape(string(v)) },
	func(lead, v, trail []byte) string { return url.PathEscape(string(v)) },
	func(lead, v, trail []byte) string {
		return base64.StdEncoding.EncodeToString(slices.Concat(lead, v, trail))
	},
	func(lead, v, trail []byte) string {
		return base64.RawURLEncoding.EncodeToString(slices.Concat(lead, v, trail))
	},
	func(lead, v, trail []byte) string {
		return base64.URLEncoding.EncodeToString(slices.Concat(lead, v, trail))
	},
	func(lead, v, trail []byte) string {
		return base64.RawStdEncoding.EncodeToString(slices.Concat(lead, v, trail))
	},
	func(lead, v, trail []byte) string {
		return wrapLines(base64.StdEncoding.EncodeToString(slices.Concat(lead, v, trail)), len(lead)+len(v))
	},
	func(lead, v, trail []byte) string {
		return wrapLines(base64.RawURLEncoding.EncodeToString(slices.Concat(lead, v, trail)), len(v))
	},
	func(lead, v, trail []byte) string {
		return wrapLines(hex.EncodeToString(slices.Concat(lead, v, trail)), len(lead)*len(v))
	},
}

// wrapLines breaks s into lines, as base64 and xxd -p print, at a column
// and with LF or CRLF line ends that seed picks: any column from 1 to 76.
func wrapLines(s string, seed int) string {
	column, end := 1+seed*7%76, []string{"\n", "\r\n"}[seed%2]

	var b strings.Builder
	for len(s) > column {
		b.WriteString(s[:column] + end)
		s = s[column:]
	}

	return b.String() + s
}

// TestScrubber_masksEveryEncoding: whatever encoding a command prints a
// value in, with other bytes before and after it inside the encoding and
// other text around it, the scrubbed text gives the value away in none of
// them, and text that holds no value passes unchanged.
func TestScrubber_masksEveryEncoding(t *testing.T) {
	for i := range 2000 {
		secret := []byte(rand.Text()[:8+randomInt(t, 18)])
		s := newScrubber([]port.Secret{port.NewSecret(secret)})

		lead, trail := randomBytes(t, randomInt(t, 5)), []byte("\n")[:randomInt(t, 2)]
		printed := encodeAt[i%len(encodeAt)](lead, secret, trail)
		text := fmt.Sprintf("exit status 0\n%s\n%s done", rand.Text()[:randomInt(t, 20)], printed)

		out, shown := s.scrub([]byte(text), len(text))
		if shown != len(text) || leaks(string(out), secret) {
			t.Fatalf("encoding %d: %q scrubbed to %q, which still holds %q", i%len(encodeAt), text, out, secret)
		}

		plain := "exit status 0\nnothing secret here\n"
		if got, _ := s.scrub([]byte(plain), len(plain)); string(got) != plain {
			t.Fatalf("text without the value changed to %q", got)
		}
	}
}

// TestScrubber_leavesShortValuesAlone: a value too short to mask without
// telling it, such as a security code, changes no output, so a command that
// prints every value it could be learns nothing from the masks.
func TestScrubber_leavesShortValuesAlone(t *testing.T) {
	code := fmt.Sprintf("%03d", randomInt(t, 1000))
	s := newScrubber([]port.Secret{port.NewSecret([]byte(code)), port.NewSecret([]byte("12/30"))})

	var every strings.Builder
	for n := range 1000 {
		fmt.Fprintf(&every, "%03d %02d/%02d\n", n, n%12+1, n%100)
	}

	if out, _ := s.scrub([]byte(every.String()), every.Len()); string(out) != every.String() {
		t.Error("the output of every short value changed, which tells which one is in the vault")
	}
}

// TestCommandVariable_isAlwaysMasked: every command variable the vault
// accepts is one the scrubber masks in whatever encoding a command prints
// it, and every one it refuses is refused as an invalid value, so no command
// gets a value its output would show (Invariant 2).
func TestCommandVariable_isAlwaysMasked(t *testing.T) {
	for i := range 400 {
		value := []byte(rand.Text()[:1+randomInt(t, 16)])
		in := port.VaultItemInput{
			Name: "API key", Kind: port.VaultCommandVariable, EnvName: "API_KEY",
			Values: port.VaultValues{port.FieldValue: port.NewSecret(value)},
		}

		if err := in.Validate(); err != nil {
			if invalid, ok := errors.AsType[*port.InvalidError](err); !ok || invalid.Field != "values.value" {
				t.Fatalf("a %d-byte value was refused with %v, want invalid values.value", len(value), err)
			}

			continue
		}

		printed := encodeAt[i%len(encodeAt)](nil, value, []byte("\n"))
		s := newScrubber([]port.Secret{port.NewSecret(value)})

		if out, _ := s.scrub([]byte(printed), len(printed)); leaks(string(out), value) {
			t.Fatalf("the vault accepted %q, and a command that printed %q shows it as %q", value, printed, out)
		}
	}
}

// TestCappedBuffer_cutNeverSplitsAValue: when a command prints past the cap
// with a value across it, the output shows no part of the value, wherever
// the value falls.
func TestCappedBuffer_cutNeverSplitsAValue(t *testing.T) {
	secret := []byte(rand.Text())
	s := newScrubber([]port.Secret{port.NewSecret(secret)})

	for at := maxGuestOutput - len(secret) - 2; at <= maxGuestOutput+2; at++ {
		b := &cappedBuffer{limit: maxGuestOutput}
		_, _ = b.Write(bytes.Repeat([]byte("."), at))
		_, _ = b.Write(secret)
		_, _ = b.Write(bytes.Repeat([]byte("."), 4096))

		out := b.text(s)
		shown, _, _ := strings.Cut(out, "\n[")

		if len(shown) > maxGuestOutput+len(scrubMask) || !strings.HasSuffix(out, "bytes of output were cut]") {
			t.Fatalf("value at %d: the output is %d bytes, cut as %q", at, len(shown), out[len(out)-40:])
		}

		for n := 4; n <= len(secret); n++ {
			if strings.Contains(shown, string(secret[:n])) {
				t.Fatalf("value at %d: the output shows %d bytes of it", at, n)
			}
		}
	}
}

// TestCappedBuffer_keepsTheLongestFormWhole: the longest form a value takes,
// one of the most bytes the vault holds printed in hex with each character
// on a line of its own, is masked whole when it starts before the cap, so
// the output shows nothing but the filler around it and the mask.
func TestCappedBuffer_keepsTheLongestFormWhole(t *testing.T) {
	secret := []byte(strings.Repeat(rand.Text(), 4096/26+1)[:4096])
	s := newScrubber([]port.Secret{port.NewSecret(secret)})

	var printed strings.Builder
	for _, c := range hex.EncodeToString(secret) {
		printed.WriteString(string(c) + "\r\n")
	}

	for _, before := range []int{1, 2, 3, 24, printed.Len() / 2} {
		b := &cappedBuffer{limit: maxGuestOutput}
		_, _ = b.Write(bytes.Repeat([]byte("."), maxGuestOutput-before))
		_, _ = b.Write([]byte(printed.String()))
		_, _ = b.Write(bytes.Repeat([]byte("."), 4096))

		shown, _, _ := strings.Cut(b.text(s), "\n[")
		if rest := strings.Trim(strings.ReplaceAll(shown, scrubMask, ""), "."); rest != "" {
			t.Fatalf("value %d bytes before the cap: the output shows %q of it", before, rest)
		}
	}
}
