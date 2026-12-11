// Package noticemail sends the server's notification emails through the
// SMTP submission relay the operator configured (RFC 6409): over TLS whose
// certificate it verifies, implicit or through STARTTLS, signing in only
// over that TLS. It hides the SMTP dialogue and the message format.
package noticemail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TLSMode is how the relay's connection gets its TLS.
type TLSMode string

const (
	// ImplicitTLS opens TLS before any SMTP, on port 465 by default
	// (RFC 8314 section 3.3).
	ImplicitTLS TLSMode = "implicit"
	// StartTLS upgrades the connection with STARTTLS before anything else,
	// on port 587 by default, and fails when the relay does not offer it.
	StartTLS TLSMode = "starttls"
)

// sendTimeout bounds one email, the connection included.
const sendTimeout = time.Minute

// Config is the relay the operator configured.
type Config struct {
	Host string
	// Port is the relay's port; 0 takes the TLS mode's default.
	Port int
	TLS  TLSMode
	// Username and Password sign in with AUTH PLAIN; both empty send
	// without signing in.
	Username, Password string
	// From is the address the emails come from.
	From string
}

// Mailer sends notification emails through one relay.
type Mailer struct {
	cfg Config
	// from is cfg.From parsed: its bare address goes to MAIL FROM and names
	// the Message-ID's domain, and the whole of it to the From header.
	from *mail.Address
	// roots verify the relay's certificate; nil uses the host's.
	roots *x509.CertPool
	dial  func(ctx context.Context, address string) (net.Conn, error)
}

var _ port.NoticeMailer = (*Mailer)(nil)

// New returns a Mailer for cfg on the host's network and roots. It refuses
// a cfg without a host, with a From that is not one RFC 5322 address, bare
// or with a display name, with a port out of range, an unknown TLS mode, a
// username without a password or the other way round, or a line break in a
// field that goes into the SMTP dialogue or a header.
func New(cfg Config) (*Mailer, error) {
	return newMailer(cfg, nil, (&net.Dialer{}).DialContext)
}

func newMailer(cfg Config, roots *x509.CertPool, dial func(ctx context.Context, network, address string) (net.Conn, error)) (*Mailer, error) {
	if cfg.Port == 0 {
		cfg.Port = map[TLSMode]int{ImplicitTLS: 465, StartTLS: 587}[cfg.TLS]
	}

	if err := cfg.check(); err != nil {
		return nil, err
	}

	from, err := mail.ParseAddress(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("mail: from %q is not an email address: %w", cfg.From, err)
	}

	return &Mailer{
		cfg:   cfg,
		from:  from,
		roots: roots,
		dial:  func(ctx context.Context, address string) (net.Conn, error) { return dial(ctx, "tcp", address) },
	}, nil
}

// check refuses what New says it refuses.
func (cfg Config) check() error {
	switch {
	case cfg.TLS != ImplicitTLS && cfg.TLS != StartTLS:
		return fmt.Errorf("mail: tls must be %s or %s", ImplicitTLS, StartTLS)
	case cfg.Host == "" || cfg.From == "":
		return errors.New("mail: the relay needs a host and a from address")
	case cfg.Port < 1 || cfg.Port > 65535:
		return fmt.Errorf("mail: port %d is not a TCP port", cfg.Port)
	case (cfg.Username == "") != (cfg.Password == ""):
		return errors.New("mail: a username and a password go together")
	case strings.ContainsAny(cfg.Host+cfg.From+cfg.Username+cfg.Password, "\r\n"):
		return errors.New("mail: a line break in the host, from address or credentials")
	default:
		return nil
	}
}

// SendNotice sends n through the relay, as port.NoticeMailer says. No error
// quotes the relay's answers: only their codes.
func (m *Mailer) SendNotice(ctx context.Context, n port.NoticeEmail) error {
	msg, err := m.message(n, time.Now())
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	c, err := m.connect(ctx)
	if err != nil {
		return stopped(ctx, err)
	}
	defer c.Close()

	if err := m.submit(c, n.To, msg); err != nil {
		return stopped(ctx, answerError(err))
	}

	return nil
}

// stopped is err, or the end of ctx when that is what broke the dialogue.
func stopped(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("mail: %w: %w", port.ErrUnavailable, context.Cause(ctx))
	}

	return err
}

// connect dials the relay and brings the dialogue to a verified TLS, as
// cfg.TLS says, ready to sign in.
func (m *Mailer) connect(ctx context.Context) (*smtp.Client, error) {
	address := net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.cfg.Port))
	tlsConfig := &tls.Config{ServerName: m.cfg.Host, RootCAs: m.roots, MinVersion: tls.VersionTLS12}

	conn, err := m.dial(ctx, address)
	if err != nil {
		return nil, fmt.Errorf("mail: reach the relay: %w: %w", port.ErrUnavailable, err)
	}

	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, errors.Join(err, conn.Close())
	}

	// net/smtp takes no context, so the end of ctx closes the connection,
	// which breaks a dialogue a stalled relay holds: a shutdown waits for
	// no send. SendNotice's ctx always ends when it returns.
	raw := conn
	context.AfterFunc(ctx, func() { _ = raw.Close() })

	if m.cfg.TLS == ImplicitTLS {
		tc := tls.Client(conn, tlsConfig)
		if err := tc.HandshakeContext(ctx); err != nil {
			return nil, errors.Join(answerError(err), conn.Close())
		}

		conn = tc
	}

	c, err := smtp.NewClient(conn, m.cfg.Host)
	if err != nil {
		return nil, errors.Join(answerError(err), conn.Close())
	}

	if m.cfg.TLS == StartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return nil, errors.Join(errors.New("mail: the relay does not offer STARTTLS"), c.Close())
		}

		if err := c.StartTLS(tlsConfig); err != nil {
			return nil, errors.Join(answerError(err), c.Close())
		}
	}

	return c, nil
}

// submit signs in, when cfg has credentials, and sends msg to to. The
// connection is TLS by now, so the password never crosses it in the clear. It
// returns once the relay has accepted the message, whatever the QUIT after
// that meets.
func (m *Mailer) submit(c *smtp.Client, to string, msg []byte) error {
	if _, ok := c.TLSConnectionState(); !ok {
		return errors.New("mail: the relay's connection is not TLS")
	}

	if m.cfg.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", m.cfg.Username, m.cfg.Password, m.cfg.Host)); err != nil {
			return err
		}
	}

	if err := c.Mail(m.from.Address); err != nil {
		return err
	}

	if err := c.Rcpt(to); err != nil {
		return err
	}

	w, err := c.Data()
	if err != nil {
		return err
	}

	// Data's writer dot-stuffs each line and ends the data itself.
	if _, err := w.Write(msg); err != nil {
		return errors.Join(err, w.Close())
	}

	if err := w.Close(); err != nil {
		return err
	}

	// The relay owns the message from its answer to the end of the data
	// (RFC 5321 section 6.1), so a QUIT that it refuses or never answers
	// changes nothing: a caller told of a failure would send the message
	// again, or take back a link that the mail carries. SendNotice's deferred
	// Close ends the connection either way.
	_ = c.Quit()

	return nil
}

// answerError reads a failed SMTP step as port.NoticeMailer says: a 4xx
// answer, or a connection that broke, means try later; a 5xx answer
// refused the message for good. It keeps only the answer's code.
func answerError(err error) error {
	var answer *textproto.Error

	switch {
	case errors.As(err, &answer) && answer.Code >= 400 && answer.Code < 500:
		return fmt.Errorf("mail: the relay answered %d: %w", answer.Code, port.ErrUnavailable)
	case errors.As(err, &answer):
		return fmt.Errorf("mail: the relay refused the message with %d", answer.Code)
	case errors.As(err, new(net.Error)):
		return fmt.Errorf("mail: the relay's connection: %w: %w", port.ErrUnavailable, err)
	default:
		return fmt.Errorf("mail: %w", err)
	}
}

// message is n as an RFC 5322 message with CRLF line ends: the subject
// encoded per RFC 2047 when it is not plain ASCII, and the text in UTF-8,
// quoted-printable, so no line outgrows SMTP's limit.
func (m *Mailer) message(n port.NoticeEmail, now time.Time) ([]byte, error) {
	if n.To == "" || strings.ContainsAny(n.To+n.Subject, "\r\n") {
		return nil, &port.InvalidError{Field: "email", Reason: "needs a recipient, and no line break in a header"}
	}

	domain := m.from.Address[strings.LastIndexByte(m.from.Address, '@')+1:]

	var b bytes.Buffer
	for _, h := range [][2]string{
		{"From", m.from.String()},
		{"To", n.To},
		{"Subject", mime.BEncoding.Encode("utf-8", n.Subject)},
		{"Date", now.Format(time.RFC1123Z)},
		{"Message-ID", "<" + rand.Text() + "@" + domain + ">"},
		{"Auto-Submitted", "auto-generated"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
	} {
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}

	b.WriteString("\r\n")

	qp := quotedprintable.NewWriter(&b)
	text := strings.ReplaceAll(strings.ReplaceAll(n.Text, "\r\n", "\n"), "\n", "\r\n")

	if _, err := qp.Write([]byte(text)); err != nil {
		return nil, err
	}

	if err := qp.Close(); err != nil {
		return nil, err
	}

	b.WriteString("\r\n")

	return b.Bytes(), nil
}
