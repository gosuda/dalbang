package http_test

import (
	"context"
	"crypto/rand"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeApp is a port.App whose answers each test sets. Authenticate
// accepts accessToken alone, and every use case records its input in calls,
// but the computer use cases, which the fakeComputer answers and records,
// and the agent use cases, which the fakeAgent answers and records.
type fakeApp struct {
	*fakeComputer
	*fakeAgent
	*fakeVault
	*fakeFiles
	*fakeMemory
	*fakeRoutines
	*fakeLibrary
	*fakeMCP
	*fakeVoice
	*fakeChannels
	*fakeSSO
	*fakeTeams
	*fakeNotices
	*fakeEmail

	accessToken string
	principal   port.Principal
	session     port.Session
	invite      port.Invite
	usage       port.UsageSummary
	claimed     bool
	status      port.ServerStatus

	// err fails every use case but Authenticate; authErr fails Authenticate.
	err     error
	authErr error

	// readyEntered, when set, is closed as Ready starts; Ready then waits
	// for readyRelease.
	readyEntered, readyRelease chan struct{}

	calls []any
}

type createInviteCall struct {
	by  port.Principal
	req port.InviteRequest
}

type refreshCall struct{ refreshToken string }

type signOutCall struct{ p port.Principal }

type readyCall struct{}

type usageCall struct{ p port.Principal }

type setupClaimedCall struct{}

type serverStatusCall struct{ p port.Principal }

// seoul is a zone other than UTC. The fakes make their times in it, so the
// tests check that every time goes out in UTC.
var seoul = time.FixedZone("KST", 9*60*60)

// newFakeApp returns a fake whose tokens and codes are fresh random secrets.
func newFakeApp() *fakeApp {
	created := time.Date(2026, 12, 1, 18, 30, 0, 0, seoul)

	return &fakeApp{
		fakeComputer: newFakeComputer(),
		fakeAgent:    newFakeAgent(),
		fakeVault:    newFakeVault(),
		fakeFiles:    newFakeFiles(),
		fakeLibrary:  newFakeLibrary(),
		fakeMCP:      newFakeMCP(),
		fakeChannels: newFakeChannels(),
		fakeSSO:      newFakeSSO(),
		fakeMemory:   newFakeMemory(),
		fakeRoutines: newFakeRoutines(),
		fakeVoice:    newFakeVoice(),
		fakeTeams:    newFakeTeams(),
		fakeNotices:  newFakeNotices(),
		fakeEmail:    newFakeEmail(),
		accessToken:  rand.Text(),
		principal: port.Principal{
			Account: port.Account{
				ID:        "account-ada",
				Email:     "ada@example.com",
				Name:      "Ada",
				Role:      port.RoleAdmin,
				CreatedAt: created,
			},
			SessionID: "session-ada",
		},
		session: port.Session{
			AccessToken:      rand.Text(),
			AccessExpiresAt:  created.Add(15 * time.Minute),
			RefreshToken:     rand.Text(),
			RefreshExpiresAt: created.Add(30 * 24 * time.Hour),
		},
		invite: port.Invite{
			ID:        "invite-bo",
			Code:      rand.Text(),
			Email:     "bo@example.com",
			Role:      port.RoleMember,
			ExpiresAt: created.Add(7 * 24 * time.Hour),
			CreatedBy: "account-ada",
		},
		usage: port.UsageSummary{
			From:    time.Date(2026, 12, 1, 9, 0, 0, 0, seoul),
			To:      time.Date(2027, 1, 1, 9, 0, 0, 0, seoul),
			Tokens:  port.TokenUsage{Input: 120450, CachedInput: 110000, Output: 8120},
			Budget:  5000000,
			Reached: true,
		},
		claimed: true,
		status:  port.ServerStatus{Voice: port.Available, Realtime: port.Unavailable, Disk: port.DiskNearlyFull, Push: port.Unavailable, Email: port.EmailUnavailable},
	}
}

func (f *fakeApp) IssueSetupToken(context.Context) (string, error) {
	return rand.Text(), f.err
}

func (f *fakeApp) Setup(_ context.Context, claim port.SetupClaim) (port.Session, error) {
	f.calls = append(f.calls, claim)

	return f.session, f.err
}

func (f *fakeApp) CreateInvite(_ context.Context, by port.Principal, req port.InviteRequest) (port.Invite, error) {
	f.calls = append(f.calls, createInviteCall{by: by, req: req})

	return f.invite, f.err
}

func (f *fakeApp) AcceptInvite(_ context.Context, acc port.InviteAcceptance) (port.Session, error) {
	f.calls = append(f.calls, acc)

	return f.session, f.err
}

func (f *fakeApp) SignIn(_ context.Context, creds port.Credentials) (port.Session, error) {
	f.calls = append(f.calls, creds)

	return f.session, f.err
}

func (f *fakeApp) Refresh(_ context.Context, refreshToken string) (port.Session, error) {
	f.calls = append(f.calls, refreshCall{refreshToken: refreshToken})

	return f.session, f.err
}

func (f *fakeApp) SignOut(_ context.Context, p port.Principal) error {
	f.calls = append(f.calls, signOutCall{p: p})

	return f.err
}

func (f *fakeApp) Authenticate(_ context.Context, accessToken string) (port.Principal, error) {
	switch {
	case f.authErr != nil:
		return port.Principal{}, f.authErr
	case accessToken != f.accessToken:
		return port.Principal{}, port.ErrUnauthenticated
	default:
		return f.principal, nil
	}
}

func (f *fakeApp) Ready(ctx context.Context) error {
	f.calls = append(f.calls, readyCall{})

	if f.readyEntered != nil {
		close(f.readyEntered)

		select {
		case <-f.readyRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return f.err
}

func (f *fakeApp) UsageSummary(_ context.Context, p port.Principal) (port.UsageSummary, error) {
	f.calls = append(f.calls, usageCall{p: p})

	return f.usage, f.err
}

func (f *fakeApp) SetupClaimed(context.Context) (bool, error) {
	f.calls = append(f.calls, setupClaimedCall{})

	return f.claimed, f.err
}

func (f *fakeApp) ServerStatus(_ context.Context, p port.Principal) (port.ServerStatus, error) {
	f.calls = append(f.calls, serverStatusCall{p: p})

	return f.status, f.err
}
