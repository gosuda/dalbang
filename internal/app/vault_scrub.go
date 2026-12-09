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

	"gosuda.org/dalbang/internal/port"
)

// scrubMask stands where a vault value was.
const scrubMask = "[secret]"

// scrubMargin is the longest form a vault value of 4 KiB takes: URL-escaped,
// each byte as %XX. A capture keeps this much past its cap, so a value that
// starts before the cap is whole when the scrub looks for it.
const scrubMargin = 3 * 4096

// scrubber masks the account's vault values in what a tool returns to the
// model (Invariant 1): each value as it is, reversed, in hex of either case,
// URL-escaped, and in standard and URL-safe base64 at each of the three byte
// alignments it can take inside a longer encoded text. Of a base64 form it
// masks the characters the value alone decides, so the value followed or led
// by other bytes, such as the newline echo adds, is caught too.
//
// shortcut: base64 a command wraps into lines, as the base64 tool does past
// 76 characters, is not recognized across the line breaks; and a value
// shorter than port.MinMaskedBytes, which only a page fill uses, is not
// masked, since its mask would reveal it.
type scrubber struct {
	needles [][]byte
}

func newScrubber(values []port.Secret) scrubber {
	var s scrubber

	for _, v := range values {
		_ = v.Use(func(v []byte) error {
			if len(v) >= port.MinMaskedBytes {
				s.needles = append(s.needles, encodings(v)...)
			}

			return nil
		})
	}

	s.needles = slices.DeleteFunc(s.needles, func(n []byte) bool { return len(n) < port.MinMaskedBytes })

	return s
}

func encodings(v []byte) [][]byte {
	reversed := slices.Clone(v)
	slices.Reverse(reversed)

	forms := [][]byte{
		slices.Clone(v),
		reversed,
		[]byte(hex.EncodeToString(v)),
		bytes.ToUpper([]byte(hex.EncodeToString(v))),
		[]byte(url.QueryEscape(string(v))),
		[]byte(url.PathEscape(string(v))),
	}

	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for lead := range 3 {
			forms = append(forms, alignedBase64(enc, v, lead))
		}
	}

	return forms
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
// moving the cut back to the start of a value it would split. It returns
// how many bytes of raw the result shows.
func (s scrubber) scrub(raw []byte, limit int) ([]byte, int) {
	spans := s.spans(raw)

	end := len(raw)
	if end > limit {
		end = limit

		for _, sp := range spans {
			if sp[0] < end && end < sp[1] {
				end = sp[0]
			}
		}
	}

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
// ranges in order: overlapping and touching matches merge into one.
func (s scrubber) spans(raw []byte) [][2]int {
	var spans [][2]int

	for _, n := range s.needles {
		for at := 0; ; {
			i := bytes.Index(raw[at:], n)
			if i < 0 {
				break
			}

			spans = append(spans, [2]int{at + i, at + i + len(n)})
			at += i + 1
		}
	}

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
	if err != nil || len(s.needles) == 0 {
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
