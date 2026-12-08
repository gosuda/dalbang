package port

import (
	"context"
	"crypto/sha256"
	"time"
)

// TokenHash is the SHA-256 digest of a raw token: a setup token, an access
// or refresh token, or an invite code. Each of those carries at least 128
// random bits, so an unsalted fast hash resists guessing and keeps lookups
// indexable.
type TokenHash [sha256.Size]byte

// PasswordHash is a password as internal/app encodes it (argon2id). Storage
// keeps it as given and never interprets it.
type PasswordHash string

// SessionHashes are the hashes and expiries of a session's current tokens.
type SessionHashes struct {
	AccessHash       TokenHash
	AccessExpiresAt  time.Time
	RefreshHash      TokenHash
	RefreshExpiresAt time.Time
}

// SessionRecord is a session as storage keeps it: one family of rotating
// tokens, known by the hashes of its current ones.
type SessionRecord struct {
	ID        SessionID
	AccountID AccountID
	Current   SessionHashes
	Revoked   bool
}

// InviteRecord is an invite as storage keeps it, with the hash of its code
// in place of the code.
type InviteRecord struct {
	ID        InviteID
	CodeHash  TokenHash
	Email     string
	Role      Role
	ExpiresAt time.Time
	CreatedBy AccountID
	Accepted  bool
}

// ComputerRecord is an account's computer as storage keeps it: its status
// and the checkpoint its next wake restores from, empty when there is none.
type ComputerRecord struct {
	Owner      AccountID
	Status     ComputerStatus
	Checkpoint CheckpointRef
}

// Repo is the persistence port, implemented by internal/dal. Raw tokens and
// passwords never cross it; only their hashes do.
type Repo interface {
	// Tx runs fn exactly once, in one transaction with serializable
	// isolation: concurrent transactions end as if they had run one at a
	// time. The one-time setup claim and refresh-token reuse detection rely
	// on that, since two transactions must never both consume one token.
	//
	// Tx commits when fn returns nil and rolls back when fn returns an error
	// or panics; the panic goes on after the rollback. A use case that must
	// keep a write and still fail, such as the revocation on refresh-token
	// reuse, returns nil from fn and fails after Tx. tx is dead once fn
	// returns, and fn must not call Tx. Tx returns fn's error unchanged; when
	// storage cannot begin the transaction because it is unreachable, busy or
	// not migrated yet, or ctx ends while Tx waits for another transaction,
	// the error wraps ErrUnavailable.
	Tx(ctx context.Context, fn func(ctx context.Context, tx RepoTx) error) error

	// Ready returns nil when storage is reachable and migrated to exactly
	// the steps this binary knows, none missing and none unknown, and an
	// error wrapping ErrUnavailable otherwise.
	Ready(ctx context.Context) error
}

// RepoTx is the operations of one transaction. A lookup or an update of a
// missing key fails with ErrNotFound and a create whose key is taken with
// ErrConflict; any other error is a storage failure. A method that fails with
// ErrNotFound, ErrConflict or ErrSetupClaimed changes nothing, and fn may go
// on. After any other failure fn must return an error, since storage may have
// ended the transaction with it.
type RepoTx interface {
	SetupStore
	AccountStore
	SessionStore
	InviteStore
	ComputerStore
	EventLog
}

// SetupStore keeps the setup token hash until the instance is claimed.
type SetupStore interface {
	// SetupToken returns the hash of the current setup token. It fails with
	// ErrNotFound before the first PutSetupToken and with ErrSetupClaimed
	// after ClaimSetup.
	SetupToken(ctx context.Context) (TokenHash, error)

	// PutSetupToken makes h the only setup token hash, replacing any earlier
	// one. It fails with ErrSetupClaimed after ClaimSetup.
	PutSetupToken(ctx context.Context, h TokenHash) error

	// ClaimSetup marks the instance claimed for good and forgets the setup
	// token hash. It fails with ErrSetupClaimed when it ran before.
	ClaimSetup(ctx context.Context) error
}

// AccountStore keeps accounts with their password hashes. An account is
// never stored without one.
type AccountStore interface {
	// CreateAccount stores a with its password hash. It fails with
	// ErrConflict when the ID is taken or the email matches a stored one,
	// ignoring ASCII letter case.
	CreateAccount(ctx context.Context, a Account, h PasswordHash) error

	Account(ctx context.Context, id AccountID) (Account, error)

	// AccountByEmail returns the account whose email matches, ignoring ASCII
	// letter case, with its password hash.
	AccountByEmail(ctx context.Context, email string) (Account, PasswordHash, error)
}

// SessionStore keeps sessions, found by the hashes of their tokens. Each
// session names a stored account, and CreateSession refuses a session for a
// missing one with a storage failure.
type SessionStore interface {
	// CreateSession stores s. It fails with ErrConflict when the ID or a
	// token hash is taken, whether or not the account is stored. A refresh
	// hash stays taken for as long as SessionByRefresh finds it, rotated away
	// or not, so one refresh token never names two sessions.
	CreateSession(ctx context.Context, s SessionRecord) error

	// SessionByAccess returns the session whose current access hash is h,
	// revoked or not.
	SessionByAccess(ctx context.Context, h TokenHash) (SessionRecord, error)

	// SessionByRefresh returns the session whose refresh hash is h now or was
	// h before a rotation, revoked or not. A result whose
	// Current.RefreshHash differs from h means h was rotated away: a reuse.
	SessionByRefresh(ctx context.Context, h TokenHash) (SessionRecord, error)

	// RotateSession replaces the current hashes and expiries of session id
	// with next. The refresh hash it replaces stays findable through
	// SessionByRefresh as long as the session is stored, so a later reuse is
	// caught. It fails with ErrConflict when a hash in next is taken, as
	// CreateSession counts it, the session's own current hashes included.
	RotateSession(ctx context.Context, id SessionID, next SessionHashes) error

	// RevokeSession marks session id revoked; it stays findable. It fails
	// with ErrConflict when the session was revoked before, so one session
	// gets one revocation.
	RevokeSession(ctx context.Context, id SessionID) error
}

// InviteStore keeps invites, found by the hashes of their codes. Each invite
// names the stored account that created it, and CreateInvite refuses an
// invite from a missing one with a storage failure.
type InviteStore interface {
	// CreateInvite stores inv. It fails with ErrConflict when the ID or the
	// code hash is taken, whether or not the account is stored.
	CreateInvite(ctx context.Context, inv InviteRecord) error

	// InviteByCode returns the invite whose code hash is h, accepted or not.
	InviteByCode(ctx context.Context, h TokenHash) (InviteRecord, error)

	// AcceptInvite marks invite id accepted. It fails with ErrConflict when
	// the invite was accepted before.
	AcceptInvite(ctx context.Context, id InviteID) error
}

// ComputerStore keeps each account's computer, so its lifecycle survives a
// restart. Each record names a stored account, and PutComputer refuses one
// for a missing account with a storage failure. Storage keeps a status as
// given: CheckTransition is the app's to apply.
type ComputerStore interface {
	// Computer returns owner's record. It fails with ErrNotFound when owner
	// has none, as before the computer's first wake.
	Computer(ctx context.Context, owner AccountID) (ComputerRecord, error)

	// PutComputer makes rec the record of rec.Owner, replacing any earlier
	// one.
	PutComputer(ctx context.Context, rec ComputerRecord) error

	// Computers returns every record in the byte order of Owner, so a
	// starting server can settle the computers that ran when it stopped.
	Computers(ctx context.Context) ([]ComputerRecord, error)
}

// EventLog is append-only: no operation changes or removes an entry.
type EventLog interface {
	// AppendEvents appends events in order and gives each the next Seq,
	// ignoring any Seq they carry. It fails with ErrConflict when an ID is
	// taken. Every payload must be valid JSON: a call holding one that is
	// not, nil included, fails with a storage failure. When one call breaks
	// both rules, the first offending event in order decides the error; an
	// event whose payload is not JSON and whose ID is taken fails with a
	// storage failure.
	AppendEvents(ctx context.Context, events ...Event) error

	// Events returns up to limit events whose Seq is greater than after, in
	// Seq order, and none when limit is not positive.
	Events(ctx context.Context, after int64, limit int) ([]Event, error)
}
