package port

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ChannelSender returns name, a message's sender as its service names it,
// as the From of a ChannelInbound: valid UTF-8, a space for each control
// character, whole. Every channel adapter makes its senders with it, so each
// passes ChannelInbound.Check the same way; the server cuts it at
// MaxChannelSenderRunes only once it has masked the secrets in it, so no cut
// leaves part of one.
func ChannelSender(name string) UntrustedText {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}

		return r
	}, strings.ToValidUTF8(name, string(utf8.RuneError)))

	return UntrustedText(clean)
}

// ChannelText returns text, a message's text as its service sends it, as the
// Text of a ChannelInbound: valid UTF-8, each CR LF and lone CR made LF,
// each other control character but LF and tab made a space, whole. Every
// channel adapter makes its texts with it; the server cuts it at
// MaxChannelTextRunes once it has masked the secrets in it.
func ChannelText(text string) UntrustedText {
	lines := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(strings.ToValidUTF8(text, string(utf8.RuneError)))
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return ' '
		}

		return r
	}, lines)

	return UntrustedText(clean)
}
