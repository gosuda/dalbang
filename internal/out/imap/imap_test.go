package imap_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	mailin "gosuda.org/dalbang/internal/out/imap"
	"gosuda.org/dalbang/internal/port"
)

const (
	host     = "imap.example.com"
	username = "ada@example.com"
)

// publicAddr is what the test resolver answers for host: a public address,
// which the test network then connects to the in-memory server.
var publicAddr = netip.MustParseAddr("203.0.113.7")

// mailServer is an in-memory IMAP server behind implicit TLS, with one
// user whose INBOX a test fills.
type mailServer struct {
	addr     string
	roots    *x509.CertPool
	user     *imapmemserver.User
	password string
	dials    atomic.Int32
}

func newMailServer(t *testing.T) *mailServer {
	t.Helper()

	cert, roots := selfSigned(t)
	s := &mailServer{roots: roots, password: rand.Text()}
	s.user = imapmemserver.NewUser(username, s.password)

	if err := s.user.Create("INBOX", nil); err != nil {
		t.Fatalf("create INBOX: %v", err)
	}

	mem := imapmemserver.New()
	mem.AddUser(s.user)

	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:   imap.CapSet{imap.CapIMAP4rev1: {}},
		Logger: log.New(io.Discard, "", 0),
	})

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	s.addr = ln.Addr().String()

	var serving sync.WaitGroup

	serving.Go(func() { _ = srv.Serve(ln) })
	t.Cleanup(func() {
		_ = srv.Close()
		serving.Wait()
	})

	return s
}

// client returns a Client whose resolver answers publicAddr for host and
// whose network connects that address to the server.
func (s *mailServer) client(roots *x509.CertPool, addr netip.Addr) *mailin.Client {
	return mailin.NewClient(
		func(_ context.Context, name string) ([]netip.Addr, error) {
			if name != host {
				return nil, errors.New("unknown host")
			}

			return []netip.Addr{addr}, nil
		},
		func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			s.dials.Add(1)

			var d net.Dialer

			return d.DialContext(ctx, "tcp", s.addr)
		},
		roots,
	)
}

func (s *mailServer) deliver(t *testing.T, raw string) {
	t.Helper()

	if _, err := s.user.Append("INBOX", literal{bytes.NewReader([]byte(raw)), int64(len(raw))}, &imap.AppendOptions{}); err != nil {
		t.Fatalf("append: %v", err)
	}
}

type literal struct {
	*bytes.Reader
	size int64
}

func (l literal) Size() int64 { return l.size }

func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("certificate: %v", err)
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(leaf)

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, roots
}

func (s *mailServer) query(after port.MailMark, max int) port.MailQuery {
	return port.MailQuery{Host: host, Port: 993, Username: username, Password: port.NewSecret([]byte(s.password)), Folder: "INBOX", After: after, Max: max}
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
	s.deliver(t, plainMail)

	first, err := s.client(s.roots, publicAddr).ReadMail(t.Context(), s.query(port.MailMark{}, 10))
	if err != nil || len(first.Messages) != 0 || first.Mark.Validity == 0 || first.Mark.UID != 1 {
		t.Fatalf("a first read = %+v, %v; want the mark of the one message there and no message", first, err)
	}
}

// TestReadMail_readsAfterTheMark: a read after a mark returns the messages
// that came since, oldest first, at most Max of them, with sender, decoded
// subject and plain text.
func TestReadMail_readsAfterTheMark(t *testing.T) {
	s := newMailServer(t)
	s.deliver(t, plainMail)
	first := s.mark(t)

	s.deliver(t, plainMail)
	s.deliver(t, multipartMail)
	s.deliver(t, plainMail)

	batch, err := s.client(s.roots, publicAddr).ReadMail(t.Context(), s.query(first, 2))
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
		s.deliver(t, plainMail)
	}

	c := s.client(s.roots, publicAddr)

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
	s.deliver(t, plainMail)
	s.deliver(t, plainMail)
	top := s.mark(t)
	c := s.client(s.roots, publicAddr)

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

	first, err := s.client(s.roots, publicAddr).ReadMail(t.Context(), s.query(port.MailMark{}, 10))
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

	_, err := s.client(s.roots, publicAddr).ReadMail(t.Context(), q)
	if !errors.Is(err, port.ErrMailSignIn) || strings.Contains(err.Error(), wrong) {
		t.Errorf("a wrong password: %v, want ErrMailSignIn without the password", err)
	}

	if _, err := s.client(x509.NewCertPool(), publicAddr).ReadMail(t.Context(), s.query(port.MailMark{}, 10)); !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("an untrusted certificate: %v, want ErrUnavailable", err)
	}

	before := s.dials.Load()
	if _, err := s.client(s.roots, netip.MustParseAddr("127.0.0.1")).ReadMail(t.Context(), s.query(port.MailMark{}, 10)); !errors.Is(err, port.ErrUnavailable) || s.dials.Load() != before {
		t.Errorf("a host on loopback: %v after %d dials, want ErrUnavailable and none", err, s.dials.Load()-before)
	}
}

// floodBytes is what floodingServer sends as the one message's body.
const floodBytes = 256 << 20

// floodingServer is an IMAP server behind implicit TLS that answers a
// FETCH with a body of floodBytes, whatever part of it was asked for, and
// counts what it got to send.
type floodingServer struct {
	addr  string
	roots *x509.CertPool
	sent  atomic.Int64
}

func newFloodingServer(t *testing.T) *floodingServer {
	t.Helper()

	cert, roots := selfSigned(t)
	s := &floodingServer{roots: roots}

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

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
	via := &mailServer{addr: s.addr, roots: s.roots, password: rand.Text()}

	_, err := via.client(s.roots, publicAddr).ReadMail(t.Context(), via.query(port.MailMark{Validity: 7}, 1))
	if !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("a flood: %v, want ErrUnavailable", err)
	}

	// What the server got to send bounds what the client read, past what
	// the connection's buffers held.
	if sent := s.sent.Load(); sent > 16<<20 {
		t.Errorf("the client took %d bytes of a %d-byte flood, want at most 16 MiB", sent, floodBytes)
	}
}
