// Package imap reads a mailbox folder for the email trigger: it signs in over
// IMAP with implicit TLS and returns the new messages as plain text. It hides
// the IMAP client, the guard that keeps connections to public addresses, and
// the MIME reader that finds a message's text.
package imap

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"

	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/port"
)

const (
	// readTimeout bounds a whole read: sign-in, select and fetch.
	readTimeout = time.Minute
	// maxMessageBytes caps what is fetched of a message; a longer one is cut.
	maxMessageBytes = 1 << 20
	// readHeadroom is what a read may take from the server beyond the
	// messages it fetches: TLS, the greeting and the answers to the
	// sign-in, the select, the search and each message's envelope.
	readHeadroom = 1 << 20
)

// Client reads mailboxes, connecting to public addresses only.
type Client struct {
	dialer egress.Dialer
	// roots verify the server's certificate; nil uses the host's.
	roots *x509.CertPool
}

var _ port.Mail = (*Client)(nil)

// New returns a Client that connects through dialer and verifies the
// server's certificate with roots, or with the host's roots when roots is
// nil.
func New(dialer egress.Dialer, roots *x509.CertPool) *Client {
	return &Client{dialer: dialer, roots: roots}
}

// ReadMail signs in to q's server, opens its folder read-only, and returns
// the messages after q.After as the port says. A connection that cannot be
// made, a folder that cannot be opened, or a login the server cannot sign
// in now fails with ErrUnavailable; a refused login with ErrMailSignIn. No error carries the password.
func (c *Client) ReadMail(ctx context.Context, q port.MailQuery) (port.MailBatch, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	conn, err := c.dialPublic(ctx, q.Host, q.Port)
	if err != nil {
		return port.MailBatch{}, fmt.Errorf("%w: connect to %s:%d: %w", port.ErrUnavailable, q.Host, q.Port, err)
	}

	// go-imap reads every literal whole and keeps every FETCH answer, so
	// a server that ignores the partial fetch, or answers for UIDs it was
	// not asked about, would otherwise fill the heap.
	conn = &cappedConn{Conn: conn, left: int64(max(q.Max, 1))*maxMessageBytes + readHeadroom}
	tlsConn := tls.Client(conn, &tls.Config{ServerName: q.Host, RootCAs: c.roots, MinVersion: tls.VersionTLS12})
	defer context.AfterFunc(ctx, func() { _ = tlsConn.Close() })()

	client := imapclient.New(tlsConn, &imapclient.Options{WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader}})
	defer func() { _ = client.Close() }()

	if err := signIn(client, q); err != nil {
		return port.MailBatch{}, err
	}

	batch, err := read(client, q)
	if err != nil {
		return port.MailBatch{}, err
	}

	// The batch is read; a failed logout loses nothing.
	_ = client.Logout().Wait()

	return batch, nil
}

// passingRefusals are the RFC 5530 codes of a NO to LOGIN that says the
// server cannot sign the login in now, not that the login is wrong: a read
// later can work with the same login.
var passingRefusals = map[imap.ResponseCode]bool{
	imap.ResponseCodeUnavailable: true,
	imap.ResponseCodeInUse:       true,
	imap.ResponseCodeLimit:       true,
	imap.ResponseCodeServerBug:   true,
}

func signIn(client *imapclient.Client, q port.MailQuery) error {
	err := q.Password.Use(func(password []byte) error {
		return client.Login(q.Username, string(password)).Wait()
	})

	var refused *imap.Error

	switch {
	case errors.As(err, &refused) && refused.Type == imap.StatusResponseTypeNo && !passingRefusals[refused.Code]:
		return fmt.Errorf("%w: %s", port.ErrMailSignIn, q.Host)
	case err != nil:
		// Say only that the exchange failed, so nothing the server echoed
		// of the login can reach a log or a run's failure.
		return fmt.Errorf("%w: sign in to %s: the sign-in did not complete", port.ErrUnavailable, q.Host)
	default:
		return nil
	}
}

// read opens q's folder and returns its messages after q.After.
func read(client *imapclient.Client, q port.MailQuery) (port.MailBatch, error) {
	sel, err := client.Select(q.Folder, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		return port.MailBatch{}, fmt.Errorf("%w: open %s: %w", port.ErrUnavailable, q.Folder, err)
	}

	top := port.MailMark{Validity: sel.UIDValidity}
	if sel.UIDNext > 0 {
		top.UID = uint32(sel.UIDNext) - 1
	}

	switch {
	case q.After.Validity == 0 || q.After.Validity != sel.UIDValidity:
		return port.MailBatch{Mark: top}, nil
	case q.After.UID >= top.UID:
		return port.MailBatch{Mark: q.After}, nil
	}

	uids, err := newUIDs(client, q, top)
	if err != nil || len(uids) == 0 {
		return port.MailBatch{Mark: q.After}, err
	}

	bufs, err := client.Fetch(imap.UIDSetNum(uids...), &imap.FetchOptions{
		UID: true, Envelope: true,
		BodySection: []*imap.FetchItemBodySection{{Peek: true, Partial: &imap.SectionPartial{Size: maxMessageBytes}}},
	}).Collect()
	if err != nil {
		return port.MailBatch{}, fmt.Errorf("%w: fetch from %s: %w", port.ErrUnavailable, q.Folder, err)
	}

	return batchOf(bufs, q), nil
}

// newUIDs returns the UIDs after q.After up to top, the lowest q.Max of
// them, so a read fetches no more messages than it returns.
func newUIDs(client *imapclient.Client, q port.MailQuery, top port.MailMark) ([]imap.UID, error) {
	found, err := client.UIDSearch(&imap.SearchCriteria{UID: []imap.UIDSet{{{Start: imap.UID(q.After.UID + 1), Stop: imap.UID(top.UID)}}}}, nil).Wait()
	if err != nil {
		return nil, fmt.Errorf("%w: search %s: %w", port.ErrUnavailable, q.Folder, err)
	}

	uids := slices.DeleteFunc(found.AllUIDs(), func(u imap.UID) bool { return uint32(u) <= q.After.UID })
	slices.Sort(uids)

	return uids[:min(len(uids), q.Max)], nil
}

// batchOf is the messages of bufs after q.After, oldest first, at most
// q.Max, with the mark of the last.
func batchOf(bufs []*imapclient.FetchMessageBuffer, q port.MailQuery) port.MailBatch {
	slices.SortFunc(bufs, func(a, b *imapclient.FetchMessageBuffer) int { return cmp.Compare(a.UID, b.UID) })

	batch := port.MailBatch{Mark: q.After}

	for _, buf := range bufs {
		if uint32(buf.UID) > q.After.UID && len(batch.Messages) < q.Max {
			batch.Messages = append(batch.Messages, message(buf))
			batch.Mark.UID = uint32(buf.UID)
		}
	}

	return batch
}

// message converts what the server sent of one message.
func message(buf *imapclient.FetchMessageBuffer) port.MailMessage {
	msg := port.MailMessage{UID: uint32(buf.UID)}

	if env := buf.Envelope; env != nil {
		msg.Subject, msg.Date = port.UntrustedText(env.Subject), env.Date

		if len(env.From) > 0 {
			msg.From = port.UntrustedText(env.From[0].Addr())
		}

		if len(env.ReplyTo) > 0 {
			msg.ReplyTo = port.UntrustedText(env.ReplyTo[0].Addr())
		}
	}

	if len(buf.BodySection) > 0 {
		raw := buf.BodySection[0].Bytes
		msg.Text, msg.Cut, msg.MessageID = readMessage(raw, len(raw) >= maxMessageBytes)
	}

	return msg
}

// readMessage returns the plain text of raw, a message the fetch cut short
// when fetchCut says so, whether that text is cut, and its Message-ID.
func readMessage(raw []byte, fetchCut bool) (port.UntrustedText, bool, string) {
	r, err := mail.CreateReader(bytes.NewReader(raw))
	if err != nil {
		return "[the message could not be read]", false, ""
	}
	defer func() { _ = r.Close() }()

	text, cut := plainText(r, fetchCut)

	return port.UntrustedText(text), cut, messageID(r.Header.Get("Message-Id"))
}

// maxMessageIDBytes is the longest Message-ID kept, the longest thread a
// port.ChannelAddress takes.
const maxMessageIDBytes = 512

// messageID returns value, a Message-ID header with its folding undone, when
// it is one token of printable ASCII, so a reply can name it in In-Reply-To
// without carrying anything else; else it returns "".
func messageID(value string) string {
	if value == "" || len(value) > maxMessageIDBytes || strings.ContainsFunc(value, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return ""
	}

	return value
}

// plainText returns the first text/plain part of r's message, and whether
// it is cut: at port.MaxMailTextBytes, or by the fetch, when fetchCut says
// the fetch cut the message short and the part ran into its end. A message
// without one gives a note.
func plainText(r *mail.Reader, fetchCut bool) (string, bool) {
	media, _, _ := r.Header.ContentType()
	single := !strings.HasPrefix(media, "multipart/")

	for {
		part, err := r.NextPart()
		if err != nil {
			return "[the message has no plain text]", false
		}

		if inline, ok := part.Header.(*mail.InlineHeader); ok && isPlain(inline) {
			text, cut := readText(part.Body)

			// The body of a message of one part runs to the end of what
			// was fetched; a part of a multipart message that the fetch cut
			// fails to read on.
			return text, cut || (fetchCut && single)
		}
	}
}

func isPlain(h *mail.InlineHeader) bool {
	media, _, err := h.ContentType()

	return err == nil && media == "text/plain"
}

// readText reads body up to port.MaxMailTextBytes, with any invalid UTF-8
// replaced, and reports whether it cut it there or the body broke off.
func readText(body io.Reader) (string, bool) {
	text, err := io.ReadAll(io.LimitReader(body, port.MaxMailTextBytes+1))
	if err != nil && len(text) == 0 {
		return "[the message's text could not be read]", false
	}

	cut := err != nil || len(text) > port.MaxMailTextBytes

	return strings.ToValidUTF8(string(text[:min(len(text), port.MaxMailTextBytes)]), string(utf8.RuneError)), cut
}

// errTooMuch fails a read whose server sent more than it may.
var errTooMuch = errors.New("the server sent more than the read fetches")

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
