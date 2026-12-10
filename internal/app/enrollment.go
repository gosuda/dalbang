package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// IssueSetupToken stores only the token's hash; the raw token goes to the
// caller once, for the operator log.
func (a *App) IssueSetupToken(ctx context.Context) (string, error) {
	token, h := newToken()

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return tx.PutSetupToken(ctx, h)
	})
	if err != nil {
		return "", fmt.Errorf("issue setup token: %w", err)
	}

	return token, nil
}

// Setup checks the token in a short transaction before it hashes the
// password, so a wrong token costs no argon2id run, and again in the
// transaction that claims, so the claim stands on the token current when it
// commits. The token has 256 bits, so guessing needs no attempt limit.
func (a *App) Setup(ctx context.Context, claim port.SetupClaim) (port.Session, error) {
	if err := claim.Validate(); err != nil {
		return port.Session{}, fmt.Errorf("setup: %w", err)
	}

	presented := hashToken(claim.Token)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return checkSetupToken(ctx, tx, presented)
	})
	if err != nil {
		return port.Session{}, fmt.Errorf("setup: %w", err)
	}

	password, err := a.passwords.hash(ctx, claim.Password)
	if err != nil {
		return port.Session{}, fmt.Errorf("setup: %w", err)
	}

	var sess port.Session

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := checkSetupToken(ctx, tx, presented); err != nil {
			return err
		}

		admin := newAccount(claim.Email, claim.Name, port.RoleAdmin, true)
		if err := tx.CreateAccount(ctx, admin, password); err != nil {
			return err
		}

		if err := tx.ClaimSetup(ctx); err != nil {
			return err
		}

		sess, err = welcome(ctx, tx, admin, fact{instanceStream, port.SetupClaimed{AccountID: admin.ID}})

		return err
	})
	if err != nil {
		return port.Session{}, fmt.Errorf("setup: %w", err)
	}

	return sess, nil
}

// checkSetupToken fails unless presented is the hash of the current setup
// token.
func checkSetupToken(ctx context.Context, tx port.RepoTx, presented port.TokenHash) error {
	issued, err := tx.SetupToken(ctx)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return port.ErrUnauthenticated
	case err != nil:
		return err
	case !sameHash(issued, presented):
		return port.ErrUnauthenticated
	default:
		return nil
	}
}

// CreateInvite returns the only copy of the code; storage keeps its hash.
// An invite onto the server is the admin's to give; one into a team, its
// owner's or manager's, of a role it may give.
func (a *App) CreateInvite(ctx context.Context, by port.Principal, req port.InviteRequest) (port.Invite, error) {
	if err := req.Validate(); err != nil {
		return port.Invite{}, fmt.Errorf("create invite: %w", err)
	}

	if req.TeamRole == "" && by.Account.Role != port.RoleAdmin {
		return port.Invite{}, fmt.Errorf("create invite: %w", port.ErrForbidden)
	}

	code, h := newToken()
	now := time.Now()
	inv := port.Invite{
		ID:        port.InviteID(rand.Text()),
		Code:      code,
		Email:     req.Email,
		Role:      req.Role,
		ExpiresAt: now.Add(inviteLifetime),
		CreatedBy: by.Account.ID,
		TeamRole:  req.TeamRole,
	}

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if inv.TeamRole != "" {
			var err error
			if inv.Team, err = teamInviteRight(ctx, tx, by.Account.ID, inv.TeamRole); err != nil {
				return err
			}
		}

		rec := port.InviteRecord{
			ID: inv.ID, CodeHash: h, Email: inv.Email, Role: inv.Role, ExpiresAt: inv.ExpiresAt, CreatedBy: inv.CreatedBy,
			Team: inv.Team, TeamRole: inv.TeamRole,
		}
		if err := tx.CreateInvite(ctx, rec); err != nil {
			return err
		}

		created := fact{inviteStream(inv.ID), port.InviteCreated{InviteID: inv.ID, Email: inv.Email, Role: inv.Role, ExpiresAt: inv.ExpiresAt}}

		return appendEvents(ctx, tx, accountStream(by.Account.ID), created)
	})
	if err != nil {
		return port.Invite{}, fmt.Errorf("create invite: %w", err)
	}

	return inv, nil
}

// AcceptInvite checks the invite in a short transaction before it hashes the
// password, so an unknown code costs no argon2id run, and again in the
// transaction that accepts, since the invite may expire or be accepted while
// the password is hashed.
func (a *App) AcceptInvite(ctx context.Context, acceptance port.InviteAcceptance) (port.Session, error) {
	if err := acceptance.Validate(); err != nil {
		return port.Session{}, fmt.Errorf("accept invite: %w", err)
	}

	presented := hashToken(acceptance.Code)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		_, err := admittingInvite(ctx, tx, presented, acceptance.Email)

		return err
	})
	if err != nil {
		return port.Session{}, fmt.Errorf("accept invite: %w", err)
	}

	password, err := a.passwords.hash(ctx, acceptance.Password)
	if err != nil {
		return port.Session{}, fmt.Errorf("accept invite: %w", err)
	}

	var sess port.Session

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		inv, err := admittingInvite(ctx, tx, presented, acceptance.Email)
		if err != nil {
			return err
		}

		account := newAccount(acceptance.Email, acceptance.Name, inv.Role, inv.Email != "")
		if err := tx.CreateAccount(ctx, account, password); err != nil {
			return err
		}

		if err := tx.AcceptInvite(ctx, inv.ID); err != nil {
			return err
		}

		sess, err = welcome(ctx, tx, account, fact{inviteStream(inv.ID), port.InviteAccepted{InviteID: inv.ID, AccountID: account.ID}})
		if err != nil || inv.Team == "" {
			return err
		}

		_, err = joinByInvite(ctx, tx, account.ID, inv)

		return err
	})
	if err != nil {
		return port.Session{}, fmt.Errorf("accept invite: %w", err)
	}

	return sess, nil
}

// admittingInvite returns the invite whose code hash is presented while it
// may still make an account for email.
func admittingInvite(ctx context.Context, tx port.RepoTx, presented port.TokenHash, email string) (port.InviteRecord, error) {
	inv, err := tx.InviteByCode(ctx, presented)

	switch {
	case err != nil:
		return port.InviteRecord{}, err
	case !time.Now().Before(inv.ExpiresAt):
		return port.InviteRecord{}, port.ErrExpired
	case inv.Accepted:
		return port.InviteRecord{}, port.ErrConflict
	case inv.Email != "" && asciiLower(inv.Email) != asciiLower(email):
		return port.InviteRecord{}, port.ErrForbidden
	default:
		return inv, nil
	}
}

// newAccount returns an account whose address is confirmed when someone but
// its holder named it: the operator who claimed the instance, or an invite
// that names it.
func newAccount(email, name string, role port.Role, confirmed bool) port.Account {
	return port.Account{ID: port.AccountID(rand.Text()), Email: email, Name: name, Role: role, CreatedAt: time.Now(), EmailConfirmed: confirmed}
}

// welcome logs what made a new account and its creation, and starts its
// first session.
func welcome(ctx context.Context, tx port.RepoTx, account port.Account, cause fact) (port.Session, error) {
	created := fact{accountStream(account.ID), port.AccountCreated{
		AccountID: account.ID,
		Email:     account.Email,
		Name:      account.Name,
		Role:      account.Role,
	}}
	if err := appendEvents(ctx, tx, accountStream(account.ID), cause, created); err != nil {
		return port.Session{}, err
	}

	return startSession(ctx, tx, account.ID, account.CreatedAt)
}
