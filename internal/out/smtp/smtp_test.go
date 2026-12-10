package smtp_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"io"
	"maps"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/mailserver"
	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/out/smtp"
	"gosuda.org/dalbang/internal/port"
)

// publicAddr is what the test resolver answers for the server's host: a
// public address, which the test network then connects to the server.
var publicAddr = netip.MustParseAddr("203.0.113.9")

// sender reaches a mailserver.Server's SMTP side, counting its dials.
type sender struct {
	*mailserver.Server
	dials atomic.Int32
}

func newSender(t *testing.T) *sender {
	t.Helper()

	return &sender{Server: mailserver.Start(t)}
}

// client returns a Client whose resolver answers addr for the server's host
// and whose network connects that address to addr's server.
func (s *sender) client(roots *x509.CertPool, addr netip.Addr, serverAddr string) *smtp.Client {
	return smtp.New(egress.New(func(_ context.Context, name string) ([]netip.Addr, error) {
		if name != mailserver.Host {
			return nil, errors.New("unknown host")
		}

		return []netip.Addr{addr}, nil
	}, func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
		s.dials.Add(1)

		var d net.Dialer

		return d.DialContext(ctx, "tcp", serverAddr)
	}), roots)
}

func (s *sender) good() *smtp.Client { return s.client(s.Roots, publicAddr, s.SMTPAddr()) }

func (s *sender) login() port.SMTPLogin {
	return port.SMTPLogin{Host: mailserver.Host, Port: 465, Username: s.Username, Password: port.NewSecret([]byte(s.Password))}
}

func reply() port.OutgoingMail {
	return port.OutgoingMail{
		From: "bot@mail.example.com", To: "ada@example.com", Subject: "Café order 42",
		InReplyTo: "<order.42@shop.example.com>", Text: "Your order ships today.\n.\nA line that is a lone dot stays one.",
	}
}

// TestSendMail_sendsAPlainTextReply: the reply reaches the server addressed
// as given, with a "Re:" subject, the thread headers, a date, a Message-ID
// and the text. The message is read back with net/mail, not with the
// adapter's composer.
func TestSendMail_sendsAPlainTextReply(t *testing.T) {
	s := newSender(t)
	m := reply()

	if err := s.good().SendMail(t.Context(), s.login(), m); err != nil {
		t.Fatalf("SendMail: %v", err)
	}

	msg := s.only(t, m)
	subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	_, dateErr := msg.Header.Date()
	body, _ := io.ReadAll(quotedprintable.NewReader(msg.Body))

	got := map[string]string{
		"From": msg.Header.Get("From"), "To": msg.Header.Get("To"), "Subject": subject,
		"In-Reply-To": msg.Header.Get("In-Reply-To"), "References": msg.Header.Get("References"),
		"Content-Type": msg.Header.Get("Content-Type"), "text": string(body),
		"Message-ID domain": strings.TrimSuffix(msg.Header.Get("Message-ID")[strings.IndexByte(msg.Header.Get("Message-ID"), '@')+1:], ">"),
	}
	want := map[string]string{
		"From": m.From, "To": m.To, "Subject": "Re: " + m.Subject, "In-Reply-To": m.InReplyTo, "References": m.InReplyTo,
		"Content-Type": "text/plain; charset=utf-8", "text": strings.ReplaceAll(m.Text, "\n", "\r\n") + "\r\n",
		"Message-ID domain": "mail.example.com",
	}

	if !maps.Equal(got, want) || dateErr != nil {
		t.Errorf("the message reads %q with date error %v, want %q", got, dateErr, want)
	}
}

// only returns the one message the server took, from m's sender to m's
// recipient, as net/mail reads it.
func (s *sender) only(t *testing.T, m port.OutgoingMail) *mail.Message {
	t.Helper()

	sent := s.Sent()
	if len(sent) != 1 || sent[0].From != m.From || !slices.Equal(sent[0].To, []string{m.To}) {
		t.Fatalf("the server took %+v, want one message from %s to %s", sent, m.From, m.To)
	}

	msg, err := mail.ReadMessage(strings.NewReader(sent[0].Data))
	if err != nil {
		t.Fatalf("read the message: %v", err)
	}

	return msg
}

// TestSendMail_keepsAReplySubject: a subject that is already a reply's
// gets no second "Re:".
func TestSendMail_keepsAReplySubject(t *testing.T) {
	s := newSender(t)
	m := reply()
	m.Subject = "RE: Invoice"

	if err := s.good().SendMail(t.Context(), s.login(), m); err != nil {
		t.Fatalf("SendMail: %v", err)
	}

	if got := s.only(t, m).Header.Get("Subject"); got != "RE: Invoice" {
		t.Errorf("the subject of a reply to %q is %q, want it as it was", m.Subject, got)
	}
}

// TestSendMail_foldsAnySubject: a one-line subject of any length that the
// app can hand over, ASCII with or without a space to fold at or not
// ASCII, is sent with every line within RFC 5322's cap, and reads back,
// through net/mail and mime's decoder, as the reply's subject.
func TestSendMail_foldsAnySubject(t *testing.T) {
	for name, subject := range map[string]string{
		"short":                "Invoice 7",
		"ASCII with no space":  strings.Repeat("a", 994),
		"ASCII with spaces":    strings.Repeat("word ", 198)[:989],
		"a reply's, no space":  "Re: " + strings.Repeat("b", 994),
		"not ASCII":            strings.Repeat("가", 994),
		"ASCII then not ASCII": strings.Repeat("c", 900) + "é",
		"just within one line": strings.Repeat("d", 985),
		"just past one line":   strings.Repeat("e", 986),
	} {
		t.Run(name, func(t *testing.T) {
			s := newSender(t)
			m := reply()
			m.Subject = subject

			if err := s.good().SendMail(t.Context(), s.login(), m); err != nil {
				t.Fatalf("SendMail: %v", err)
			}

			head, _, _ := strings.Cut(s.Sent()[0].Data, "\r\n\r\n")
			for line := range strings.SplitSeq(head, "\r\n") {
				if len(line) > 998 {
					t.Errorf("a header line of %d bytes", len(line))
				}
			}

			want := subject
			if !strings.HasPrefix(strings.ToLower(subject), "re:") {
				want = "Re: " + subject
			}

			got, err := new(mime.WordDecoder).DecodeHeader(s.only(t, m).Header.Get("Subject"))
			if err != nil || got != want {
				t.Errorf("the subject reads back %q (%v), want %q", got, err, want)
			}
		})
	}
}

// TestSendMail_refusesAFieldOfMoreThanOneLine: a header field with a CR, an
// LF or a smuggled header fails with an *InvalidError for that field before
// the client connects, so the server reads no command at all, DATA
// included.
func TestSendMail_refusesAFieldOfMoreThanOneLine(t *testing.T) {
	s := newSender(t)

	for field, change := range map[string]func(*port.OutgoingMail){
		"subject":        func(m *port.OutgoingMail) { m.Subject = "Hi\r\nBcc: everyone@example.com" },
		"subject.lf":     func(m *port.OutgoingMail) { m.Subject = "Hi\nBcc: everyone@example.com" },
		"subject.cr":     func(m *port.OutgoingMail) { m.Subject = "Hi\rBcc: everyone@example.com" },
		"in_reply_to":    func(m *port.OutgoingMail) { m.InReplyTo = "<a@b>\r\nBcc: everyone@example.com" },
		"in_reply_to.lf": func(m *port.OutgoingMail) { m.InReplyTo = "<a@b>\nX: y" },
		"to":             func(m *port.OutgoingMail) { m.To = "ada@example.com\r\nBcc: everyone@example.com" },
		"to.name":        func(m *port.OutgoingMail) { m.To = "Ada <ada@example.com>, eve@example.com" },
		"from":           func(m *port.OutgoingMail) { m.From = "bot@mail.example.com\nBcc: everyone@example.com" },
	} {
		m := reply()
		change(&m)

		err := s.good().SendMail(t.Context(), s.login(), m)

		var invalid *port.InvalidError
		if !errors.As(err, &invalid) || invalid.Field != strings.Split(field, ".")[0] {
			t.Errorf("a bad %s: %v, want an *InvalidError for it", field, err)
		}
	}

	if got := s.Commands(); len(got) != 0 || s.dials.Load() != 0 {
		t.Errorf("the refused replies made %d dials and sent %v, want none", s.dials.Load(), got)
	}
}

// TestCheckSMTP_signsInAndSendsNothing: a check signs in and quits, with no
// MAIL, RCPT or DATA.
func TestCheckSMTP_signsInAndSendsNothing(t *testing.T) {
	s := newSender(t)

	if err := s.good().CheckSMTP(t.Context(), s.login()); err != nil {
		t.Fatalf("CheckSMTP: %v", err)
	}

	if got := s.Commands(); !slices.Equal(got, []string{"EHLO", "AUTH", "QUIT"}) {
		t.Errorf("the check sent %v, want EHLO, AUTH and QUIT", got)
	}
}

// TestCheckSMTP_refusals: a wrong password is refused credentials, and the
// error carries neither the password nor the server's answer, which echoes
// it; a certificate the roots do not trust is unavailable.
func TestCheckSMTP_refusals(t *testing.T) {
	s := newSender(t)
	l := s.login()
	wrong := rand.Text()
	l.Password = port.NewSecret([]byte(wrong))

	err := s.good().CheckSMTP(t.Context(), l)
	if !errors.Is(err, port.ErrChannelCredentials) || strings.Contains(err.Error(), wrong) || strings.Contains(err.Error(), "535") {
		t.Errorf("a wrong password: %v, want ErrChannelCredentials without the password or the server's answer", err)
	}

	if err := s.client(x509.NewCertPool(), publicAddr, s.SMTPAddr()).CheckSMTP(t.Context(), s.login()); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("an untrusted certificate: %v, want ErrUnavailable", err)
	}
}

// TestCheckSMTP_refusesInsideAddresses: a host that resolves to loopback or
// a private address is refused without a connection, and so is a loopback
// address on the host's own network, where the server listens.
func TestCheckSMTP_refusesInsideAddresses(t *testing.T) {
	s := newSender(t)

	for _, addr := range []string{"127.0.0.1", "10.1.2.3", "::1"} {
		if err := s.client(s.Roots, netip.MustParseAddr(addr), s.SMTPAddr()).CheckSMTP(t.Context(), s.login()); !errors.Is(err, port.ErrUnavailable) {
			t.Errorf("a host at %s: %v, want ErrUnavailable", addr, err)
		}
	}

	host, portText, _ := net.SplitHostPort(s.SMTPAddr())
	portNum, _ := strconv.Atoi(portText)
	l := s.login()
	l.Host, l.Port = host, portNum

	if err := smtp.New(egress.System(), nil).CheckSMTP(t.Context(), l); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("the host's own loopback server: %v, want ErrUnavailable", err)
	}

	if s.dials.Load() != 0 || len(s.Commands()) != 0 {
		t.Errorf("the refused checks made %d dials and sent %v, want none", s.dials.Load(), s.Commands())
	}
}

// TestCheckSMTP_timesOut: a server that takes the connection and never
// answers fails the check with ErrUnavailable once the session's minute
// is up.
func TestCheckSMTP_timesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var silent []net.Conn

		c := smtp.New(egress.New(func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{publicAddr}, nil }, func(context.Context, netip.AddrPort) (net.Conn, error) {
			client, server := net.Pipe()
			silent = append(silent, server)

			return client, nil
		}), nil)

		start := time.Now()
		err := c.CheckSMTP(t.Context(), port.SMTPLogin{Host: mailserver.Host, Port: 465, Username: "bot", Password: port.NewSecret([]byte(rand.Text()))})

		if !errors.Is(err, port.ErrUnavailable) || time.Since(start) != time.Minute {
			t.Errorf("a silent server: %v after %v, want ErrUnavailable after a minute", err, time.Since(start))
		}

		for _, conn := range silent {
			_ = conn.Close()
		}
	})
}

// TestCheckSMTP_boundsWhatTheServerSends: a server that answers with an
// endless greeting fails the check before the client has read much of it.
func TestCheckSMTP_boundsWhatTheServerSends(t *testing.T) {
	s := newSender(t)
	ln := s.Listen(t)

	var sent atomic.Int64

	var serving sync.WaitGroup

	serving.Go(func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		w := bufio.NewWriter(conn)
		_, _ = w.WriteString("220-")

		chunk := strings.Repeat("a", 64<<10)
		for sent.Load() < 64<<20 {
			n, err := w.WriteString(chunk)
			sent.Add(int64(n))

			if err != nil {
				return
			}
		}
	})
	t.Cleanup(serving.Wait)

	if err := s.client(s.Roots, publicAddr, ln.Addr().String()).CheckSMTP(t.Context(), s.login()); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("a flood: %v, want ErrUnavailable", err)
	}

	_ = ln.Close()

	if got := sent.Load(); got > 8<<20 {
		t.Errorf("the client took %d bytes of a 64 MiB greeting, want at most 8 MiB", got)
	}
}
