package port

import (
	"context"
	"errors"
	"time"
)

// Mail reads a mailbox folder for the email trigger, implemented by
// internal/out/imap. It signs in over IMAP with implicit TLS, only to a host
// whose every address is public. A sign-in the server refuses fails with an
// error wrapping ErrMailSignIn; a server that cannot be reached, or a folder
// it cannot open, with one wrapping ErrUnavailable.
type Mail interface {
	ReadMail(ctx context.Context, q MailQuery) (MailBatch, error)
}

// ErrMailSignIn: the mail server refused the username and password.
var ErrMailSignIn = errors.New("the mail server refused the sign-in")

// MailQuery asks for the messages of a folder after a mark.
type MailQuery struct {
	Host     string
	Port     int
	Username string
	Password Secret
	Folder   string
	// After is the mark of the last read. The zero mark, or one of another
	// UIDVALIDITY than the folder's, asks for no message: the batch then
	// only marks where the folder stands, so the messages already there
	// start no run.
	After MailMark
	// Max caps the messages of the batch.
	Max int
}

// MailMark is where a read left a folder: its UIDVALIDITY and the highest
// UID read.
type MailMark struct {
	Validity uint32 `json:"validity"`
	UID      uint32 `json:"uid"`
}

// MailBatch is the messages after a query's mark, oldest first, at most
// Max, and the mark of the last of them, or of where the folder stands when
// there are none.
type MailBatch struct {
	Mark     MailMark
	Messages []MailMessage
}

// MailMessage is one message. Everything but UID comes from its sender.
type MailMessage struct {
	UID uint32
	// From is the sender's address, as the message's From header names it.
	From UntrustedText
	// ReplyTo is the first address the message's Reply-To header names,
	// where its sender asks replies to go; empty when it names none.
	ReplyTo UntrustedText
	Subject UntrustedText
	// MessageID is the Message-ID header as the sender wrote it, which a
	// reply names in In-Reply-To; empty when the header is missing or is
	// not one printable ASCII token.
	MessageID string
	Date      time.Time
	// Text is the message's plain text, cut at MaxMailTextBytes, or where
	// the fetch of a long message stopped.
	Text UntrustedText
	// Cut says Text ends where the read cut it, not where the message's
	// text ends, so a value the sender wrote across the cut is only partly
	// in it.
	Cut bool
}

// MaxMailTextBytes caps the text a read keeps of a message. It holds a
// channel's MaxChannelTextRunes in any script and, past them, the longest
// form of a vault value the server masks, so the server can keep a
// channel's whole share of a cut text with no value split.
const MaxMailTextBytes = 256 << 10
