package port_test

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

// TestChannelSenderAndText_alwaysPassCheck: whatever bytes a service sends,
// the sender and text an adapter makes of them are a message storage
// keeps. The oracle restates the port's rules, not the functions'.
func TestChannelSenderAndText_alwaysPassCheck(t *testing.T) {
	// Pieces that break a naive cleaner: C0, DEL and C1 controls (U+0085
	// and U+009B in UTF-8), CR LF, a lone CR, a cut multi-byte character,
	// a byte that starts none, and wide text.
	pieces := []string{"a", "é", "한", "\x00", "\x1b", "\x7f", "\xc2\x85", "\xc2\x9b", "\r\n", "\r", "\n", "\t", "\xe2\x82", "\xff", " "}
	rng := rand.New(rand.NewPCG(1, 2))

	for range 2000 {
		var b strings.Builder
		for range rng.IntN(60) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}

		raw := b.String()
		from, text := port.ChannelSender(raw), port.ChannelText(raw)

		if !utf8.ValidString(string(from)) || strings.ContainsFunc(string(from), unicode.IsControl) || utf8.RuneCountInString(string(from)) > port.MaxChannelSenderRunes {
			t.Fatalf("ChannelSender(%q) = %q, not one line", raw, from)
		}

		if !utf8.ValidString(string(text)) || strings.ContainsFunc(string(text), func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) {
			t.Fatalf("ChannelText(%q) = %q has a control character", raw, text)
		}

		msg := port.ChannelMessage{
			ExternalID: "m1", From: from, Text: text, ReceivedAt: time.Unix(1, 0),
			ReplyTo: port.ChannelAddress{Conversation: "C1"},
		}
		if err := msg.Check(port.ChannelSlack); err != nil {
			t.Fatalf("a message of %q fails Check: %v", raw, err)
		}
	}
}

// TestChannelText_keepsLinesAndCuts: line breaks of every platform become
// LF, tabs stay, and a long text or sender keeps its start.
func TestChannelText_keepsLinesAndCuts(t *testing.T) {
	if got := port.ChannelText("a\r\nb\rc\nd\te\x00f"); got != "a\nb\nc\nd\te f" {
		t.Errorf("ChannelText = %q", got)
	}

	long := strings.Repeat("한", port.MaxChannelTextRunes+5)
	if got := port.ChannelText(long); string(got) != strings.Repeat("한", port.MaxChannelTextRunes) {
		t.Errorf("ChannelText kept %d characters of %d, want the first %d", utf8.RuneCountInString(string(got)), port.MaxChannelTextRunes+5, port.MaxChannelTextRunes)
	}

	if got := port.ChannelSender("Ann\nBob\xc2\x85"); got != "Ann Bob " {
		t.Errorf("ChannelSender = %q", got)
	}

	if got := port.ChannelSender(strings.Repeat("x", port.MaxChannelSenderRunes+1)); len(got) != port.MaxChannelSenderRunes {
		t.Errorf("ChannelSender kept %d characters, want %d", len(got), port.MaxChannelSenderRunes)
	}
}
