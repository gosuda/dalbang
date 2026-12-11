package app

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"math/big"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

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

// escapableText returns random text of at least n bytes that the vault
// accepts, of letters and digits and of the characters that JSON, string
// literals, shell quoting and URLs escape, past ASCII and past the BMP too.
func escapableText(t *testing.T, n int) []byte {
	t.Helper()

	pool := []rune("abcdefghijklmnopqrstuvwxyz0123456789\"\\\n\t' <>&/+%$é한😀")

	var text []byte
	for len(text) < n {
		text = utf8.AppendRune(text, pool[randomInt(t, len(pool))])
	}

	return text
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
		secret := escapableText(t, 8+randomInt(t, 18))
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

// TestScrubber_masksExactlyTheMaskable: a secret the port calls maskable is
// one the scrubber masks, and one it does not is left alone, so a check of
// Maskable, which every use but a fill passes (openForUse, the X settings
// and the tokens X gives), never lets a value through that the scrubber
// would skip.
func TestScrubber_masksExactlyTheMaskable(t *testing.T) {
	for n := range 2 * port.MinMaskedBytes {
		value := rand.Text()[:n]
		secret := port.NewSecret([]byte(value))
		text := []byte("a " + value + " b")

		out, _ := newScrubber([]port.Secret{secret}).scrub(text, len(text))
		if masked := !bytes.Equal(out, text); masked != secret.Maskable() {
			t.Errorf("a secret of %d bytes: the scrubber masks it: %t, Maskable: %t", n, masked, secret.Maskable())
		}
	}
}

// TestCommandVariable_isAlwaysMasked: every command variable the vault
// accepts is one the scrubber masks in whatever encoding a command prints
// it, and every one it refuses is refused as an invalid value, so no command
// gets a value its output would show (Invariant 2).
func TestCommandVariable_isAlwaysMasked(t *testing.T) {
	for i := range 400 {
		value := escapableText(t, 1+randomInt(t, 16))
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

		for _, escape := range escapings {
			if out := s.text(escape(string(value))); out != scrubMask {
				t.Fatalf("the vault accepted %q, and a command that printed it as %q shows %q", value, escape(string(value)), out)
			}
		}
	}
}

// escapings are the ways a serializer or a shell spells a value it prints,
// each without the quotes around it: JSON as Go writes it, with and without
// its HTML escapes, and as Python's json.dumps writes it; a Go string literal
// in ASCII; bash's printf %q in a UTF-8 locale and in the C locale; and URL
// escaping as Go's QueryEscape and
// PathEscape and Python's quote write it.
var escapings = []func(v string) string{
	func(v string) string { b, _ := json.Marshal(v); return unquote(string(b)) },
	func(v string) string {
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		_ = e.Encode(v)

		return unquote(strings.TrimSuffix(b.String(), "\n"))
	},
	pythonJSON,
	func(v string) string { return unquote(strconv.QuoteToASCII(v)) },
	func(v string) string { return shellQuote(v, false) },
	func(v string) string { return shellQuote(v, true) },
	url.QueryEscape,
	url.PathEscape,
	func(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "+", "%20") },
	html.EscapeString,
	func(v string) string { return references(v, "&#x%x;") },
	func(v string) string { return references(v, "&#X%X;") },
	func(v string) string { return references(v, "&#%d;") },
	func(v string) string { return references(v, "&#%07d;") },
	namedReferences,
}

// references is v with every character written as an HTML character
// reference in format, which takes the character's number.
func references(v, format string) string {
	var b strings.Builder
	for _, r := range v {
		fmt.Fprintf(&b, format, r)
	}

	return b.String()
}

// namedReferences is v with each ASCII punctuation character below written
// as the named reference HTML gives it.
func namedReferences(v string) string {
	names := map[rune]string{
		'.': "&period;", ',': "&comma;", '$': "&dollar;", '!': "&excl;", '_': "&lowbar;",
		'/': "&sol;", ':': "&colon;", '=': "&equals;", '@': "&commat;", '`': "&DiacriticalGrave;", '&': "&amp;",
	}

	var b strings.Builder
	for _, r := range v {
		if name, ok := names[r]; ok {
			b.WriteString(name)
		} else {
			b.WriteRune(r)
		}
	}

	return b.String()
}

func unquote(quoted string) string { return quoted[1 : len(quoted)-1] }

// pythonJSON is v as Python's json.dumps writes it, without the quotes: JSON
// with every character past ASCII escaped as \uXXXX, past the BMP as a
// surrogate pair, and <, > and & as they are.
func pythonJSON(v string) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)

	var out strings.Builder
	for _, r := range unquote(strings.TrimSuffix(b.String(), "\n")) {
		if r < utf8.RuneSelf {
			out.WriteRune(r)

			continue
		}

		for _, u := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&out, "\\u%04x", u)
		}
	}

	return out.String()
}

// shellQuote is v as bash's printf %q writes it, without the quotes, in a
// UTF-8 locale or, when cLocale, in the C locale, which prints no byte past
// ASCII: C escapes inside $'...' when v holds a byte bash does not print,
// else a backslash before each space and each character the shell would
// read.
func shellQuote(v string, cLocale bool) string {
	if strings.ContainsFunc(v, func(r rune) bool { return r == '\n' || r == '\t' || cLocale && r >= utf8.RuneSelf }) {
		return cQuote(v, cLocale)
	}

	var b strings.Builder
	for _, r := range v {
		if strings.ContainsRune(" \"'\\|&;()<>!{}*[]?^$`~#", r) {
			b.WriteByte('\\')
		}

		b.WriteRune(r)
	}

	return b.String()
}

// cQuote is v as bash writes it inside $'...': a backslash before a
// backslash or a quote, \n and \t, and, when cLocale, each byte past ASCII
// in octal.
func cQuote(v string, cLocale bool) string {
	var b strings.Builder

	for _, c := range []byte(v) {
		switch {
		case cLocale && c >= utf8.RuneSelf:
			fmt.Fprintf(&b, "\\%03o", c)
		case c == '\n':
			b.WriteString("\\n")
		case c == '\t':
			b.WriteString("\\t")
		case c == '\\' || c == '\'':
			b.WriteString("\\" + string(c))
		default:
			b.WriteByte(c)
		}
	}

	return b.String()
}

// TestScrubber_masksEveryEscaping: whichever way a serializer or a shell
// escapes a value it prints, the value is masked whole, escapes and all, and
// nothing around it changes.
func TestScrubber_masksEveryEscaping(t *testing.T) {
	for range 500 {
		secret := escapableText(t, 8+randomInt(t, 40))
		s := newScrubber([]port.Secret{port.NewSecret(secret)})

		for i, escape := range escapings {
			text := "OUTPUT=" + escape(string(secret)) + ";DONE"
			if out := s.text(text); out != "OUTPUT="+scrubMask+";DONE" {
				t.Fatalf("escaping %d: %q scrubbed to %q, want only the value masked", i, text, out)
			}
		}

		// A browser reads a numeric reference without its semicolon too.
		if text := "<p>" + references(string(secret), "&#x%x") + "</p>"; s.text(text) != "<p>"+scrubMask+"</p>" {
			t.Fatalf("references without semicolons: %q scrubbed to %q", text, s.text(text))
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

// TestCappedBuffer_keepsTheLongestFormWhole: the longest forms a value
// takes, one of the most bytes the vault holds printed in hex with each
// character on a line of its own, with each byte as a \u escape, or with
// each as an HTML character reference of 18 bytes, are masked whole when they start before the cap, so the output shows nothing
// but the filler around them and the mask.
func TestCappedBuffer_keepsTheLongestFormWhole(t *testing.T) {
	secret := []byte(strings.Repeat(rand.Text(), 4096/26+1)[:4096])
	s := newScrubber([]port.Secret{port.NewSecret(secret)})

	var wrapped, escaped, referenced strings.Builder
	for _, c := range hex.EncodeToString(secret) {
		wrapped.WriteString(string(c) + "\r\n")
	}

	for _, c := range secret {
		fmt.Fprintf(&escaped, "\\u%04x", c)
		fmt.Fprintf(&referenced, "&#%015d;", c)
	}

	for _, printed := range []string{wrapped.String(), escaped.String(), referenced.String()} {
		for _, before := range []int{1, 2, 3, 24, len(printed) / 2} {
			b := &cappedBuffer{limit: maxGuestOutput}
			_, _ = b.Write(bytes.Repeat([]byte("."), maxGuestOutput-before))
			_, _ = b.Write([]byte(printed))
			_, _ = b.Write(bytes.Repeat([]byte("."), 4096))

			shown, _, _ := strings.Cut(b.text(s), "\n[")
			if rest := strings.Trim(strings.ReplaceAll(shown, scrubMask, ""), "."); rest != "" {
				t.Fatalf("value %d bytes before the cap: the output shows %q of it", before, rest)
			}
		}
	}
}
