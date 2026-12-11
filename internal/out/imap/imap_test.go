package imap_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"gosuda.org/dalbang/internal/fake/mailserver"
	"gosuda.org/dalbang/internal/out/egress"
	mailin "gosuda.org/dalbang/internal/out/imap"
	"gosuda.org/dalbang/internal/port"
)

// publicAddr is what the test resolver answers for the server's host: a
// public address, which the test network then connects to the server.
var publicAddr = netip.MustParseAddr("203.0.113.7")

// mailServer is a mailserver.Server whose IMAP side, at addr, a test's
// client reaches, counting its dials.
type mailServer struct {
	*mailserver.Server
	addr  string
	dials atomic.Int32
}

func newMailServer(t *testing.T) *mailServer {
	t.Helper()

	srv := mailserver.Start(t)

	return &mailServer{Server: srv, addr: srv.IMAPAddr()}
}

// client returns a Client whose resolver answers addr for the server's
// host and whose network connects that address to the server.
func (s *mailServer) client(roots *x509.CertPool, addr netip.Addr) *mailin.Client {
	return mailin.New(egress.New(func(_ context.Context, name string) ([]netip.Addr, error) {
		if name != mailserver.Host {
			return nil, errors.New("unknown host")
		}

		return []netip.Addr{addr}, nil
	}, func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
		s.dials.Add(1)

		var d net.Dialer

		return d.DialContext(ctx, "tcp", s.addr)
	}), roots)
}

func (s *mailServer) query(after port.MailMark, max int) port.MailQuery {
	return port.MailQuery{Host: mailserver.Host, Port: 993, Username: s.Username, Password: port.NewSecret([]byte(s.Password)), Folder: "INBOX", After: after, Max: max}
}

const (
	plainMail = "From: Boss <boss@corp.example.com>\r\nSubject: Invoice 42\r\nDate: Wed, 09 Dec 2026 09:00:00 +0000\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\nPay invoice 42 today.\r\n"
	multipartMail = "From: shop@else.example.net\r\nSubject: =?utf-8?q?Caf=C3=A9_sale?=\r\nDate: Wed, 09 Dec 2026 10:00:00 +0000\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=b1\r\n\r\n" +
		"--b1\r\nContent-Type: text/html\r\n\r\n<p>HTML only</p>\r\n" +
		"--b1\r\nContent-Type: text/plain; charset=iso-8859-1\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nCaf=E9 sale\r\n--b1--\r\n"
)

// TestReadMail_firstReadOnlyMarks: a read with the zero mark returns the
// folder's mark and none of the messages already there.
func TestReadMail_firstReadOnlyMarks(t *testing.T) {
	s := newMailServer(t)
	s.Deliver(t, plainMail)

	first, err := s.client(s.Roots, publicAddr).ReadMail(t.Context(), s.query(port.MailMark{}, 10))
	if err != nil || len(first.Messages) != 0 || first.Mark.Validity == 0 || first.Mark.UID != 1 {
		t.Fatalf("a first read = %+v, %v; want the mark of the one message there and no message", first, err)
	}
}

// TestReadMail_readsAfterTheMark: a read after a mark returns the messages
// that came since, oldest first, at most Max of them, with sender, decoded
// subject and plain text.
func TestReadMail_readsAfterTheMark(t *testing.T) {
	s := newMailServer(t)
	s.Deliver(t, plainMail)
	first := s.mark(t)

	s.Deliver(t, plainMail)
	s.Deliver(t, multipartMail)
	s.Deliver(t, plainMail)

	batch, err := s.client(s.Roots, publicAddr).ReadMail(t.Context(), s.query(first, 2))
	if err != nil || len(batch.Messages) != 2 || batch.Mark.UID != 3 {
		t.Fatalf("the read = %+v, %v; want 2 messages up to UID 3", batch, err)
	}

	wantMessage(t, batch.Messages[0], port.MailMessage{From: "boss@corp.example.com", Subject: "Invoice 42", Text: "Pay invoice 42 today."})
	wantMessage(t, batch.Messages[1], port.MailMessage{From: "shop@else.example.net", Subject: "Café sale", Text: "Café sale"})

	if strings.Contains(string(batch.Messages[1].Text), "HTML only") {
		t.Errorf("the multipart message's text is %q, want only its plain part", batch.Messages[1].Text)
	}
}

// wantMessage checks got against want's sender and subject, and that its
// text holds want's.
func wantMessage(t *testing.T, got, want port.MailMessage) {
	t.Helper()

	if got.From != want.From || got.Subject != want.Subject || !strings.Contains(string(got.Text), string(want.Text)) {
		t.Errorf("the message is %+v, want from %s, subject %q and text holding %q", got, want.From, want.Subject, want.Text)
	}
}

// TestReadMail_pagesThroughAFlood: a folder with more new messages than
// Max is read Max at a time, each read going on from the last one's mark
// until none is left.
func TestReadMail_pagesThroughAFlood(t *testing.T) {
	s := newMailServer(t)
	mark := s.mark(t)

	for range 5 {
		s.Deliver(t, plainMail)
	}

	c := s.client(s.Roots, publicAddr)

	var sizes []int

	for range 4 {
		batch, err := c.ReadMail(t.Context(), s.query(mark, 2))
		if err != nil {
			t.Fatalf("ReadMail: %v", err)
		}

		sizes, mark = append(sizes, len(batch.Messages)), batch.Mark
	}

	if !slices.Equal(sizes, []int{2, 2, 1, 0}) || mark.UID != 5 {
		t.Errorf("the reads returned %v messages up to UID %d, want 2, 2, 1 and 0 up to UID 5", sizes, mark.UID)
	}
}

// TestReadMail_staleOrNewestMark: a read at the newest mark returns no
// message, and one with another UIDVALIDITY returns the folder's mark and
// no message.
func TestReadMail_staleOrNewestMark(t *testing.T) {
	s := newMailServer(t)
	s.Deliver(t, plainMail)
	s.Deliver(t, plainMail)
	top := s.mark(t)
	c := s.client(s.Roots, publicAddr)

	for name, after := range map[string]port.MailMark{"newest": top, "stale": {Validity: top.Validity + 1, UID: 1}} {
		batch, err := c.ReadMail(t.Context(), s.query(after, 10))
		if err != nil || len(batch.Messages) != 0 || batch.Mark != top {
			t.Errorf("a read at the %s mark = %+v, %v; want mark %+v and no message", name, batch, err, top)
		}
	}
}

// mark returns the folder's mark, as a first read returns it.
func (s *mailServer) mark(t *testing.T) port.MailMark {
	t.Helper()

	first, err := s.client(s.Roots, publicAddr).ReadMail(t.Context(), s.query(port.MailMark{}, 10))
	if err != nil {
		t.Fatalf("ReadMail: %v", err)
	}

	return first.Mark
}

// TestReadMail_refusals: a wrong password is a refused sign-in whose error
// does not carry it; a server whose certificate the roots do not trust and
// a host that resolves to a private address are unavailable, the second
// without a connection.
func TestReadMail_refusals(t *testing.T) {
	s := newMailServer(t)

	q := s.query(port.MailMark{}, 10)
	wrong := rand.Text()
	q.Password = port.NewSecret([]byte(wrong))

	_, err := s.client(s.Roots, publicAddr).ReadMail(t.Context(), q)
	if !errors.Is(err, port.ErrMailSignIn) || strings.Contains(err.Error(), wrong) {
		t.Errorf("a wrong password: %v, want ErrMailSignIn without the password", err)
	}

	if _, err := s.client(x509.NewCertPool(), publicAddr).ReadMail(t.Context(), s.query(port.MailMark{}, 10)); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("an untrusted certificate: %v, want ErrUnavailable", err)
	}

	before := s.dials.Load()
	if _, err := s.client(s.Roots, netip.MustParseAddr("127.0.0.1")).ReadMail(t.Context(), s.query(port.MailMark{}, 10)); !errors.Is(err, port.ErrUnavailable) || s.dials.Load() != before {
		t.Errorf("a host on loopback: %v after %d dials, want ErrUnavailable and none", err, s.dials.Load()-before)
	}
}

// TestReadMail_passingRefusalIsUnavailable: a NO to LOGIN whose RFC 5530
// code says the server cannot sign anyone in now is unavailable, so the
// read is tried again; one that says the login is wrong, or names no
// code, is a refused sign-in.
func TestReadMail_passingRefusalIsUnavailable(t *testing.T) {
	for answer, want := range map[string]error{
		"NO [UNAVAILABLE] Temporary authentication failure": port.ErrUnavailable,
		"NO [INUSE] Mailbox in use":                         port.ErrUnavailable,
		"NO [LIMIT] Too many simultaneous connections":      port.ErrUnavailable,
		"NO [SERVERBUG] Try again later":                    port.ErrUnavailable,
		"NO [AUTHENTICATIONFAILED] Authentication failed":   port.ErrMailSignIn,
		"NO [EXPIRED] Change your password":                 port.ErrMailSignIn,
		"NO Login failed":                                   port.ErrMailSignIn,
	} {
		t.Run(answer, func(t *testing.T) {
			s := newMailServer(t)
			ln := s.Listen(t)
			s.addr = ln.Addr().String()

			var serving sync.WaitGroup

			serving.Go(func() {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()

				refuseLogin(conn, answer)
			})
			t.Cleanup(func() {
				_ = ln.Close()
				serving.Wait()
			})

			_, err := s.client(s.Roots, publicAddr).ReadMail(t.Context(), s.query(port.MailMark{}, 10))
			if !errors.Is(err, want) {
				t.Errorf("a LOGIN answered %q: %v, want %v", answer, err, want)
			}
		})
	}
}

// refuseLogin serves IMAP on conn, answering LOGIN with answer and every
// other command OK.
func refuseLogin(conn net.Conn, answer string) {
	lines := bufio.NewReader(conn)
	_, _ = io.WriteString(conn, "* OK [CAPABILITY IMAP4rev1] ready\r\n")

	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}

		tag, command, _ := strings.Cut(strings.TrimSpace(line), " ")

		reply := tag + " OK done\r\n"
		if strings.HasPrefix(strings.ToUpper(command), "LOGIN") {
			reply = tag + " " + answer + "\r\n"
		}

		if _, err := io.WriteString(conn, reply); err != nil {
			return
		}
	}
}

// floodBytes is what floodingServer sends as the one message's body.
const floodBytes = 256 << 20

// floodingServer is an IMAP server behind implicit TLS that answers a
// FETCH with a body of floodBytes, whatever part of it was asked for, and
// counts what it got to send.
type floodingServer struct {
	*mailserver.Server
	addr string
	sent atomic.Int64
}

func newFloodingServer(t *testing.T) *floodingServer {
	t.Helper()

	s := &floodingServer{Server: mailserver.Start(t)}
	ln := s.Listen(t)
	s.addr = ln.Addr().String()

	var serving sync.WaitGroup

	serving.Go(func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		s.serve(conn)
	})
	t.Cleanup(func() {
		_ = ln.Close()
		serving.Wait()
	})

	return s
}

func (s *floodingServer) serve(conn net.Conn) {
	lines := bufio.NewReader(conn)
	_, _ = io.WriteString(conn, "* OK [CAPABILITY IMAP4rev1] ready\r\n")

	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}

		tag, command, _ := strings.Cut(strings.TrimSpace(line), " ")

		answer, ok := s.answer(conn, strings.ToUpper(command))
		if !ok {
			return
		}

		if _, err := io.WriteString(conn, answer+tag+" OK done\r\n"); err != nil {
			return
		}
	}
}

// answer writes, or returns, the untagged answers to command, and reports
// whether the connection still serves.
func (s *floodingServer) answer(conn net.Conn, command string) (string, bool) {
	switch {
	case strings.HasPrefix(command, "SELECT"), strings.HasPrefix(command, "EXAMINE"):
		return "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] ok\r\n* OK [UIDNEXT 2] ok\r\n", true
	case strings.HasPrefix(command, "UID SEARCH"):
		return "* SEARCH 1\r\n", true
	case strings.HasPrefix(command, "UID FETCH"):
		return "", s.flood(conn)
	default:
		return "", true
	}
}

// flood sends the one message, and reports whether all of it went.
func (s *floodingServer) flood(conn net.Conn) bool {
	if _, err := fmt.Fprintf(conn, "* 1 FETCH (UID 1 BODY[] {%d}\r\n", floodBytes); err != nil {
		return false
	}

	chunk := bytes.Repeat([]byte("a"), 64<<10)
	for s.sent.Load() < floodBytes {
		n, err := conn.Write(chunk)
		s.sent.Add(int64(n))

		if err != nil {
			return false
		}
	}

	_, err := io.WriteString(conn, ")\r\n")

	return err == nil
}

// TestReadMail_boundsWhatTheServerSends: a server that answers a fetch of
// one message with far more than the part asked for fails the read before
// the client has taken more than the messages it fetches, plus headroom.
func TestReadMail_boundsWhatTheServerSends(t *testing.T) {
	s := newFloodingServer(t)
	// A mailServer of the flood's address dials it and makes the query.
	via := &mailServer{Server: s.Server, addr: s.addr}

	_, err := via.client(s.Roots, publicAddr).ReadMail(t.Context(), via.query(port.MailMark{Validity: 7}, 1))
	if !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("a flood: %v, want ErrUnavailable", err)
	}

	// What the server got to send bounds what the client read, past what
	// the connection's buffers held.
	if sent := s.sent.Load(); sent > 16<<20 {
		t.Errorf("the client took %d bytes of a %d-byte flood, want at most 16 MiB", sent, floodBytes)
	}
}

// TestReadMail_messageID: a message's Message-ID is the header's value when
// it is one token of printable ASCII, folding undone, and empty when it is
// missing or carries anything else. The messages are the recorded fixtures of
// testdata/messageid; the wanted values are read off them by hand.
func TestReadMail_messageID(t *testing.T) {
	cases := []struct{ fixture, want string }{
		{"rfc5322-a1-1.eml", "<1234@local.machine.example>"},
		{"rfc5322-a5.eml", "<testabcd.1234@silly.test>"},
		{"folded.eml", "<folded.42@example.com>"},
		{"comment.eml", ""},
		{"smuggled.eml", ""},
		{"non-ascii.eml", ""},
		{"missing.eml", ""},
	}

	s := newMailServer(t)
	mark := s.mark(t)

	for _, c := range cases {
		raw, err := os.ReadFile(filepath.Join("testdata", "messageid", c.fixture))
		if err != nil {
			t.Fatalf("read %s: %v", c.fixture, err)
		}

		s.Deliver(t, string(raw))
	}

	batch, err := s.client(s.Roots, publicAddr).ReadMail(t.Context(), s.query(mark, len(cases)))
	if err != nil || len(batch.Messages) != len(cases) {
		t.Fatalf("the read = %d messages, %v; want %d", len(batch.Messages), err, len(cases))
	}

	for i, c := range cases {
		if got := batch.Messages[i].MessageID; got != c.want {
			t.Errorf("the Message-ID of %s is %q, want %q", c.fixture, got, c.want)
		}
	}
}

// TestReadMail_marksACutText: a text past port.MaxMailTextBytes, and the
// text of a message of one part that the fetch cut short, come cut and say
// so; the whole text of a part that ends before the fetch was cut, and of a
// short message, say they are whole.
func TestReadMail_marksACutText(t *testing.T) {
	header := "From: shop@else.example.net\r\nSubject: Long\r\nDate: Wed, 09 Dec 2026 10:00:00 +0000\r\n"
	long := header + "Content-Type: text/plain; charset=utf-8\r\n\r\n" + strings.Repeat("x", port.MaxMailTextBytes+10) + "\r\n"
	huge := header + "Content-Type: text/plain; charset=utf-8\r\n\r\n" + strings.Repeat("y", 2<<20) + "\r\n"
	attached := header + "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b1\r\n\r\n" +
		"--b1\r\nContent-Type: text/plain\r\n\r\nSee the file.\r\n" +
		"--b1\r\nContent-Type: application/octet-stream\r\n\r\n" + strings.Repeat("z", 2<<20) + "\r\n--b1--\r\n"

	s := newMailServer(t)
	mark := s.mark(t)

	for _, m := range []string{long, huge, attached, plainMail} {
		s.Deliver(t, m)
	}

	batch, err := s.client(s.Roots, publicAddr).ReadMail(t.Context(), s.query(mark, 4))
	if err != nil || len(batch.Messages) != 4 {
		t.Fatalf("the read = %d messages, %v; want 4", len(batch.Messages), err)
	}

	for i, want := range []struct {
		cut   bool
		bytes int
	}{{true, port.MaxMailTextBytes}, {true, -1}, {false, len("See the file.")}, {false, len("Pay invoice 42 today.")}} {
		got := batch.Messages[i]
		if got.Cut != want.cut || (want.bytes >= 0 && len(strings.TrimSpace(string(got.Text))) != want.bytes) {
			t.Errorf("message %d: cut %v, %d bytes of text; want cut %v and %d bytes", i, got.Cut, len(got.Text), want.cut, want.bytes)
		}
	}
}
