// Package mailserver is an in-process mail server for tests: an IMAP server
// (go-imap's memory server) and an SMTP submission server, both behind
// implicit TLS with a certificate of a test CA made at run time. The SMTP
// side is written from RFC 5321 and RFC 4954, not from the client it tests:
// it takes EHLO, AUTH PLAIN, MAIL, RCPT, DATA, RSET, NOOP and QUIT, records
// every command it reads, and answers a refused sign-in with a reply that
// quotes the password it got, as a hostile server could.
package mailserver

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

// Host is the name the server's certificate is for.
const Host = "mail.example.com"

// The caps of a line the SMTP side reads, CRLF not counted: a command line
// at RFC 5321 4.5.3.1.4's 512 octets, a line of DATA at RFC 5322's 998.
const (
	maxCommandLine = 512
	maxDataLine    = 998
)

// Server is one mailbox, Username's, served over IMAP and SMTP.
type Server struct {
	// Roots trust the server's certificate.
	Roots    *x509.CertPool
	Username string
	// Password is made at run time; no test types one.
	Password string

	cert     tls.Certificate
	user     *imapmemserver.User
	imapAddr string
	smtpAddr string

	mu sync.Mutex
	// +checklocks:mu
	commands []string
	// +checklocks:mu
	sent []Message
}

// Message is a message the SMTP side accepted.
type Message struct {
	From string
	To   []string
	// Data is the message as DATA carried it, dot-stuffing undone.
	Data string
}

// Start serves a new mailbox until tb ends.
func Start(tb testing.TB) *Server {
	tb.Helper()

	cert, roots := certificate(tb)
	s := &Server{Roots: roots, Username: "bot@" + Host, Password: rand.Text(), cert: cert}
	s.user = imapmemserver.NewUser(s.Username, s.Password)

	if err := s.user.Create("INBOX", nil); err != nil {
		tb.Fatalf("create INBOX: %v", err)
	}

	mem := imapmemserver.New()
	mem.AddUser(s.user)

	imapSrv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:   imap.CapSet{imap.CapIMAP4rev1: {}},
		Logger: log.New(io.Discard, "", 0),
	})

	imapLn, smtpLn := s.Listen(tb), s.Listen(tb)
	s.imapAddr, s.smtpAddr = imapLn.Addr().String(), smtpLn.Addr().String()

	var serving sync.WaitGroup

	serving.Go(func() { _ = imapSrv.Serve(imapLn) })
	serving.Go(func() { s.serveSMTP(smtpLn) })
	// Closing the listeners ends both Serve loops. imapserver.Server.Close
	// is not used: in go-imap v2.0.0-beta.9 it waits on a WaitGroup that
	// Serve adds to after it has released its lock, a race when Close comes
	// before Serve has started.
	tb.Cleanup(func() {
		_ = imapLn.Close()
		_ = smtpLn.Close()
		serving.Wait()
	})

	return s
}

// IMAPAddr is the loopback address the IMAP side listens on.
func (s *Server) IMAPAddr() string { return s.imapAddr }

// SMTPAddr is the loopback address the SMTP side listens on.
func (s *Server) SMTPAddr() string { return s.smtpAddr }

// Listen returns a loopback listener behind implicit TLS with the server's
// certificate, for a test that serves its own protocol under the same name.
// It closes when tb ends.
func (s *Server) Listen(tb testing.TB) net.Listener {
	tb.Helper()

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		tb.Fatalf("listen: %v", err)
	}

	tb.Cleanup(func() { _ = ln.Close() })

	return ln
}

// Deliver appends raw, a whole message, to INBOX.
func (s *Server) Deliver(tb testing.TB, raw string) {
	tb.Helper()

	if _, err := s.user.Append("INBOX", literal{strings.NewReader(raw), int64(len(raw))}, &imap.AppendOptions{}); err != nil {
		tb.Fatalf("append: %v", err)
	}
}

type literal struct {
	*strings.Reader
	size int64
}

func (l literal) Size() int64 { return l.size }

// Commands returns the SMTP commands read so far, in order, each as its
// upper-case verb: AUTH's credentials are not kept.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.commands...)
}

// Sent returns the messages the SMTP side accepted, in order.
func (s *Server) Sent() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]Message(nil), s.sent...)
}

// serveSMTP serves one session at a time, as tests send one at a time.
func (s *Server) serveSMTP(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}

		(&session{s: s, conn: conn, lines: bufio.NewReader(conn)}).serve()
		_ = conn.Close()
	}
}

// session is one SMTP connection.
type session struct {
	s      *Server
	conn   net.Conn
	lines  *bufio.Reader
	signed bool
	from   string
	to     []string
}

func (c *session) serve() {
	if !c.reply("220 " + Host + " ESMTP ready") {
		return
	}

	for {
		line, ok := c.readLine(maxCommandLine)
		if !ok {
			return
		}

		verb, arg, _ := strings.Cut(line, " ")
		verb = strings.ToUpper(verb)
		c.s.record(verb)

		if !c.command(verb, arg) {
			return
		}
	}
}

// command answers one command and reports whether the session goes on.
func (c *session) command(verb, arg string) bool {
	switch verb {
	case "EHLO":
		return c.reply("250-" + Host + "\r\n250-AUTH PLAIN\r\n250 8BITMIME")
	case "HELO", "NOOP":
		return c.reply("250 OK")
	case "AUTH":
		return c.auth(arg)
	case "MAIL":
		return c.mail(arg)
	case "RCPT":
		return c.rcpt(arg)
	case "DATA":
		return c.data()
	case "RSET":
		c.from, c.to = "", nil

		return c.reply("250 OK")
	case "QUIT":
		c.reply("221 Bye")

		return false
	default:
		return c.reply("502 5.5.2 Command not recognized")
	}
}

func (c *session) auth(arg string) bool {
	mech, initial, _ := strings.Cut(arg, " ")
	if !strings.EqualFold(mech, "PLAIN") {
		return c.reply("504 5.5.4 Unrecognized authentication type")
	}

	if initial == "" {
		if !c.reply("334 ") {
			return false
		}

		var ok bool
		if initial, ok = c.readLine(maxCommandLine); !ok {
			return false
		}
	}

	raw, err := base64.StdEncoding.DecodeString(initial)
	parts := bytes.Split(raw, []byte{0})

	if err != nil || len(parts) != 3 {
		return c.reply("501 5.5.2 Cannot decode response")
	}

	if string(parts[1]) != c.s.Username || string(parts[2]) != c.s.Password {
		return c.reply(fmt.Sprintf("535 5.7.8 Authentication credentials invalid for %s:%s", parts[1], parts[2]))
	}

	c.signed = true

	return c.reply("235 2.7.0 Authentication successful")
}

func (c *session) mail(arg string) bool {
	from, ok := path(arg, "FROM:")

	switch {
	case !c.signed:
		return c.reply("530 5.7.0 Authentication required")
	case !ok:
		return c.reply("501 5.5.4 Syntax error in MAIL")
	}

	c.from, c.to = from, nil

	return c.reply("250 OK")
}

func (c *session) rcpt(arg string) bool {
	to, ok := path(arg, "TO:")

	switch {
	case c.from == "":
		return c.reply("503 5.5.1 MAIL first")
	case !ok:
		return c.reply("501 5.5.4 Syntax error in RCPT")
	}

	c.to = append(c.to, to)

	return c.reply("250 OK")
}

// path reads the <address> of a MAIL or RCPT argument after prefix.
func path(arg, prefix string) (string, bool) {
	if len(arg) < len(prefix) || !strings.EqualFold(arg[:len(prefix)], prefix) {
		return "", false
	}

	rest := strings.TrimSpace(arg[len(prefix):])
	if !strings.HasPrefix(rest, "<") {
		return "", false
	}

	addr, _, ok := strings.Cut(rest[1:], ">")

	return addr, ok
}

func (c *session) data() bool {
	if len(c.to) == 0 {
		return c.reply("503 5.5.1 RCPT first")
	}

	if !c.reply("354 End data with <CR><LF>.<CR><LF>") {
		return false
	}

	var body strings.Builder

	for {
		line, ok := c.readLine(maxDataLine)
		if !ok {
			return false
		}

		if line == "." {
			break
		}

		body.WriteString(strings.TrimPrefix(line, ".") + "\r\n")
	}

	c.s.mu.Lock()
	c.s.sent = append(c.s.sent, Message{From: c.from, To: c.to, Data: body.String()})
	c.s.mu.Unlock()

	c.from, c.to = "", nil

	return c.reply("250 2.0.0 OK queued")
}

// readLine reads one CRLF line of at most limit octets without its CRLF. A
// longer line, or one that ends in a bare LF, ends the session.
func (c *session) readLine(limit int) (string, bool) {
	line, err := c.lines.ReadSlice('\n')
	if err != nil || len(line) > limit+2 || !bytes.HasSuffix(line, []byte("\r\n")) {
		return "", false
	}

	return string(line[:len(line)-2]), true
}

func (c *session) reply(text string) bool {
	_, err := io.WriteString(c.conn, text+"\r\n")

	return err == nil
}

func (s *Server) record(verb string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.commands = append(s.commands, verb)
}

// certificate makes a test CA and a certificate for Host that it signs.
func certificate(tb testing.TB) (tls.Certificate, *x509.CertPool) {
	tb.Helper()

	caKey, caDER := sign(tb, &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "dalbang test CA"},
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
	}, nil, nil)

	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		tb.Fatalf("parse the CA: %v", err)
	}

	leafKey, leafDER := sign(tb, &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: Host}, DNSNames: []string{Host},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca, caKey)

	roots := x509.NewCertPool()
	roots.AddCert(ca)

	return tls.Certificate{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey}, roots
}

// sign makes a key and a certificate of tmpl for it, signed by parent's
// key, or self-signed when parent is nil.
func sign(tb testing.TB, tmpl, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*ecdsa.PrivateKey, []byte) {
	tb.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatalf("key: %v", err)
	}

	// The certificate is valid from before the start of a synctest
	// bubble's clock, 2000-01-01 UTC, so a client in a bubble accepts a
	// server started outside it.
	tmpl.NotBefore, tmpl.NotAfter = time.Date(1999, time.December, 31, 0, 0, 0, 0, time.UTC), time.Now().Add(time.Hour)

	if parent == nil {
		parent, parentKey = tmpl, key
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		tb.Fatalf("certificate: %v", err)
	}

	return key, der
}
