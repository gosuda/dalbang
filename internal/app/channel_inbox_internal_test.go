package app

import (
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

// TestMaskInbound_refusesASecretInAnIDOrAddress: a secret a service echoes
// into a message's sender, text or subject is masked, and one in its ID or
// in where a reply goes refuses the message, since a masked ID or address
// would name another message or place.
func TestMaskInbound_refusesASecretInAnIDOrAddress(t *testing.T) {
	secret := rand.Text()
	s := newScrubber([]port.Secret{port.NewSecret([]byte(secret))})
	clean := port.ChannelInbound{
		ExternalID: "m-1", From: "Ada", Text: "Hello",
		ReplyTo: port.ChannelAddress{Conversation: "ada@example.com", Thread: "<m-1@example.com>", ServiceURL: "https://smba.trafficmanager.net/amer/", Subject: "Hi"},
	}

	if got, err := maskInbound(s, clean); err != nil || got != clean {
		t.Errorf("a message without a secret = %+v, %v; want it unchanged", got, err)
	}

	echoed := clean
	echoed.From, echoed.Text, echoed.ReplyTo.Subject = port.UntrustedText(secret), port.UntrustedText("Is "+secret+"?"), "Re: "+secret

	want := clean
	want.From, want.Text, want.ReplyTo.Subject = scrubMask, "Is "+scrubMask+"?", "Re: "+scrubMask

	if got, err := maskInbound(s, echoed); err != nil || got != want {
		t.Errorf("a message that echoes a secret = %+v, %v; want %+v", got, err, want)
	}

	for part, put := range map[string]func(*port.ChannelInbound){
		"ID":           func(in *port.ChannelInbound) { in.ExternalID = "m-" + secret },
		"conversation": func(in *port.ChannelInbound) { in.ReplyTo.Conversation = secret + "@example.com" },
		"thread":       func(in *port.ChannelInbound) { in.ReplyTo.Thread = "<" + secret + "@evil.example.net>" },
		"service URL":  func(in *port.ChannelInbound) { in.ReplyTo.ServiceURL += secret + "/" },
	} {
		in := clean
		put(&in)

		if _, err := maskInbound(s, in); !errors.Is(err, errUnfit) {
			t.Errorf("a secret in the %s: err = %v; want errUnfit", part, err)
		}
	}
}

// TestMaskInbound_masksBeforeItCuts: a secret that straddles the cap of a
// sender, a text or a subject, as an adapter cleans them, is masked whole
// or cut before its start, so no start of it is kept, and each part ends
// within its cap.
func TestMaskInbound_masksBeforeItCuts(t *testing.T) {
	secret := rand.Text()
	s := newScrubber([]port.Secret{port.NewSecret([]byte(secret))})
	across := func(limit int) string { return strings.Repeat("x", limit-(len(secret)-1)) + secret }

	got, err := maskInbound(s, port.ChannelInbound{
		ExternalID: "m-1", From: port.ChannelSender(across(port.MaxChannelSenderRunes)), Text: port.ChannelText(across(port.MaxChannelTextRunes)),
		ReplyTo: port.ChannelAddress{Conversation: "ada@example.com", Subject: subjectLine(across(maxSubjectRunes))},
	})
	if err != nil {
		t.Fatalf("maskInbound: %v", err)
	}

	// The sender and subject are masked whole; the text is cut in its own
	// bytes, back before the secret the cut would split.
	for _, part := range []struct {
		name, kept, want string
		limit            int
	}{
		{"sender", string(got.From), strings.TrimSuffix(across(port.MaxChannelSenderRunes), secret) + scrubMask, port.MaxChannelSenderRunes},
		{"text", string(got.Text), strings.TrimSuffix(across(port.MaxChannelTextRunes), secret), port.MaxChannelTextRunes},
		{"subject", got.ReplyTo.Subject, strings.TrimSuffix(across(maxSubjectRunes), secret) + scrubMask, maxSubjectRunes},
	} {
		if part.kept != part.want || strings.Contains(part.kept, secret[:port.MinMaskedBytes]) || utf8.RuneCountInString(part.kept) > part.limit {
			t.Errorf("the %s ends %q in %d characters, want the secret masked whole within %d", part.name, part.kept[max(0, len(part.kept)-40):], utf8.RuneCountInString(part.kept), part.limit)
		}
	}
}

// TestMaskInbound_cutsToTheCaps: a sender, text and subject past their caps,
// with no secret in them, keep exactly their caps.
func TestMaskInbound_cutsToTheCaps(t *testing.T) {
	s := newScrubber([]port.Secret{port.NewSecret([]byte(rand.Text()))})

	got, err := maskInbound(s, port.ChannelInbound{
		ExternalID: "m-1", From: port.UntrustedText(strings.Repeat("a", port.MaxChannelSenderRunes+5)),
		Text:    port.UntrustedText(strings.Repeat("한", port.MaxChannelTextRunes+5)),
		ReplyTo: port.ChannelAddress{Conversation: "ada@example.com", Subject: strings.Repeat("s", maxSubjectRunes+5)},
	})
	if err != nil {
		t.Fatalf("maskInbound: %v", err)
	}

	for _, part := range []struct {
		name, kept string
		limit      int
	}{
		{"sender", string(got.From), port.MaxChannelSenderRunes},
		{"text", string(got.Text), port.MaxChannelTextRunes},
		{"subject", got.ReplyTo.Subject, maxSubjectRunes},
	} {
		if n := utf8.RuneCountInString(part.kept); n != part.limit {
			t.Errorf("the %s keeps %d characters, want its cap of %d", part.name, n, part.limit)
		}
	}
}

// TestMaskInbound_keepsNoPartOfAValueTheServiceCut: a text the service cut
// keeps nothing within scrubMargin of its end, where a value the cut split
// could stand, so a secret whose start ends the text is not kept in part,
// and what lies before that stays.
func TestMaskInbound_keepsNoPartOfAValueTheServiceCut(t *testing.T) {
	secret := rand.Text()
	s := newScrubber([]port.Secret{port.NewSecret([]byte(secret))})
	start := secret[:len(secret)-1]

	for _, tc := range []struct{ text, want string }{
		{strings.Repeat("x", 1000) + start, ""},
		{strings.Repeat("y", scrubMargin+100) + start, strings.Repeat("y", 100+len(start))},
	} {
		got, err := maskInbound(s, port.ChannelInbound{
			ExternalID: "m-1", From: "Mallory", Text: port.UntrustedText(tc.text), Cut: true,
			ReplyTo: port.ChannelAddress{Conversation: "mallory@example.com"},
		})
		if err != nil || string(got.Text) != tc.want || got.Cut {
			t.Errorf("a cut text of %d bytes keeps %d bytes, cut %v, %v; want %d bytes and no cut", len(tc.text), len(got.Text), got.Cut, err, len(tc.want))
		}
	}
}

// TestMaxMailTextBytes_holdsAChannelsShare: what a mail read keeps of a text
// holds a channel's characters in any script and the margin past them, so a
// channel keeps its whole share of a text the read cut.
func TestMaxMailTextBytes_holdsAChannelsShare(t *testing.T) {
	if need := utf8.UTFMax*port.MaxChannelTextRunes + scrubMargin; port.MaxMailTextBytes < need {
		t.Errorf("MaxMailTextBytes is %d, want at least %d", port.MaxMailTextBytes, need)
	}
}

// TestMaxCaptionReadBytes_holdsALineAndTheMargin: what a read keeps of a
// caption's speaker or text holds what read_captions shows of it and the
// margin past it, less the bytes a cut at a character gives up, so the
// cut of a long line keeps a line's whole share and no value split.
func TestMaxCaptionReadBytes_holdsALineAndTheMargin(t *testing.T) {
	if need := max(maxCaptionSpeaker, maxCaptionText) + scrubMargin + utf8.UTFMax - 1; port.MaxCaptionReadBytes < need {
		t.Errorf("MaxCaptionReadBytes is %d, want at least %d", port.MaxCaptionReadBytes, need)
	}
}
