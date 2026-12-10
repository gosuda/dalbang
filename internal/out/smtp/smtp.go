// Package smtp sends a mailbox channel's replies over SMTP with implicit TLS
// (RFC 8314), signing in with AUTH PLAIN. It hides the SMTP client, the
// guard that keeps connections to public addresses, and the composing of a
// plain-text reply that no header field of it can break out of.
package smtp

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/port"
)

const (
	// sessionTimeout bounds a whole session: connection, sign-in and
	// sending.
	sessionTimeout = time.Minute
	// maxReplyBytes caps what a session reads from the server; its answers
	// are short lines, and a server that floods them fails the session.
	maxReplyBytes = 64 << 10
	// maxHeaderLine is RFC 5322's cap of a line, CRLF not counted.
	maxHeaderLine = 998
	// maxMessageIDBytes caps In-Reply-To at the longest thread a
	// port.ChannelAddress takes.
	maxMessageIDBytes = 512
)

// Client sends mail, connecting to public addresses only.
type Client struct {
	dialer egress.Dialer
	// roots verify the server's certificate; nil uses the host's.
	roots *x509.CertPool
}

var _ port.MailSender = (*Client)(nil)

// New returns a Client that connects through dialer and verifies the
// server's certificate with roots, or with the host's roots when roots is
// nil.
func New(dialer egress.Dialer, roots *x509.CertPool) *Client {
	return &Client{dialer: dialer, roots: roots}
}

// CheckSMTP signs in to l's server and sends nothing. A refused sign-in
// fails with ErrChannelCredentials, any other failure with ErrUnavailable.
// No error carries the password or the server's words.
func (c *Client) CheckSMTP(ctx context.Context, l port.SMTPLogin) error {
	return c.session(ctx, l, func(*smtp.Client) error { return nil })
}

// SendMail sends m as a plain-text reply, failing as CheckSMTP does. A
// header field of m that is not one line fails with an *InvalidError before
// any connection is made.
func (c *Client) SendMail(ctx context.Context, l port.SMTPLogin, m port.OutgoingMail) error {
	msg, err := compose(m, time.Now())
	if err != nil {
		return err
	}

	return c.session(ctx, l, func(client *smtp.Client) error {
		if err := client.Mail(m.From); err != nil {
			return err
		}

		if err := client.Rcpt(m.To); err != nil {
			return err
		}

		w, err := client.Data()
		if err != nil {
			return err
		}

		if _, err := w.Write(msg); err != nil {
			return errors.Join(err, w.Close())
		}

		return w.Close()
	})
}

// session signs in to l's server, runs send and quits.
func (c *Client) session(ctx context.Context, l port.SMTPLogin, send func(*smtp.Client) error) error {
	ctx, cancel := context.WithTimeout(ctx, sessionTimeout)
	defer cancel()

	conn, err := c.dialPublic(ctx, l.Host, l.Port)
	if err != nil {
		return fmt.Errorf("%w: connect to %s:%d: %w", port.ErrUnavailable, l.Host, l.Port, err)
	}

	tlsConn := tls.Client(&cappedConn{Conn: conn, left: maxReplyBytes}, &tls.Config{ServerName: l.Host, RootCAs: c.roots, MinVersion: tls.VersionTLS12})
	defer func() { _ = tlsConn.Close() }()
	defer context.AfterFunc(ctx, func() { _ = tlsConn.Close() })()

	// From here on an error says only which step failed: the server's
	// answers can echo what it was sent, and none is quoted.
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("%w: TLS with %s failed", port.ErrUnavailable, l.Host)
	}

	client, err := smtp.NewClient(tlsConn, l.Host)
	if err != nil {
		return fmt.Errorf("%w: %s did not greet", port.ErrUnavailable, l.Host)
	}

	if err := signIn(client, l); err != nil {
		return err
	}

	if err := send(client); err != nil {
		return fmt.Errorf("%w: %s did not take the message", port.ErrUnavailable, l.Host)
	}

	// The message is taken; a failed QUIT loses nothing.
	_ = client.Quit()

	return nil
}

// signIn authenticates with AUTH PLAIN. RFC 4954 answers bad credentials
// with 535, and a mechanism or credential the server will not take, such
// as a password where it wants an app password, with 534.
func signIn(client *smtp.Client, l port.SMTPLogin) error {
	err := l.Password.Use(func(password []byte) error {
		return client.Auth(smtp.PlainAuth("", l.Username, string(password), l.Host))
	})

	var refused *textproto.Error

	switch {
	case errors.As(err, &refused) && (refused.Code == 534 || refused.Code == 535):
		return fmt.Errorf("%w: %s", port.ErrChannelCredentials, l.Host)
	case err != nil:
		return fmt.Errorf("%w: sign in to %s: the exchange failed", port.ErrUnavailable, l.Host)
	default:
		return nil
	}
}

// compose writes m as an RFC 5322 message with a quoted-printable UTF-8
// body. It refuses an address that is not one bare addr-spec, a subject that
// is not one line, and an In-Reply-To that is not one token, so nothing in
// m adds a header or a recipient.
func compose(m port.OutgoingMail, now time.Time) ([]byte, error) {
	domain, subject, err := checkFields(m)
	if err != nil {
		return nil, err
	}

	var b strings.Builder

	header := func(name, value string) { b.WriteString(name + ": " + value + "\r\n") }

	header("From", m.From)
	header("To", m.To)
	header("Subject", subject)
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", "<"+rand.Text()+"@"+domain+">")

	if m.InReplyTo != "" {
		header("In-Reply-To", m.InReplyTo)
		header("References", m.InReplyTo)
	}

	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	b.WriteString("\r\n")

	body := quotedprintable.NewWriter(&b)
	if _, err := body.Write([]byte(m.Text)); err != nil {
		return nil, err
	}

	if err := body.Close(); err != nil {
		return nil, err
	}

	return []byte(b.String()), nil
}

// checkFields checks every header field of m and returns the domain of its
// From address and the encoded subject of the reply.
func checkFields(m port.OutgoingMail) (string, string, error) {
	subject := encodeSubject(replySubject(m.Subject))

	err := errors.Join(
		checkAddress("from", m.From),
		checkAddress("to", m.To),
		checkSubject(m.Subject, subject),
		checkInReplyTo(m.InReplyTo),
	)
	if err != nil {
		return "", "", err
	}

	_, domain, _ := strings.Cut(m.From, "@")

	return domain, subject, nil
}

func checkAddress(field, value string) error {
	if !bareAddress(value) {
		return &port.InvalidError{Field: field, Reason: "must be one address such as bot@example.com"}
	}

	return nil
}

// checkSubject checks subject, and encoded, the header value it becomes.
func checkSubject(subject, encoded string) error {
	if !utf8.ValidString(subject) || strings.ContainsFunc(subject, isControl) || !fitsLines("Subject: "+encoded) {
		return &port.InvalidError{Field: "subject", Reason: fmt.Sprintf("must be one line of text whose header lines fit %d characters", maxHeaderLine)}
	}

	return nil
}

func checkInReplyTo(id string) error {
	if id != "" && (len(id) > maxMessageIDBytes || strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r > '~' })) {
		return &port.InvalidError{Field: "in_reply_to", Reason: "must be one Message-ID such as <id@example.com>"}
	}

	return nil
}

// fitsLines reports whether every line of header fits maxHeaderLine.
func fitsLines(header string) bool {
	for line := range strings.SplitSeq(header, "\r\n") {
		if len(line) > maxHeaderLine {
			return false
		}
	}

	return true
}

// bareAddress reports whether s is an addr-spec alone, with no display
// name, comment, space or control character.
func bareAddress(s string) bool {
	a, err := mail.ParseAddress(s)

	return err == nil && a.Name == "" && a.Address == s && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

func isControl(r rune) bool { return r < ' ' || r == 0x7f }

// replySubject is subject as a reply's: "Re: " before it, unless it
// starts with one.
func replySubject(subject string) string {
	if len(subject) >= 3 && strings.EqualFold(subject[:3], "re:") {
		return subject
	}

	return strings.TrimSpace("Re: " + subject)
}

// subjectChunk is how many bytes of an ASCII subject go in one RFC 2047
// word, whose base64 then keeps the word within RFC 2047's 75 characters.
const subjectChunk = 45

// encodeSubject encodes subject as its header's value, every line within
// RFC 5322's cap: a subject that is not ASCII as RFC 2047 words, one per
// folded line; an ASCII one as it is while it fits one line, and past that
// as base64 words, one per folded line, since an ASCII run may hold no
// space to fold at.
func encodeSubject(subject string) string {
	if q := mime.QEncoding.Encode("utf-8", subject); q != subject {
		return strings.ReplaceAll(q, "?= =?", "?=\r\n =?")
	}

	if fitsLines("Subject: " + subject) {
		return subject
	}

	words := make([]string, 0, len(subject)/subjectChunk+1)
	for rest := subject; rest != ""; {
		n := min(len(rest), subjectChunk)
		words = append(words, "=?utf-8?b?"+base64.StdEncoding.EncodeToString([]byte(rest[:n]))+"?=")
		rest = rest[n:]
	}

	return strings.Join(words, "\r\n ")
}

// errTooMuch fails a session whose server sent more than its answers take.
var errTooMuch = errors.New("the server sent more than a session reads")

// cappedConn is a connection that reads at most left more bytes, and then
// fails every read with errTooMuch.
type cappedConn struct {
	net.Conn
	left int64
}

func (c *cappedConn) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errTooMuch
	}

	n, err := c.Conn.Read(p[:min(int64(len(p)), c.left)])
	c.left -= int64(n)

	return n, err
}

// dialPublic connects to host only when every address it resolves to is
// public, as egress.Dialer checks.
func (c *Client) dialPublic(ctx context.Context, host string, port int) (net.Conn, error) {
	if port < 1 || port > math.MaxUint16 {
		return nil, fmt.Errorf("port %d is not a TCP port", port)
	}

	return c.dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
}
