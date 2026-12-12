package port

import (
	"context"
	"errors"
	"time"
)

// EmailConfirmationLifetime is how long the link that confirms an address
// works: the person opens the mail within the hour, or asks again.
const EmailConfirmationLifetime = time.Hour

// MaxEmailConfirmations caps the links waiting to be followed: this many for
// one account, and, counted apart, this many for one address, whichever
// accounts asked for them. A link waits until it is followed or lapses, so
// the cap is also the most mail one address gets from confirmations in
// EmailConfirmationLifetime, however many accounts and addresses its askers
// go through: the relay cannot be used to spam.
const MaxEmailConfirmations = 3

// EmailChange asks to replace the address of the account that is signed in.
// The password is the account's own, since the address is where the server
// sends its notifications and what the account signs in with.
type EmailChange struct {
	Email    string
	Password string
}

// Validate reports every invalid field; Classify shows the first. It holds
// the password to no minimum length, as Credentials does.
func (c EmailChange) Validate() error {
	return errors.Join(checkEmail(c.Email), checkPassword(c.Password, 1))
}

// EmailConfirmationRecord is a link as storage keeps it: the hash of its
// token, the account it confirms, and the address the server mailed it to.
type EmailConfirmationRecord struct {
	Hash      TokenHash
	Account   AccountID
	Email     string
	ExpiresAt time.Time
}

// EmailConfirmationStore keeps the links waiting to be followed. Each names
// a stored account, and CreateEmailConfirmation refuses a link of a missing
// one with a storage failure.
type EmailConfirmationStore interface {
	// CreateEmailConfirmation stores rec. It fails with ErrConflict when
	// rec.Hash is taken.
	CreateEmailConfirmation(ctx context.Context, rec EmailConfirmationRecord) error

	// TakeEmailConfirmation returns the link whose hash is h and deletes it,
	// lapsed or not, so one link is followed at most once.
	TakeEmailConfirmation(ctx context.Context, h TokenHash) (EmailConfirmationRecord, error)

	// DeleteLapsedEmailConfirmations deletes every link whose ExpiresAt is
	// not after now: one that lapsed is never followed.
	DeleteLapsedEmailConfirmations(ctx context.Context, now time.Time) error

	// CountEmailConfirmationsOf returns how many links of account are stored.
	CountEmailConfirmationsOf(ctx context.Context, account AccountID) (int, error)

	// CountEmailConfirmationsTo returns how many stored links were mailed to
	// email, ignoring ASCII letter case, whichever account asked for them.
	CountEmailConfirmationsTo(ctx context.Context, email string) (int, error)
}

// EmailConfirmations is how an address comes to be mailed. The server mails
// only a confirmed address (Account.EmailConfirmed): the one the operator
// or an invite named, or one whose holder opened the link the server mailed
// to it. The link is the one mail an unconfirmed address gets, and its text
// is the server's own.
type EmailConfirmations interface {
	// ChangeEmail replaces the address of the account p is signed in to with
	// req.Email and returns the account. The new address is unconfirmed, and
	// no link mailed for the old one confirms it. A password that is not the
	// account's fails with an *InvalidError for "password", and counts as a
	// failed sign-in: after enough of them ErrRateLimited. An address
	// another account has fails with ErrConflict, ignoring ASCII letter
	// case. The address the account has changes nothing. An address in the
	// email domain of a team's single sign-on fails with an *SSODomainError,
	// since that provider's sign-in creates the account of each such address.
	// An account that single sign-on created (Account.SSOCreated) fails with
	// ErrSSOAddress before its password is checked, so no failed sign-in
	// counts. A change logs account.email_changed.
	ChangeEmail(ctx context.Context, p Principal, req EmailChange) (Account, error)

	// SendEmailConfirmation mails the address of the account p is signed in
	// to a link that confirms it. The link holds a token of 128 random bits
	// or more, which storage keeps only as its hash, and lapses after
	// EmailConfirmationLifetime. A confirmed address fails with ErrConflict.
	// An account with MaxEmailConfirmations links waiting, or an address
	// with that many mailed, fails with ErrRateLimited. A server with no
	// relay, or none of the public origin the link names, fails with
	// ErrNoConfirmationMail; a relay that does not take the mail with
	// ErrUnavailable, and then no link waits.
	SendEmailConfirmation(ctx context.Context, p Principal) error

	// ConfirmEmail follows the link whose token it is, which needs no
	// session, confirms the address it was mailed to and returns it, logging
	// account.email_confirmed. Whatever the outcome, the link is spent. An
	// unknown or spent link fails with ErrNotFound, a lapsed one with
	// ErrExpired, and one for an address the account no longer has with
	// ErrConflict.
	ConfirmEmail(ctx context.Context, token string) (string, error)
}
