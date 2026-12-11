package port_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func validMailbox() port.MailboxChannel {
	return port.MailboxChannel{
		Login: "item-1", Address: "bot@example.com", IMAPHost: "imap.example.com", IMAPPort: 993,
		SMTPHost: "smtp.example.com", SMTPPort: 465, Folder: "INBOX",
	}
}

// TestChannelInput_Validate: each kind refuses the fields a client can get
// wrong, and no client can make an X channel, which only a link makes.
func TestChannelInput_Validate(t *testing.T) {
	teams := port.TeamsChannel{AppID: "0f8fad5b-d9cb-469f-a165-70867728950e", TenantID: "7c9e6679-7425-40de-944b-e07fc1f90ae7", ClientSecret: "item-2"}

	cases := []struct {
		name  string
		spec  port.ChannelSpec
		field string
	}{
		{"slack", port.SlackChannel{AppToken: "item-1", BotToken: "item-2"}, ""},
		{"teams", teams, ""},
		{"mailbox", validMailbox(), ""},
		{"no spec", nil, "spec.kind"},
		{"x from a client", port.XChannel{UserID: "12", Username: "ada"}, "spec.kind"},
		{"slack one item for both tokens", port.SlackChannel{AppToken: "item-1", BotToken: "item-1"}, "spec.bot_token_item"},
		{"slack without a bot token", port.SlackChannel{AppToken: "item-1"}, "spec.bot_token_item"},
		{"teams app ID in capitals", func() port.TeamsChannel { c := teams; c.AppID = strings.ToUpper(c.AppID); return c }(), "spec.app_id"},
		{"teams tenant name", func() port.TeamsChannel { c := teams; c.TenantID = "contoso.onmicrosoft.com"; return c }(), "spec.tenant_id"},
		{"teams without secret", func() port.TeamsChannel { c := teams; c.ClientSecret = ""; return c }(), "spec.client_secret_item"},
		{"mailbox address with a name", func() port.MailboxChannel { m := validMailbox(); m.Address = "Bot <bot@example.com>"; return m }(), "spec.address"},
		{"mailbox address in capitals", func() port.MailboxChannel { m := validMailbox(); m.Address = "Bot@example.com"; return m }(), "spec.address"},
		{"mailbox smtp IP", func() port.MailboxChannel { m := validMailbox(); m.SMTPHost = "10.0.0.1"; return m }(), "spec.smtp_host"},
		{"mailbox imap port", func() port.MailboxChannel { m := validMailbox(); m.IMAPPort = 0; return m }(), "spec.imap_port"},
		{"mailbox without folder", func() port.MailboxChannel { m := validMailbox(); m.Folder = ""; return m }(), "spec.folder"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := port.ChannelInput{Spec: tc.spec, Enabled: true}.Validate()

			var invalid *port.InvalidError
			switch {
			case tc.field == "" && err != nil:
				t.Errorf("Validate() = %v, want nil", err)
			case tc.field != "" && (!errors.As(err, &invalid) || invalid.Field != tc.field):
				t.Errorf("Validate() = %v, want an *InvalidError for %s", err, tc.field)
			}
		})
	}
}

// TestXChannel_Validate: a linked account is an X user ID and username, as
// FinishXLink reads them.
func TestXChannel_Validate(t *testing.T) {
	for _, x := range []port.XChannel{
		{UserID: "", Username: "ada"},
		{UserID: "12a", Username: "ada"},
		{UserID: "12", Username: ""},
		{UserID: "12", Username: "ada.lovelace"},
		{UserID: "12", Username: strings.Repeat("a", 16)},
		{UserID: strings.Repeat("1", 21), Username: "ada"},
	} {
		if x.Validate() == nil {
			t.Errorf("%+v passes Validate", x)
		}
	}

	if err := (port.XChannel{UserID: "1460000000000000000", Username: "Ada_1815"}).Validate(); err != nil {
		t.Errorf("a valid X account fails Validate: %v", err)
	}
}

// TestChannelAddress_Validate: a reply address carries only the parts its
// kind uses, each one line, so a received message cannot add a header to a
// reply or aim a Teams reply at a URL that is not https.
func TestChannelAddress_Validate(t *testing.T) {
	cases := []struct {
		kind port.ChannelKind
		addr port.ChannelAddress
		ok   bool
	}{
		{port.ChannelSlack, port.ChannelAddress{Conversation: "D0123", Thread: "1702000000.000100"}, true},
		{port.ChannelSlack, port.ChannelAddress{Conversation: "D0123", ServiceURL: "https://smba.example.com/"}, false},
		{port.ChannelSlack, port.ChannelAddress{Conversation: "D 0123"}, false},
		{port.ChannelSlack, port.ChannelAddress{}, false},
		{port.ChannelTeams, port.ChannelAddress{Conversation: "a:1x", Thread: "1702", ServiceURL: "https://smba.example.com/teams/"}, true},
		{port.ChannelTeams, port.ChannelAddress{Conversation: "a:1x", ServiceURL: "http://smba.example.com/"}, false},
		{port.ChannelTeams, port.ChannelAddress{Conversation: "a:1x"}, false},
		{port.ChannelMailbox, port.ChannelAddress{Conversation: "ada@example.com", Thread: "<m1@example.com>", Subject: "Lunch?"}, true},
		{port.ChannelMailbox, port.ChannelAddress{Conversation: "ada@example.com", Subject: "Lunch\r\nBcc: eve@example.com"}, false},
		{port.ChannelMailbox, port.ChannelAddress{Conversation: "ada@example.com", Thread: "<m1@example.com>\r\nBcc: eve@example.com"}, false},
		{port.ChannelMailbox, port.ChannelAddress{Conversation: "Ada.Lovelace@Example.com"}, true},
		{port.ChannelMailbox, port.ChannelAddress{Conversation: "Ada@Example..com"}, false},
		{port.ChannelMailbox, port.ChannelAddress{Conversation: "ada\u212a@example.com"}, false},
		{port.ChannelMailbox, port.ChannelAddress{Conversation: "ali\u0130ce@example.com"}, false},
		{port.ChannelMailbox, port.ChannelAddress{Conversation: "ada lovelace@example.com"}, false},
		{port.ChannelX, port.ChannelAddress{Conversation: "1460000000000000001"}, true},
		{port.ChannelX, port.ChannelAddress{Conversation: "1460000000000000001", Thread: "1"}, false},
		{"fax", port.ChannelAddress{Conversation: "1"}, false},
	}

	for _, tc := range cases {
		if err := tc.addr.Validate(tc.kind); (err == nil) != tc.ok {
			t.Errorf("%s address %+v: Validate() = %v, want ok %v", tc.kind, tc.addr, err, tc.ok)
		}
	}
}

// TestChannel_Check: storage keeps only a channel whose state and problem
// agree.
func TestChannel_Check(t *testing.T) {
	ok := port.Channel{ID: "chn-1", Bot: "bot-1", Spec: validMailbox(), Enabled: true, State: port.ChannelReady}
	failed := ok
	failed.State, failed.Problem = port.ChannelFailed, port.ProblemChannelUnreachable

	if err := errors.Join(ok.Check(), failed.Check()); err != nil {
		t.Fatalf("valid channels fail Check: %v", err)
	}

	for name, c := range map[string]port.Channel{
		"no spec":            func() port.Channel { c := ok; c.Spec = nil; return c }(),
		"invalid spec":       func() port.Channel { c := ok; c.Spec = port.SlackChannel{}; return c }(),
		"ready with problem": func() port.Channel { c := ok; c.Problem = port.ProblemChannelItem; return c }(),
		"failed without one": func() port.Channel { c := failed; c.Problem = ""; return c }(),
		"unknown problem":    func() port.Channel { c := failed; c.Problem = "the server said no"; return c }(),
		"disabled X": func() port.Channel {
			c := ok
			c.Spec, c.Enabled = port.XChannel{UserID: "12", Username: "ada"}, false
			return c
		}(),
		"unknown state": func() port.Channel { c := ok; c.State = "connecting"; return c }(),
	} {
		if c.Check() == nil {
			t.Errorf("%s: Check() = nil", name)
		}
	}
}

// TestChannelMessage_Check: a stored message has an external ID to dedupe
// on, a one-line sender and a reply address valid for its channel's kind.
func TestChannelMessage_Check(t *testing.T) {
	ok := port.ChannelMessage{
		ID: "cmsg-1", Channel: "chn-1", ExternalID: "Ev01", From: "Ada", Text: "Can you book lunch?\nThanks",
		ReplyTo: port.ChannelAddress{Conversation: "D0123"}, ReceivedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
	}
	if err := ok.Check(port.ChannelSlack); err != nil {
		t.Fatalf("a valid message fails Check: %v", err)
	}

	for name, m := range map[string]port.ChannelMessage{
		"no external ID":    func() port.ChannelMessage { m := ok; m.ExternalID = ""; return m }(),
		"two-line sender":   func() port.ChannelMessage { m := ok; m.From = "Ada\nBcc: eve"; return m }(),
		"text past the cap": func() port.ChannelMessage { m := ok; m.Text = port.UntrustedText(strings.Repeat("a", 32769)); return m }(),
		"no receive time":   func() port.ChannelMessage { m := ok; m.ReceivedAt = time.Time{}; return m }(),
	} {
		if m.Check(port.ChannelSlack) == nil {
			t.Errorf("%s: Check() = nil", name)
		}
	}

	if ok.Check(port.ChannelMailbox) == nil {
		t.Error("a Slack reply address passes Check on a mailbox channel")
	}
}

// TestMeetingPlatformOf: join_meeting opens only the three platforms'
// https pages, so a lookalike host is no meeting.
func TestMeetingPlatformOf(t *testing.T) {
	cases := map[string]port.MeetingPlatform{
		"https://meet.google.com/abc-defg-hij":            port.MeetingGoogleMeet,
		"https://teams.microsoft.com/l/meetup-join/19%3a": port.MeetingTeams,
		"https://teams.live.com/meet/9381":                port.MeetingTeams,
		"https://us02web.zoom.us/j/8312?pwd=x":            port.MeetingZoom,
		"https://zoom.us/j/8312":                          port.MeetingZoom,
		"http://meet.google.com/abc-defg-hij":             "",
		"https://meet.google.com.example.com/abc":         "",
		"https://evilzoom.us/j/1":                         "",
		"https://meet.google.com:8443/abc":                "",
		"https://user:pass@meet.google.com/abc":           "",
		"javascript:alert(1)":                             "",
	}

	for raw, want := range cases {
		got, ok := port.MeetingPlatformOf(raw)
		if got != want || ok != (want != "") {
			t.Errorf("MeetingPlatformOf(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
}
