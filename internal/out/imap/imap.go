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
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"

	"gosuda.org/dalbang/internal/out/fetch"
	"gosuda.org/dalbang/internal/port"
)

const (
	// readTimeout bounds a whole read: sign-in, select and fetch.
	readTimeout = time.Minute
	dialTimeout = 10 * time.Second
	// maxMessageBytes caps what is fetched of a message; a longer one is cut.
	maxMessageBytes = 1 << 20
	// maxTextBytes caps the text of a message a run gets.
	maxTextBytes = 64 << 10
)

// Client reads mailboxes. It never uses a proxy: a proxy would make the
// connection, so the address check would guard the wrong one.
type Client struct {
	// resolve and dial are the network; dial is called only with an address
	// that passed the check.
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	dial    func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
	// roots verify the server's certificate; nil uses the host's.
	roots *x509.CertPool
}

var _ port.Mail = (*Client)(nil)

// New returns a Client on the host's resolver, network and roots.
func New() *Client {
	d := &net.Dialer{Timeout: dialTimeout}

	return newClient(
		func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", addr.String())
		},
		nil,
	)
}

func newClient(
	resolve func(ctx context.Context, host string) ([]netip.Addr, error),
	dial func(ctx context.Context, addr netip.AddrPort) (net.Conn, error),
	roots *x509.CertPool,
) *Client {
	return &Client{resolve: resolve, dial: dial, roots: roots}
}

// ReadMail signs in to q's server, opens its folder read-only, and returns
// the messages after q.After as the port says. A connection that cannot be
// made, or a folder that cannot be opened, fails with ErrUnavailable; a
// refused login with ErrMailSignIn. No error carries the password.
func (c *Client) ReadMail(ctx context.Context, q port.MailQuery) (port.MailBatch, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	conn, err := c.dialPublic(ctx, q.Host, q.Port)
	if err != nil {
		return port.MailBatch{}, fmt.Errorf("%w: connect to %s:%d: %w", port.ErrUnavailable, q.Host, q.Port, err)
	}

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

func signIn(client *imapclient.Client, q port.MailQuery) error {
	err := q.Password.Use(func(password []byte) error {
		return client.Login(q.Username, string(password)).Wait()
	})

	var refused *imap.Error

	switch {
	case errors.As(err, &refused) && refused.Type == imap.StatusResponseTypeNo:
		return fmt.Errorf("%w: %s", port.ErrMailSignIn, q.Host)
	case err != nil:
		// Say only that the exchange failed, so nothing the server echoed
		// of the login can reach a log or a run's failure.
		return fmt.Errorf("%w: sign in to %s: the connection failed", port.ErrUnavailable, q.Host)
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
	}

	if len(buf.BodySection) > 0 {
		msg.Text = port.UntrustedText(plainText(buf.BodySection[0].Bytes))
	}

	return msg
}

// plainText returns the first text/plain part of raw, a whole message, cut
// at maxTextBytes; a message without one gives a note.
func plainText(raw []byte) string {
	r, err := mail.CreateReader(bytes.NewReader(raw))
	if err != nil {
		return "[the message could not be read]"
	}
	defer func() { _ = r.Close() }()

	for {
		part, err := r.NextPart()
		if err != nil {
			return "[the message has no plain text]"
		}

		if inline, ok := part.Header.(*mail.InlineHeader); ok && isPlain(inline) {
			return readText(part.Body)
		}
	}
}

func isPlain(h *mail.InlineHeader) bool {
	media, _, err := h.ContentType()

	return err == nil && media == "text/plain"
}

// readText reads body up to maxTextBytes, with a note of the cut when it
// cuts, and any invalid UTF-8 replaced.
func readText(body io.Reader) string {
	text, err := io.ReadAll(io.LimitReader(body, maxTextBytes+1))
	if err != nil && len(text) == 0 {
		return "[the message's text could not be read]"
	}

	note := ""
	if len(text) > maxTextBytes {
		text, note = text[:maxTextBytes], "\n[the rest of the message was cut]"
	}

	return strings.ToValidUTF8(string(text), string(utf8.RuneError)) + note
}

// dialPublic resolves host and connects to it only when every address it
// resolves to is public, as the fetch adapter does, so a name that also
// points inside cannot be raced to the inside address.
func (c *Client) dialPublic(ctx context.Context, host string, port int) (net.Conn, error) {
	if port < 1 || port > math.MaxUint16 {
		return nil, fmt.Errorf("port %d is not a TCP port", port)
	}

	addrs, err := c.addrsOf(ctx, host)
	if err != nil {
		return nil, err
	}

	for _, a := range addrs {
		if !fetch.Public(a) {
			return nil, fmt.Errorf("%s resolves to %s, which is not a public address", host, a)
		}
	}

	var errs []error

	for _, a := range addrs {
		conn, err := c.dial(ctx, netip.AddrPortFrom(a.Unmap(), uint16(port)))
		if err == nil {
			return conn, nil
		}

		errs = append(errs, err)
	}

	return nil, fmt.Errorf("dial %s: %w", net.JoinHostPort(host, strconv.Itoa(port)), errors.Join(errs...))
}

func (c *Client) addrsOf(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}

	addrs, err := c.resolve(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}

	if len(addrs) == 0 {
		return nil, fmt.Errorf("resolve %s: no addresses", host)
	}

	return addrs, nil
}
