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
// storage cannot serve, ctx ended while the call waited for an argon2id slot
// to hash or check a password, the server is shutting down, or a computer's
// screen does not answer. On a server without a computer backend, every use
// case of ComputerLifecycle, LiveView and Files fails with
// ErrNoComputerBackend.
// Anything else is internal.
type App interface {
	Enrollment
	Sessions
	ComputerLifecycle
	LiveView
	Files
	Bots
	Chat
	Approvals
	Rules
	Images
	Models
	Vault
	SecureForms
	Usage
	Deployment
	Memory
	Routines
	RoutineRuns
	Skills
	SkillPublishing
	Teams
	TeamMembers
	TeamBots
	Pages
	MCPServers
	MCPConnections
	MCPElicitations
	Voice
	Channels
	XLinks
	TeamsActivities
	SSOProviders
	SSOSignIn
	AppSignIn
	EmailConfirmations
	PushSubscriptions
	Attentions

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

	// CreateInvite lets an admin invite one person onto the server, and a
	// team's owner or manager invite one into its team with req.TeamRole, as
	// CheckMemberChange lets it add a member of that role; anyone else fails
	// with ErrForbidden. The Invite it returns holds the only copy of the
	// code.
	CreateInvite(ctx context.Context, by Principal, req InviteRequest) (Invite, error)

	// AcceptInvite creates an account with the invite's role and signs it in,
	// and puts it in the invite's team, if any, in the same transaction. A
	// team invite whose creator may no longer add a member of its role
	// fails with ErrConflict.
	// An unknown code fails with ErrNotFound, an expired invite with
	// ErrExpired, an accepted invite or a taken email with ErrConflict, and an
	// email other than the one the invite names, ignoring ASCII letter case,
	// with ErrForbidden. A refusal leaves the invite usable, so the holder of
	// an invite that names no email can learn from ErrConflict which emails
	// have accounts, until the invite is used. An admin who wants that kept
	// from the invitee names the email in the invite.
	AcceptInvite(ctx context.Context, acc InviteAcceptance) (Session, error)
}

// ComputerLifecycle runs each account's one computer through the states of
// ComputerState; the computer of a call is that of p's account. Each change
// of state logs computer.state_changed, and concurrent changes of one
// computer run one at a time. A use case the computer's state does not allow
// fails with ErrConflict. A change runs to its end even when ctx ends first:
// ctx bounds only the wait, and the call then fails with the cause of ctx.
// A step that fails is no error: the status comes back Failed, with the cause
// and the operator's fix.
type ComputerLifecycle interface {
	// ComputerStatus returns p's computer as clients see it, Absent before
	// its first wake.
	ComputerStatus(ctx context.Context, p Principal) (ComputerStatus, error)

	// WakeComputer brings p's computer to Ready. An Absent one is
	// provisioned and booted cold. A Hibernated one is restored from its
	// checkpoint; when there is none or the restore fails, it boots cold from
	// its volumes and the status carries DetailColdBootFallback. A Ready one
	// comes back as it is, and a wake that finds another change under way
	// waits for it. A Failed computer is refused: RecoverComputer is the way
	// back, once the operator has applied the fix.
	WakeComputer(ctx context.Context, p Principal) (ComputerStatus, error)

	// HibernateComputer saves p's Ready computer and stops it, as the idle
	// timeout and a server shutdown do. A save that fails still stops it, and
	// its next wake boots cold. A Hibernated computer comes back as it is.
	HibernateComputer(ctx context.Context, p Principal) (ComputerStatus, error)

	// ResetComputer stops p's Ready or Hibernated computer, drops its root
	// filesystem and checkpoint, and boots it cold from its volumes. Files
	// under /home/ubuntu and /workspace stay; installed packages and open
	// windows go.
	ResetComputer(ctx context.Context, p Principal) (ComputerStatus, error)

	// RecoverComputer brings p's Failed computer to Ready by redoing the step
	// that failed: provisioning, or a cold boot from its volumes, dropping
	// any checkpoint.
	RecoverComputer(ctx context.Context, p Principal) (ComputerStatus, error)
}

// LiveView shows p's computer screen to p's clients and lets one holder at a
// time control it: only the holder of the screen lease reaches the screen
// with input, and each handoff releases the keys and buttons the old holder
// left held. A lease ends once, at the first of release, expiry (no heartbeat
// for ComputerOptions.LeaseTimeout), takeover, the end of its holder's session
// and its computer leaving Ready. The first four log screen.lease_released
// with their reason; the last is told by computer.state_changed. When a lease held by a person ends and no
// other person takes over, screen.human_changed is logged too, so the agent
// takes a fresh screenshot before it acts. Every use case but ReleaseScreen
// fails with ErrConflict while the computer is not Ready.
//
// Each use lives no longer than p's session: once the session is revoked, by
// SignOut or a refresh-token reuse, or its refresh expiry passes, every use
// case fails with ErrUnauthenticated, WatchScreen returns with it, and the
// session's lease ends with ReleasedOnSessionEnd. The access token's expiry
// does not end a use already running.
type LiveView interface {
	// WatchScreen sends p's screen to send: a ScreenResize with its size and
	// tiles that cover it, then tiles for each change, and again a
	// ScreenResize and whole-screen tiles after each resize. Each message is
	// send's to keep. WatchScreen returns when ctx ends, with its cause; when
	// send fails, with that error; with ErrConflict when the computer leaves
	// Ready; and with ErrUnauthenticated when p's session ends.
	WatchScreen(ctx context.Context, p Principal, send func(ScreenView) error) error

	// AcquireScreen makes p's session the holder of the screen lease and
	// returns a new lease that expires LeaseTimeout from now. Taking the
	// lease from another holder is a takeover: that lease ends with
	// ReleasedByTakeover, so the agent learns it lost the screen. Each
	// acquisition logs screen.lease_acquired.
	AcquireScreen(ctx context.Context, p Principal) (ScreenLease, error)

	// RenewScreen is the holder's heartbeat: it moves the lease's expiry to
	// LeaseTimeout from now. A lease that expired fails with ErrExpired,
	// which tells the client to acquire again; one that ended otherwise, or
	// is not p's, fails with ErrForbidden. The first end decides, so a lease
	// that expired and was then taken over fails with ErrExpired.
	RenewScreen(ctx context.Context, p Principal, lease LeaseID) (ScreenLease, error)

	// ReleaseScreen ends p's lease with ReleasedByHolder. Releasing a lease
	// of p's that has ended already succeeds, whatever the computer's state;
	// one that is not p's fails with ErrForbidden.
	ReleaseScreen(ctx context.Context, p Principal, lease LeaseID) error

	// SendScreenInput sends in to the screen under p's lease. It fails as
	// RenewScreen does for a lease that has ended or is not p's, and it does
	// not renew the lease.
	SendScreenInput(ctx context.Context, p Principal, lease LeaseID, in ScreenInput) error
}

// Sessions signs accounts in and out and resolves the tokens of each request.
type Sessions interface {
	// SignIn starts a session for the account the credentials name. An unknown
	// email and a wrong password both fail with ErrUnauthenticated, so the
	// answer does not reveal which emails have accounts.
	SignIn(ctx context.Context, creds Credentials) (Session, error)

	// Refresh rotates a session's tokens: it returns new ones and
	// refreshToken stops working. A refresh token that was already rotated
	// away revokes the whole session and ends its LiveView uses, since only
	// a replay or a thief holds one, and fails with ErrUnauthenticated; the
	// revocation stands although the call fails. An expired refresh token
	// fails with ErrExpired, an unknown or revoked one with
	// ErrUnauthenticated.
	Refresh(ctx context.Context, refreshToken string) (Session, error)

	// SignOut revokes p's session, so both of its tokens stop working and
	// every LiveView use of the session ends. A session revoked before, by
	// another sign-out or a refresh-token reuse, fails with
	// ErrUnauthenticated.
	SignOut(ctx context.Context, p Principal) error

	// Authenticate resolves a bearer access token to the principal it acts
	// for. An unknown or revoked token fails with ErrUnauthenticated; an
	// expired one with ErrExpired, which tells the client to refresh.
	Authenticate(ctx context.Context, accessToken string) (Principal, error)
}
