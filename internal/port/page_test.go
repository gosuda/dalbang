package port_test

import (
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestNewPageID_unguessable: a page ID is the capability a link page is
// read with, so each is 26 base32 letters, 130 random bits, and no two of
// many repeat.
func TestNewPageID_unguessable(t *testing.T) {
	seen := map[port.PageID]bool{}

	for range 10000 {
		id := port.NewPageID()
		if err := id.Validate(); err != nil || len(id) != 26 || seen[id] {
			t.Fatalf("NewPageID() = %q: Validate %v, seen before %v", id, err, seen[id])
		}

		seen[id] = true
	}
}

// TestPageID_ValidateRefusesOtherShapes: an ID a person or a bot made up
// is refused, so no page lives at a guessable address.
func TestPageID_ValidateRefusesOtherShapes(t *testing.T) {
	for _, id := range []port.PageID{"", "page-1", "ABCDEFGHIJKLMNOPQRSTUVWXY", "ABCDEFGHIJKLMNOPQRSTUVWXYZ2", "abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXY1"} {
		if err := id.Validate(); invalidField(err) != "page_id" {
			t.Errorf("PageID(%q).Validate() = %v, want an invalid page_id", id, err)
		}
	}
}

// TestPageAccess_Effect: only a private page stays on the server; any
// other access carries the bot's words to other people, an external effect
// a tainted turn asks before.
func TestPageAccess_Effect(t *testing.T) {
	want := map[port.PageAccess]port.EffectClass{
		port.AccessPrivate: port.EffectWrite,
		port.AccessAccount: port.EffectExternal,
		port.AccessLink:    port.EffectExternal,
	}

	for access, effect := range want {
		if got := access.Effect(); got != effect {
			t.Errorf("%s.Effect() = %s, want %s", access, got, effect)
		}
	}
}

// TestPageInput_Validate: a page has a one-line title, a known format and
// access, and a UTF-8 body of at most 1 MiB.
func TestPageInput_Validate(t *testing.T) {
	ok := port.PageInput{Title: "주간 보고", Format: port.PageHTML, Body: "<h1>Done</h1>", Access: port.AccessLink}
	page := func(change func(*port.PageInput)) port.PageInput {
		in := ok
		change(&in)

		return in
	}

	cases := []struct {
		in    port.PageInput
		field string
	}{
		{ok, ""},
		{page(func(in *port.PageInput) { in.Body = port.UntrustedText(strings.Repeat("a", 1<<20)) }), ""},
		{page(func(in *port.PageInput) { in.Body = port.UntrustedText(strings.Repeat("a", 1<<20+1)) }), "body"},
		{page(func(in *port.PageInput) { in.Body = "" }), "body"},
		{page(func(in *port.PageInput) { in.Body = "\xff" }), "body"},
		{page(func(in *port.PageInput) { in.Title = "  " }), "title"},
		{page(func(in *port.PageInput) { in.Title = "Two\nlines" }), "title"},
		{page(func(in *port.PageInput) { in.Title = strings.Repeat("가", 201) }), "title"},
		{page(func(in *port.PageInput) { in.Format = "pdf" }), "format"},
		{page(func(in *port.PageInput) { in.Access = "public" }), "access"},
	}

	for _, tc := range cases {
		checkField(t, tc.in.Validate(), tc.field)
	}
}
