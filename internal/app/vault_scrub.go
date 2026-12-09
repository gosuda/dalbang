package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/hex"
	"maps"
	"net/url"
	"slices"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

// scrubMask stands where a vault value was.
const scrubMask = "[secret]"

// scrubMargin is the longest form a vault value of 4 KiB takes: hex wrapped
// after every character with CRLF line ends, each byte as six bytes. A
// capture keeps this much past its cap, so a value that starts before the
// cap is whole when the scrub looks for it.
const scrubMargin = 6 * 4096

// scrubber masks the account's vault values in what a tool returns to the
// model (Invariant 1): each value as it is, reversed and URL-escaped, the
// literal forms; and in hex of either case and in standard and URL-safe
// base64 at each of the three byte alignments it can take inside a longer
// encoded text, the encoded forms. Of a base64 form it masks the characters
// the value alone decides, so the value followed or led by other bytes, such
// as the newline echo adds, is caught too. An encoded form is caught wrapped
// into lines as well, at any column, as base64 and xxd -p print it: one LF or
// CRLF may stand between any two of its characters.
//
// shortcut: a value shorter than port.MinMaskedBytes, which only a page fill
// uses, is not masked, since its mask would reveal it.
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

	literal = [][]byte{slices.Clone(v), reversed, []byte(url.QueryEscape(string(v))), []byte(url.PathEscape(string(v)))}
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
// ranges in order: overlapping and touching matches merge into one. An
// encoded form wrapped into lines spans its line breaks.
func (s scrubber) spans(raw []byte) [][2]int {
	spans := appendSpans(nil, raw, func(i int) int { return i }, s.literal)

	unwrapped, at := unwrap(raw)
	spans = appendSpans(spans, unwrapped, func(i int) int { return at[i] }, s.encoded)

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
// of raw, where the byte i of text stands at rawAt(i).
func appendSpans(spans [][2]int, text []byte, rawAt func(int) int, needles [][]byte) [][2]int {
	for _, n := range needles {
		for from := 0; ; {
			i := bytes.Index(text[from:], n)
			if i < 0 {
				break
			}

			first := from + i
			spans = append(spans, [2]int{rawAt(first), rawAt(first+len(n)-1) + 1})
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

// scrubber returns the scrubber of the values of every vault item of the
// task's owner, and of every value that left the owner's vault, since a
// guest file or process may still hold a copy. An account without either,
// or a server without a vault, has nothing to scrub.
func (env *taskEnv) scrubber(ctx context.Context) (scrubber, error) {
	keys := env.r.a.keys
	if keys.server == nil {
		return scrubber{}, nil
	}

	var values []port.Secret

	err := env.r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		recs, err := tx.VaultItems(ctx, env.owner)
		if err != nil {
			return err
		}

		sealed, err := tx.RetiredVaultValues(ctx, env.owner)
		if err != nil || len(recs)+len(sealed) == 0 {
			return err
		}

		for _, rec := range recs {
			sealed = append(sealed, rec.Values)
		}

		key, err := keys.account(ctx, tx, env.owner)
		if err != nil {
			return err
		}

		for _, s := range sealed {
			opened, err := openValues(s, key)
			if err != nil {
				return err
			}

			values = slices.AppendSeq(values, maps.Values(opened))
		}

		return nil
	})

	return newScrubber(values), err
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
