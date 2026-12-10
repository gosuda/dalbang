package noticemail_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/noticemail"
	"gosuda.org/dalbang/internal/port"
)

const relayHost = "smtp.example.com"

// relay is an in-process SMTP submission server that speaks the wire format
// of RFC 5321 with ESMTP, STARTTLS (RFC 3207) and AUTH PLAIN (RFC 4954),
// and records what it saw.
type relay struct {
	cert     tls.Certificate
	implicit bool
	// offerTLS advertises STARTTLS on a plain connection.
	offerTLS bool
	// answers replaces the answer to a command, by its verb.
	answers map[string]string
	// stall is the verb the relay never answers, as a tarpit does: it
	// holds the connection until the client closes it.
	stall string
	// drop is the verb at which the relay closes the connection without
	// answering.
	drop string

	mu sync.Mutex
	// +checklocks:mu
	log []string
	// +checklocks:mu
	auth []string
	// +checklocks:mu
	data []string
	// +checklocks:mu
	from []string

	ln    net.Listener
	conns sync.WaitGroup
}

func newRelay(t *testing.T, cert tls.Certificate, implicit, offerTLS bool) *relay {
	t.Helper()

	r := &relay{cert: cert, implicit: implicit, offerTLS: offerTLS, answers: map[string]string{}}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	r.ln = ln
	t.Cleanup(func() {
		_ = ln.Close()
		r.conns.Wait()
	})

	r.conns.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			// The mailer sends one email at a time, so the relay serves
			// one connection at a time.
			r.serve(conn)
		}
	})

	return r
}

func (r *relay) record(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.log = append(r.log, line)
}

func (r *relay) commands() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.log...)
}

func (r *relay) messages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.data...)
}

func (r *relay) recordFrom(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.from = append(r.from, line)
}

// mailFrom is every MAIL command the relay received, as sent.
func (r *relay) mailFrom() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.from...)
}

func (r *relay) signIns() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.auth...)
}

func (r *relay) serve(conn net.Conn) {
	s := &relaySession{relay: r, conn: conn, secure: r.implicit}
	defer func() { _ = s.conn.Close() }()

	if s.secure {
		s.upgrade()
	} else {
		s.rw = bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
	}

	if !s.say("220 " + relayHost + " ESMTP ready") {
		return
	}

	for {
		line, err := s.rw.ReadString('\n')
		if err != nil {
			return
		}

		line = strings.TrimSuffix(line, "\r\n")
		verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		r.record(verb + map[bool]string{true: " (tls)", false: ""}[s.secure])

		if verb == r.drop {
			return
		}

		if verb == r.stall {
			_, _ = io.Copy(io.Discard, s.rw)

			return
		}

		if answer, ok := r.answers[verb]; ok {
			s.say(answer)

			continue
		}

		if !s.command(verb, line) {
			return
		}
	}
}

// relaySession is one client's connection to the relay.
type relaySession struct {
	relay  *relay
	conn   net.Conn
	rw     *bufio.ReadWriter
	secure bool
}

func (s *relaySession) say(lines ...string) bool {
	for _, l := range lines {
		_, _ = s.rw.WriteString(l + "\r\n")
	}

	return s.rw.Flush() == nil
}

func (s *relaySession) upgrade() {
	s.conn = tls.Server(s.conn, &tls.Config{Certificates: []tls.Certificate{s.relay.cert}, MinVersion: tls.VersionTLS12})
	s.rw = bufio.NewReadWriter(bufio.NewReader(s.conn), bufio.NewWriter(s.conn))
	s.secure = true
}

// command answers one command, and reports false once the session ends.
func (s *relaySession) command(verb, line string) bool {
	switch verb {
	case "EHLO":
		s.say(s.extensions()...)
	case "STARTTLS":
		s.say("220 go ahead")
		s.upgrade()
	case "AUTH":
		fields := strings.Fields(line)
		raw, _ := base64.StdEncoding.DecodeString(fields[len(fields)-1])
		s.relay.signedIn(string(raw))
		s.say("235 accepted")
	case "MAIL":
		s.relay.recordFrom(line)
		s.say("250 ok")
	case "RCPT":
		s.say("250 ok")
	case "DATA":
		s.say("354 send it")
		s.relay.readData(s.rw.Reader)
		s.say("250 queued")
	case "QUIT":
		s.say("221 bye")

		return false
	default:
		s.say("502 not implemented")
	}

	return true
}

// extensions is the EHLO answer: STARTTLS on a plain connection of a relay
// that offers it, AUTH only over TLS.
func (s *relaySession) extensions() []string {
	ext := []string{"250-" + relayHost}
	if !s.secure && s.relay.offerTLS {
		ext = append(ext, "250-STARTTLS")
	}

	if s.secure {
		ext = append(ext, "250-AUTH PLAIN")
	}

	return append(ext, "250 8BITMIME")
}

func (r *relay) signedIn(credentials string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.auth = append(r.auth, credentials)
}

// readData reads the data up to its lone dot and undoes the dot-stuffing
// of RFC 5321 section 4.5.2.
func (r *relay) readData(br *bufio.Reader) {
	var b strings.Builder

	for {
		line, err := br.ReadString('\n')
		if err != nil || line == ".\r\n" {
			break
		}

		b.WriteString(strings.TrimPrefix(line, "."))
	}

	r.mu.Lock()
	r.data = append(r.data, b.String())
	r.mu.Unlock()
}

// testCA returns a certificate for relayHost signed by a CA of its own, and
// a pool that trusts that CA.
func testCA(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()

	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
	}

	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("CA: %v", err)
	}

	ca, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: relayHost}, DNSNames: []string{relayHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("leaf: %v", err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(ca)

	return tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}, roots
}

type setup struct {
	relay    *relay
	mailer   *noticemail.Mailer
	password string
}

func newSetup(t *testing.T, mode noticemail.TLSMode, offerTLS bool, trusted bool) setup {
	t.Helper()

	cert, roots := testCA(t)
	if !trusted {
		_, roots = testCA(t)
	}

	r := newRelay(t, cert, mode == noticemail.ImplicitTLS, offerTLS)
	password := rand.Text()
	address := r.ln.Addr().String()

	m, err := noticemail.NewMailer(noticemail.Config{
		Host: relayHost, TLS: mode, Username: "dalbang", Password: password, From: "dalbang@example.org",
	}, roots, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	})
	if err != nil {
		t.Fatalf("NewMailer: %v", err)
	}

	return setup{relay: r, mailer: m, password: password}
}

const koreanSubject = "Scout이(가) 승인을 기다립니다: 이메일 보내기"

func notice() port.NoticeEmail {
	return port.NoticeEmail{
		To:      "ada@example.com",
		Subject: koreanSubject,
		Text:    "Open the chat:\n.\n..two dots\n.a line that starts with a dot\n" + strings.Repeat("긴 줄 ", 300),
	}
}

// read parses what the relay received as a mail reader does.
func read(t *testing.T, raw string) (subject, text string) {
	t.Helper()

	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("parse the message: %v\n%s", err, raw)
	}

	subject, err = new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil {
		t.Fatalf("decode the subject: %v", err)
	}

	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil {
		t.Fatalf("decode the body: %v", err)
	}

	for line := range strings.SplitSeq(raw, "\r\n") {
		if len(line) > 998 {
			t.Errorf("a line of %d bytes, over SMTP's 998", len(line))
		}
	}

	return subject, strings.TrimSuffix(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
}

func TestSendNotice_deliversOverEitherTLS(t *testing.T) {
	for _, mode := range []noticemail.TLSMode{noticemail.StartTLS, noticemail.ImplicitTLS} {
		t.Run(string(mode), func(t *testing.T) {
			s := newSetup(t, mode, true, true)

			if err := s.mailer.SendNotice(t.Context(), notice()); err != nil {
				t.Fatalf("SendNotice: %v", err)
			}

			msgs := s.relay.messages()
			if len(msgs) != 1 {
				t.Fatalf("the relay took %d messages, want 1", len(msgs))
			}

			subject, text := read(t, msgs[0])
			if subject != koreanSubject || text != notice().Text {
				t.Errorf("the reader got subject %q and text %q, want what was sent", subject, text)
			}

			wantSignedInOverTLS(t, s)
		})
	}
}

// wantSignedInOverTLS checks that the relay saw one AUTH PLAIN of the
// configured credentials, and that it and the message crossed TLS only.
func wantSignedInOverTLS(t *testing.T, s setup) {
	t.Helper()

	if got := s.relay.signIns(); len(got) != 1 || got[0] != "\x00dalbang\x00"+s.password {
		t.Errorf("the relay saw sign-ins %q, want one AUTH PLAIN of the configured credentials", got)
	}

	for _, c := range s.relay.commands() {
		if (strings.HasPrefix(c, "AUTH") || strings.HasPrefix(c, "MAIL") || strings.HasPrefix(c, "DATA")) && !strings.HasSuffix(c, "(tls)") {
			t.Errorf("%s crossed the connection outside TLS", c)
		}
	}
}

// TestSendNotice_fromWithADisplayName: a From with a display name sends its
// bare address in MAIL FROM and names its domain in the Message-ID, and
// shows the whole of it in the From header.
func TestSendNotice_fromWithADisplayName(t *testing.T) {
	cert, roots := testCA(t)
	r := newRelay(t, cert, false, true)
	address := r.ln.Addr().String()

	m, err := noticemail.NewMailer(noticemail.Config{Host: relayHost, TLS: noticemail.StartTLS, From: "dalbang <dalbang@example.org>"}, roots,
		func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		})
	if err != nil {
		t.Fatalf("NewMailer: %v", err)
	}

	if err := m.SendNotice(t.Context(), notice()); err != nil {
		t.Fatalf("SendNotice: %v", err)
	}

	if got := r.mailFrom(); len(got) != 1 || !strings.HasPrefix(got[0], "MAIL FROM:<dalbang@example.org> ") {
		t.Errorf("the relay saw %q, want the bare address", got)
	}

	wantFromHeaders(t, r.messages())
}

// wantFromHeaders checks the one message in msgs is from dalbang
// <dalbang@example.org>, with a Message-ID on that address's domain.
func wantFromHeaders(t *testing.T, msgs []string) {
	t.Helper()

	if len(msgs) != 1 {
		t.Fatalf("the relay took %d messages, want 1", len(msgs))
	}

	msg, err := mail.ReadMessage(strings.NewReader(msgs[0]))
	if err != nil {
		t.Fatalf("parse the message: %v", err)
	}

	from, err := msg.Header.AddressList("From")
	if err != nil || len(from) != 1 || from[0].Name != "dalbang" || from[0].Address != "dalbang@example.org" {
		t.Errorf("the From header %q reads %+v (%v), want dalbang <dalbang@example.org>", msg.Header.Get("From"), from, err)
	}

	if id := msg.Header.Get("Message-ID"); !strings.HasSuffix(id, "@example.org>") || strings.Count(id, ">") != 1 {
		t.Errorf("the Message-ID %q is not on the address's domain", id)
	}
}

func TestSendNotice_noTLSNoSignIn(t *testing.T) {
	cases := map[string]setup{
		"relay without STARTTLS": newSetup(t, noticemail.StartTLS, false, true),
		"untrusted certificate":  newSetup(t, noticemail.StartTLS, true, false),
		"untrusted implicit TLS": newSetup(t, noticemail.ImplicitTLS, true, false),
	}

	for name, s := range cases {
		err := s.mailer.SendNotice(t.Context(), notice())
		if err == nil || errors.Is(err, port.ErrUnavailable) {
			t.Errorf("%s: SendNotice %v, want a failure that is no outage", name, err)
		}

		for _, c := range s.relay.commands() {
			if strings.HasPrefix(c, "AUTH") || strings.HasPrefix(c, "MAIL") {
				t.Errorf("%s: the relay received %s", name, c)
			}
		}
	}
}

func TestSendNotice_readsTheRelaysAnswer(t *testing.T) {
	cases := []struct {
		verb, answer string
		unavailable  bool
	}{
		{"RCPT", "451 4.3.0 try again later", true},
		{"MAIL", "421 4.7.0 closing", true},
		{"DATA", "452 4.3.1 no room", true},
		{"RCPT", "550 5.1.1 no such user", false},
		{"AUTH", "535 5.7.8 bad credentials", false},
	}

	for _, tc := range cases {
		s := newSetup(t, noticemail.StartTLS, true, true)
		s.relay.answers[tc.verb] = tc.answer

		err := s.mailer.SendNotice(t.Context(), notice())
		if err == nil || errors.Is(err, port.ErrUnavailable) != tc.unavailable {
			t.Errorf("%s answered %q: SendNotice %v, want unavailable %v", tc.verb, tc.answer, err, tc.unavailable)
		}

		if err != nil && strings.Contains(err.Error(), tc.answer[4:]) {
			t.Errorf("%s answered %q: the error %q quotes the relay", tc.verb, tc.answer, err)
		}
	}
}

// TestSendNotice_acceptedDataSurvivesQuitFailure: a relay that answered the
// end of the data with 250 took the message (RFC 5321 section 6.1), so a
// QUIT it refuses or never answers leaves the send a success. A failure would
// have the caller send the message again, or take back the link that the mail
// carries.
func TestSendNotice_acceptedDataSurvivesQuitFailure(t *testing.T) {
	for name, quit := range map[string]func(*relay){
		"refused": func(r *relay) { r.answers["QUIT"] = "421 4.3.2 closing the channel" },
		"dropped": func(r *relay) { r.drop = "QUIT" },
	} {
		t.Run(name, func(t *testing.T) {
			s := newSetup(t, noticemail.StartTLS, true, true)
			quit(s.relay)

			if err := s.mailer.SendNotice(t.Context(), notice()); err != nil {
				t.Errorf("SendNotice after the relay took the message: %v", err)
			}

			if got := len(s.relay.messages()); got != 1 {
				t.Errorf("the relay took %d messages, want 1", got)
			}
		})
	}
}

// TestSendNotice_endsWithItsContext: a relay that stops answering holds a
// send only until its context ends, not for the whole send timeout.
func TestSendNotice_endsWithItsContext(t *testing.T) {
	s := newSetup(t, noticemail.StartTLS, true, true)
	s.relay.stall = "MAIL"

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// A cancel, as a shutdown's, rather than a deadline, which the
	// connection's own deadline would carry.
	time.AfterFunc(200*time.Millisecond, cancel)

	start := time.Now()
	err := s.mailer.SendNotice(ctx, notice())

	if took := time.Since(start); took > 10*time.Second || !errors.Is(err, context.Canceled) || !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("SendNotice to a stalled relay returned %v after %v, want the context's end at once, as an outage", err, took)
	}
}

func TestSendNotice_unreachableRelayIsAnOutage(t *testing.T) {
	m, err := noticemail.NewMailer(noticemail.Config{Host: relayHost, TLS: noticemail.ImplicitTLS, From: "dalbang@example.org"}, nil,
		func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Err: errors.New("refused")}
		})
	if err != nil {
		t.Fatalf("NewMailer: %v", err)
	}

	if err := m.SendNotice(t.Context(), notice()); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("SendNotice to an unreachable relay: %v, want ErrUnavailable", err)
	}
}

func TestSendNotice_refusesALineBreakInAHeader(t *testing.T) {
	s := newSetup(t, noticemail.StartTLS, true, true)

	for _, n := range []port.NoticeEmail{
		{To: "ada@example.com", Subject: "hi\r\nBcc: eve@example.net", Text: "x"},
		{To: "ada@example.com\r\nBcc: eve@example.net", Subject: "hi", Text: "x"},
		{To: "ada@example.com", Subject: "hi\nX: y", Text: "x"},
	} {
		if err := s.mailer.SendNotice(t.Context(), n); !errors.As(err, new(*port.InvalidError)) {
			t.Errorf("SendNotice(%q, %q): %v, want an *InvalidError", n.To, n.Subject, err)
		}
	}

	if c := s.relay.commands(); len(c) != 0 {
		t.Errorf("the relay received %v for refused emails", c)
	}
}

func TestNew_refusesABadRelay(t *testing.T) {
	ok := noticemail.Config{Host: relayHost, TLS: noticemail.StartTLS, From: "dalbang@example.org"}

	for name, change := range map[string]func(*noticemail.Config){
		"no tls mode":          func(c *noticemail.Config) { c.TLS = "" },
		"plain":                func(c *noticemail.Config) { c.TLS = "none" },
		"no host":              func(c *noticemail.Config) { c.Host = "" },
		"no from":              func(c *noticemail.Config) { c.From = "" },
		"port out of range":    func(c *noticemail.Config) { c.Port = 70000 },
		"username alone":       func(c *noticemail.Config) { c.Username = "dalbang" },
		"line break in from":   func(c *noticemail.Config) { c.From = "a@b\r\nRCPT TO:<x@y>" },
		"line break in a user": func(c *noticemail.Config) { c.Username, c.Password = "a\nb", "p" },
		"from no address":      func(c *noticemail.Config) { c.From = "dalbang" },
		"from two addresses":   func(c *noticemail.Config) { c.From = "a@example.org, b@example.org" },
	} {
		cfg := ok
		change(&cfg)

		if _, err := noticemail.New(cfg); err == nil {
			t.Errorf("%s: New succeeded", name)
		}
	}

	if _, err := noticemail.New(ok); err != nil {
		t.Errorf("New(a good relay): %v", err)
	}
}
