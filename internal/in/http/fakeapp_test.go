package http_test

import (
	"context"
	"crypto/rand"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeApp is a port.App whose answers each test sets. Authenticate accepts
// accessToken alone, and every use case records its input in calls.
type fakeApp struct {
	accessToken string
	principal   port.Principal
	session     port.Session
	invite      port.Invite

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

// newFakeApp returns a fake whose tokens and codes are fresh random secrets.
func newFakeApp() *fakeApp {
	created := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

	return &fakeApp{
		accessToken: rand.Text(),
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

func (*fakeApp) ComputerStatus(context.Context, port.Principal) (port.ComputerStatus, error) {
	return port.ComputerStatus{}, port.ErrUnavailable
}

func (*fakeApp) WakeComputer(context.Context, port.Principal) (port.ComputerStatus, error) {
	return port.ComputerStatus{}, port.ErrUnavailable
}

func (*fakeApp) HibernateComputer(context.Context, port.Principal) (port.ComputerStatus, error) {
	return port.ComputerStatus{}, port.ErrUnavailable
}

func (*fakeApp) ResetComputer(context.Context, port.Principal) (port.ComputerStatus, error) {
	return port.ComputerStatus{}, port.ErrUnavailable
}

func (*fakeApp) RecoverComputer(context.Context, port.Principal) (port.ComputerStatus, error) {
	return port.ComputerStatus{}, port.ErrUnavailable
}

func (*fakeApp) WatchScreen(context.Context, port.Principal, func(port.ScreenView) error) error {
	return port.ErrUnavailable
}

func (*fakeApp) AcquireScreen(context.Context, port.Principal) (port.ScreenLease, error) {
	return port.ScreenLease{}, port.ErrUnavailable
}

func (*fakeApp) RenewScreen(context.Context, port.Principal, port.LeaseID) (port.ScreenLease, error) {
	return port.ScreenLease{}, port.ErrUnavailable
}

func (*fakeApp) ReleaseScreen(context.Context, port.Principal, port.LeaseID) error {
	return port.ErrUnavailable
}

func (*fakeApp) SendScreenInput(context.Context, port.Principal, port.LeaseID, port.ScreenInput) error {
	return port.ErrUnavailable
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
