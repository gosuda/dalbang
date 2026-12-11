package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/hex"
	"html"
	"maps"
	"slices"
	"strconv"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

// scrubMask stands where a vault value was.
const scrubMask = "[secret]"

// scrubMargin is the longest form a vault value of 4 KiB takes, each byte as
// eighteen bytes: an HTML character reference as long as &DiacriticalGrave;,
// the longest that stands for an ASCII character. A capture keeps this much
// past its cap, so a value that starts before the cap is whole when the
// scrub looks for it.
const scrubMargin = maxReferenceBytes * 4096

// scrubber masks the account's vault values in what a tool returns to the
// model (Invariant 1): each value as it is, reversed, or with its spaces as
// plus signs, the literal forms, spelled as they are or with escapes, the
// backslash escapes of JSON, string literals and shell quoting, the
// percent escapes of URLs or the character references of HTML, which a
// Markdown page's renderer and a browser decode too, each in whatever case and for whichever
// characters the writer chose; and in hex of either case and in standard and URL-safe
// base64 at each of the three byte alignments it can take inside a longer
// encoded text, the encoded forms. Of a base64 form it masks the characters
// the value alone decides, so the value followed or led by other bytes, such
// as the newline echo adds, is caught too. An encoded form is caught wrapped
// into lines as well, at any column, as base64 and xxd -p print it: one LF or
// CRLF may stand between any two of its characters.
//
// shortcut: a value shorter than port.MinMaskedBytes, which only a page fill
// uses, is not masked, since its mask would reveal it. A fill of one holds
// back what the browser shows of the tab it was filled into instead (tabHolds).
type scrubber struct {
	literal, encoded [][]byte
}

func newScrubber(values []port.Secret) scrubber {
	var s scrubber

	for _, v := range values {
		_ = v.Use(func(v []byte) error {
			if len(v) >= port.MinMaskedBytes {
				literal, encoded := encodings(v)
				s.literal, s.encoded = append(s.literal, literal...), append(s.encoded, encoded...)
			}

			return nil
		})
	}

	short := func(n []byte) bool { return len(n) < port.MinMaskedBytes }
	s.literal, s.encoded = slices.DeleteFunc(s.literal, short), slices.DeleteFunc(s.encoded, short)

	return s
}

// empty reports whether s masks nothing.
func (s scrubber) empty() bool { return len(s.literal)+len(s.encoded) == 0 }

// encodings returns v's literal forms, and its encoded forms, whose
// alphabets hold no line break.
func encodings(v []byte) (literal, encoded [][]byte) {
	reversed := slices.Clone(v)
	slices.Reverse(reversed)

	literal = [][]byte{slices.Clone(v), reversed, bytes.ReplaceAll(v, []byte(" "), []byte("+"))}
	encoded = [][]byte{[]byte(hex.EncodeToString(v)), bytes.ToUpper([]byte(hex.EncodeToString(v)))}

	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for lead := range 3 {
			encoded = append(encoded, alignedBase64(enc, v, lead))
		}
	}

	return literal, encoded
}

// alignedBase64 returns the characters of v's encoding that v alone decides
// when lead other bytes come before it.
func alignedBase64(enc *base64.Encoding, v []byte, lead int) []byte {
	padded := append(make([]byte, lead), v...)
	encoded := enc.AppendEncode(nil, padded)
	first := (8*lead + 5) / 6
	last := 8 * (lead + len(v)) / 6

	if first >= last {
		return nil
	}

	return encoded[first:last]
}

// scrub masks every value in raw and cuts the result at limit bytes of raw,
// moving the cut back to the start of a character it would split, and then
// to the start of a value it would split. It returns how many bytes of raw
// the result shows. A cut of what a tool returns is this one, so no cut
// ever shows part of a value; raw must hold scrubMargin bytes past limit,
// or end there, for a value that starts before limit to be whole in it.
func (s scrubber) scrub(raw []byte, limit int) ([]byte, int) {
	spans := s.spans(raw)
	end := cutAt(raw, limit, spans)

	var out []byte

	at := 0
	for _, sp := range spans {
		if sp[0] >= end {
			break
		}

		out = append(append(out, raw[at:sp[0]]...), scrubMask...)
		at = sp[1]
	}

	return append(out, raw[at:end]...), end
}

// maskCut returns text with every value masked, and at most limit bytes of
// it, cut where scrub cuts. When cut says the service cut text at its end,
// it keeps nothing within scrubMargin of that end, where a value the service
// split could stand, so a part of such a value is never shown.
func (s scrubber) maskCut(text string, limit int, cut bool) string {
	if cut {
		limit = min(limit, max(0, len(text)-scrubMargin))
	}

	masked, _ := s.scrub([]byte(text), limit)

	return string(masked)
}

// cutAt returns where scrub cuts raw at limit: at limit, back at the start
// of a character it would split, then back at the start of a value it would
// split, of those in spans.
func cutAt(raw []byte, limit int, spans [][2]int) int {
	if len(raw) <= limit {
		return len(raw)
	}

	end := limit
	for back := 0; back < utf8.UTFMax-1 && end > 0 && !utf8.RuneStart(raw[end]); back++ {
		end--
	}

	for _, sp := range spans {
		if sp[0] < end && end < sp[1] {
			end = sp[0]
		}
	}

	return end
}

// text returns t with every value masked.
func (s scrubber) text(t string) string {
	out, _ := s.scrub([]byte(t), len(t))

	return string(out)
}

// card returns c with every value masked in what it shows. A rule it offers
// whose target holds a value is dropped rather than masked: the masked rule
// would cover no call.
func (s scrubber) card(c port.ApprovalCard) port.ApprovalCard {
	c.Action, c.Target = s.text(c.Action), s.text(c.Target)

	if c.Review != nil {
		review := *c.Review
		review.Reason = s.text(review.Reason)
		c.Review = &review
	}

	if c.Scope != nil && s.text(c.Scope.Target.Value) != c.Scope.Target.Value {
		c.Scope = nil
	}

	return c
}

// spans returns where the values stand in raw, as disjoint [start, end)
// ranges in order: overlapping and touching matches merge into one. A
// literal form spelled with escapes spans them whole, and an encoded form
// wrapped into lines spans its line breaks.
func (s scrubber) spans(raw []byte) [][2]int {
	spans := appendSpans(nil, raw, func(first, last int) [2]int { return [2]int{first, last + 1} }, s.literal)

	for _, escape := range []func([]byte) ([]byte, int){backslashEscape, percentEscape, htmlReference} {
		text, from := unescape(raw, escape)
		spans = appendSpans(spans, text, func(first, last int) [2]int { return [2]int{from[first][0], from[last][1]} }, s.literal)
	}

	unwrapped, at := unwrap(raw)
	spans = appendSpans(spans, unwrapped, func(first, last int) [2]int { return [2]int{at[first], at[last] + 1} }, s.encoded)

	slices.SortFunc(spans, func(a, b [2]int) int { return cmp.Compare(a[0], b[0]) })

	var merged [][2]int
	for _, sp := range spans {
		if last := len(merged) - 1; last >= 0 && sp[0] <= merged[last][1] {
			merged[last][1] = max(merged[last][1], sp[1])

			continue
		}

		merged = append(merged, sp)
	}

	return merged
}

// appendSpans appends to spans where each needle stands in text, as ranges
// of raw, where the bytes first to last of text stand at rawSpan(first,
// last).
func appendSpans(spans [][2]int, text []byte, rawSpan func(first, last int) [2]int, needles [][]byte) [][2]int {
	for _, n := range needles {
		for from := 0; ; {
			i := bytes.Index(text[from:], n)
			if i < 0 {
				break
			}

			first := from + i
			spans = append(spans, rawSpan(first, first+len(n)-1))
			from = first + 1
		}
	}

	return spans
}

// unwrap returns raw without the line breaks that wrap an encoded text, and
// where in raw each byte it keeps stands. A wrap is one LF or CRLF that
// follows no other line break, so a value wrapped into lines takes at most
// three times its length in raw, which scrubMargin counts on.
func unwrap(raw []byte) ([]byte, []int) {
	text, at := make([]byte, 0, len(raw)), make([]int, 0, len(raw))

	for i := 0; i < len(raw); i++ {
		afterBreak := i > 0 && raw[i-1] == '\n'

		switch {
		case raw[i] == '\n' && !afterBreak:
			continue
		case raw[i] == '\r' && !afterBreak && i+1 < len(raw) && raw[i+1] == '\n':
			i++

			continue
		}

		text, at = append(text, raw[i]), append(at, i)
	}

	return text, at
}

// unescape returns raw with each escape that escape reads at its start
// decoded, and the range of raw each byte it returns comes from: an escape
// that stands for several bytes gives each of them its whole range.
func unescape(raw []byte, escape func([]byte) ([]byte, int)) ([]byte, [][2]int) {
	text, from := make([]byte, 0, len(raw)), make([][2]int, 0, len(raw))

	for i := 0; i < len(raw); {
		decoded, n := escape(raw[i:])
		for _, b := range decoded {
			text, from = append(text, b), append(from, [2]int{i, i + n})
		}

		i += n
	}

	return text, from
}

// backslashEscape returns what the backslash escape at the start of s stands
// for and its length: \b, \f, \n, \r or \t; \uXXXX, or two for a surrogate
// pair; \UXXXXXXXX of a character past the BMP; \NNN in octal, of one byte,
// as bash's printf %q writes a byte past ASCII in the C locale; or a
// backslash before an ASCII space, punctuation or symbol, which stands for
// that character, as JSON, string literals and shell quoting write them. A
// byte that starts no escape stands for itself. No escape is longer than six
// bytes for each byte it stands for, which scrubMargin counts on.
func backslashEscape(s []byte) ([]byte, int) {
	if len(s) < 2 || s[0] != '\\' {
		return s[:1], 1
	}

	if r, n := escapedRune(s); n > 0 {
		return utf8.AppendRune(nil, r), n
	}

	if i := bytes.IndexByte([]byte("bfnrt"), s[1]); i >= 0 {
		return []byte{"\b\f\n\r\t"[i]}, 2
	}

	if b, ok := octalByte(s[1:]); ok {
		return []byte{b}, 4
	}

	if quotable(s[1]) {
		return s[1:2], 2
	}

	return s[:1], 1
}

// octalByte reads the three octal digits at the start of s as a byte.
func octalByte(s []byte) (byte, bool) {
	if len(s) < 3 {
		return 0, false
	}

	b, err := strconv.ParseUint(string(s[:3]), 8, 8)

	return byte(b), err == nil
}

// quotable reports whether a backslash before c stands for c: c is an ASCII
// space, punctuation or symbol.
func quotable(c byte) bool {
	return c == ' ' || c < utf8.RuneSelf && (unicode.IsPunct(rune(c)) || unicode.IsSymbol(rune(c)))
}

// escapedRune returns the character that the \u or \U escape at the start of
// s stands for and the escape's length, or a length of 0 when it is no such
// escape. A \U escape spells only a character no \u escape can.
func escapedRune(s []byte) (rune, int) {
	switch s[1] {
	case 'u':
		return utf16Escape(s)
	case 'U':
		if r, ok := hexRune(s[2:], 8); ok && r > 0xFFFF {
			return r, 10
		}
	}

	return 0, 0
}

// utf16Escape returns the character that \uXXXX at the start of s stands
// for, or a surrogate pair of two, and the escape's length, or a length of 0
// for a lone surrogate.
func utf16Escape(s []byte) (rune, int) {
	r, ok := hexRune(s[2:], 4)

	switch {
	case !ok:
		return 0, 0
	case !utf16.IsSurrogate(r):
		return r, 6
	case !bytes.HasPrefix(s[6:], []byte("\\u")):
		return 0, 0
	}

	low, ok := hexRune(s[8:], 4)
	if pair := utf16.DecodeRune(r, low); ok && pair != unicode.ReplacementChar {
		return pair, 12
	}

	return 0, 0
}

// hexRune reads the n hex digits at the start of s as a character.
func hexRune(s []byte, n int) (rune, bool) {
	if len(s) < n {
		return 0, false
	}

	v, err := strconv.ParseUint(string(s[:n]), 16, 32)
	if err != nil || v > unicode.MaxRune {
		return 0, false
	}

	return rune(v), true
}

// percentEscape returns the byte the percent escape %XX at the start of s
// stands for, in either case, and its length. A byte that starts no escape
// stands for itself.
func percentEscape(s []byte) ([]byte, int) {
	if len(s) >= 3 && s[0] == '%' {
		if b, err := hex.DecodeString(string(s[1:3])); err == nil {
			return b, 3
		}
	}

	return s[:1], 1
}

// maxReferenceBytes is the length of &DiacriticalGrave;, the longest HTML
// character reference of one ASCII character.
const maxReferenceBytes = len("&DiacriticalGrave;")

// htmlReference returns what the HTML character reference at the start of s
// stands for and its length: &#NNN; in decimal or &#xHHH; in hex, of either
// case, the semicolon left out as a browser allows, or a named one such as
// &period;. A byte that starts no reference stands for itself.
func htmlReference(s []byte) ([]byte, int) {
	if s[0] != '&' {
		return s[:1], 1
	}

	if r, n := numericReference(s); n > 0 {
		return utf8.AppendRune(nil, r), n
	}

	if end := bytes.IndexByte(s[:min(len(s), maxNamedReference)], ';'); end > 1 {
		ref := string(s[:end+1])
		if decoded := html.UnescapeString(ref); decoded != ref {
			return []byte(decoded), end + 1
		}
	}

	return s[:1], 1
}

// maxNamedReference is the length of the longest named reference HTML has,
// &CounterClockwiseContourIntegral;.
const maxNamedReference = len("&CounterClockwiseContourIntegral;")

// numericReference reads &#NNN or &#xHHH at the start of s, with its
// semicolon when one follows, and returns the character, U+FFFD for a
// number that names none, as a browser shows it, and the length; 0 for no
// reference.
func numericReference(s []byte) (rune, int) {
	if len(s) < 3 || s[1] != '#' {
		return 0, 0
	}

	base, start := rune(10), 2
	if s[2]|0x20 == 'x' {
		base, start = 16, 3
	}

	end := start
	for end < len(s) && digitValue(s[end], base) >= 0 {
		end++
	}

	if end == start {
		return 0, 0
	}

	r := referencedRune(s[start:end], base)
	if end < len(s) && s[end] == ';' {
		end++
	}

	return r, end
}

// referencedRune is the character the digits of a numeric reference name.
func referencedRune(digits []byte, base rune) rune {
	var r rune

	for _, d := range digits {
		if r = r*base + digitValue(d, base); r > unicode.MaxRune {
			return unicode.ReplacementChar
		}
	}

	if r == 0 {
		return unicode.ReplacementChar
	}

	return r
}

// digitValue is the value of the digit b in base 10 or 16, -1 for none.
func digitValue(b byte, base rune) rune {
	switch {
	case '0' <= b && b <= '9':
		return rune(b - '0')
	case base == 16 && 'a' <= b|0x20 && b|0x20 <= 'f':
		return rune(b|0x20-'a') + 10
	default:
		return -1
	}
}

// scrubber returns the scrubber of the task owner's secrets, as
// agent.scrubberOf does.
func (env *taskEnv) scrubber(ctx context.Context) (scrubber, error) {
	return env.r.a.scrubberOf(ctx, env.owner)
}

// scrubberOf returns the scrubber of owner's secrets, read in a transaction
// of its own, as keyring.ownerScrubber does.
func (a *agent) scrubberOf(ctx context.Context, owner port.AccountID) (scrubber, error) {
	var s scrubber

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		s, err = a.keys.ownerScrubber(ctx, tx, owner)

		return err
	})

	return s, err
}

// ownerScrubber returns the scrubber of owner's secrets, as secretsOf finds
// them, and of the deployment's own. A server without a vault has only the
// deployment's to scrub.
func (k keyring) ownerScrubber(ctx context.Context, tx port.RepoTx, owner port.AccountID) (scrubber, error) {
	if k.server == nil {
		return newScrubber(k.deployed()), nil
	}

	values, err := k.secretsOf(ctx, tx, owner)

	return newScrubber(append(values, k.deployed()...)), err
}

// secretsOf returns owner's secrets: the values of every vault item of
// owner's and of every value that left owner's vault, since a guest file or
// process may still hold a copy, and the tokens and client secret of each
// OAuth sign-in to an MCP server of owner's, those a sign-in replaced or
// dropped among the values that left the vault, since a call in flight or
// the server may still send them back.
func (k keyring) secretsOf(ctx context.Context, tx port.RepoTx, owner port.AccountID) ([]port.Secret, error) {
	sealed, servers, err := ownerSealed(ctx, tx, owner)
	if err != nil || len(sealed)+len(servers) == 0 {
		return nil, err
	}

	key, err := k.account(ctx, tx, owner)
	if err != nil {
		return nil, err
	}

	var values []port.Secret

	for _, s := range sealed {
		opened, err := openValues(s, key)
		if err != nil {
			return nil, err
		}

		values = slices.AppendSeq(values, maps.Values(opened))
	}

	for _, rec := range servers {
		secrets, err := grantSecrets(rec.OAuth, key)
		if err != nil {
			return nil, err
		}

		values = append(values, secrets...)
	}

	return values, nil
}

// ownerSealed returns the sealed values of owner's vault items and of
// those that left it, and owner's MCP servers.
func ownerSealed(ctx context.Context, tx port.RepoTx, owner port.AccountID) ([]port.Sealed, []port.MCPServerRecord, error) {
	recs, err := tx.VaultItems(ctx, owner)
	if err != nil {
		return nil, nil, err
	}

	sealed, err := tx.RetiredVaultValues(ctx, owner)
	if err != nil {
		return nil, nil, err
	}

	for _, rec := range recs {
		sealed = append(sealed, rec.Values)
	}

	servers, err := tx.MCPServers(ctx, owner)

	return sealed, servers, err
}

// scrubResult returns what a call that ran returns to the model, res or,
// when it failed with runErr, the failure, with the vault values in its
// text masked.
func (env *taskEnv) scrubResult(ctx context.Context, res toolResult, runErr error) (toolResult, error) {
	if runErr != nil {
		res = toolResult{parts: []port.Part{port.TextPart{Text: runErr.Error()}}, bytes: int64(len(runErr.Error())), failed: true}
	}

	s, err := env.scrubber(ctx)
	if err != nil || s.empty() {
		return res, err
	}

	parts := slices.Clone(res.parts)
	for i, p := range parts {
		if t, ok := p.(port.TextPart); ok {
			text, _ := s.scrub([]byte(t.Text), len(t.Text))
			res.bytes += int64(len(text) - len(t.Text))
			parts[i] = port.TextPart{Text: string(text)}
		}
	}

	res.parts = parts

	return res, nil
}
