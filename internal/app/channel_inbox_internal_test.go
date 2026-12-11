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
// before the cut, so no start of it is kept, and each part ends within its
// cap.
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

	for _, part := range []struct {
		name, kept string
		limit      int
	}{
		{"sender", string(got.From), port.MaxChannelSenderRunes},
		{"text", string(got.Text), port.MaxChannelTextRunes},
		{"subject", got.ReplyTo.Subject, maxSubjectRunes},
	} {
		if !strings.HasSuffix(part.kept, scrubMask) || strings.Contains(part.kept, secret[:port.MinMaskedBytes]) || utf8.RuneCountInString(part.kept) > part.limit {
			t.Errorf("the %s ends %q in %d characters, want the secret masked whole within %d", part.name, part.kept[max(0, len(part.kept)-40):], utf8.RuneCountInString(part.kept), part.limit)
		}
	}
}
