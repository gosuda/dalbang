package app

import (
	"crypto/rand"
	"errors"
	"testing"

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
