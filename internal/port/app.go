// Package port is the contract between dalbang's business logic in
// internal/app and its adapters: the App use cases, the Repo persistence
// port, the domain types that cross them, the event log envelope and the
// error codes of the HTTP error contract.
package port

import "context"

// App is the use cases of the application, implemented by internal/app and
// called by the inbound adapters. Each use case runs the Validate method of
// its input first, so every adapter gets the same rules without calling it. A
// failure wraps a port error, so Classify gives its code: bad input is an
// *InvalidError, and each method names its other codes. ErrUnavailable means
// storage cannot serve, or ctx ended while the call waited for an argon2id
// slot to hash or check a password. Anything else is internal.
type App interface {
	Enrollment
	Sessions

	// Ready returns nil when the application can serve, which takes storage
	// that is reachable and migrated, and fails with ErrUnavailable otherwise.
	Ready(ctx context.Context) error
}

// Enrollment is how accounts come to exist: the setup claim makes the first
// admin, and invites make everyone else, since sign-up is closed.
type Enrollment interface {
	// IssueSetupToken returns a fresh setup token for the operator log and
	// makes it the only one Setup accepts. Once the instance is claimed it
	// fails with ErrSetupClaimed.
	IssueSetupToken(ctx context.Context) (string, error)

	// Setup claims the instance with the setup token, creates its first
	// account as an admin and signs it in. A wrong or unissued token fails
	// with ErrUnauthenticated; a claimed instance with ErrSetupClaimed.
	Setup(ctx context.Context, claim SetupClaim) (Session, error)

	// CreateInvite lets an admin invite one person; any other role fails
	// with ErrForbidden. The Invite it returns holds the only copy of the
	// code.
	CreateInvite(ctx context.Context, by Principal, req InviteRequest) (Invite, error)

	// AcceptInvite creates an account with the invite's role and signs it in.
	// An unknown code fails with ErrNotFound, an expired invite with
	// ErrExpired, an accepted invite or a taken email with ErrConflict, and an
	// email other than the one the invite names, ignoring ASCII letter case,
	// with ErrForbidden. A refusal leaves the invite usable, so the holder of
	// an invite that names no email can learn from ErrConflict which emails
	// have accounts, until the invite is used. An admin who wants that kept
	// from the invitee names the email in the invite.
	AcceptInvite(ctx context.Context, acc InviteAcceptance) (Session, error)
}

// Sessions signs accounts in and out and resolves the tokens of each request.
type Sessions interface {
	// SignIn starts a session for the account the credentials name. An unknown
	// email and a wrong password both fail with ErrUnauthenticated, so the
	// answer does not reveal which emails have accounts.
	SignIn(ctx context.Context, creds Credentials) (Session, error)

	// Refresh rotates a session's tokens: it returns new ones and
	// refreshToken stops working. A refresh token that was already rotated
	// away revokes the whole session, since only a replay or a thief holds
	// one, and fails with ErrUnauthenticated; the revocation stands although
	// the call fails. An expired refresh token fails with ErrExpired, an
	// unknown or revoked one with ErrUnauthenticated.
	Refresh(ctx context.Context, refreshToken string) (Session, error)

	// SignOut revokes p's session, so both of its tokens stop working. A
	// session revoked before, by another sign-out or a refresh-token reuse,
	// fails with ErrUnauthenticated.
	SignOut(ctx context.Context, p Principal) error

	// Authenticate resolves a bearer access token to the principal it acts
	// for. An unknown or revoked token fails with ErrUnauthenticated; an
	// expired one with ErrExpired, which tells the client to refresh.
	Authenticate(ctx context.Context, accessToken string) (Principal, error)
}
