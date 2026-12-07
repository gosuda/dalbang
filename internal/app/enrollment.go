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

// Setup counts every attempt against one instance-wide limit, and hashes the
// password before its transaction so that argon2id never holds one open.
func (a *App) Setup(ctx context.Context, claim port.SetupClaim) (port.Session, error) {
	if err := claim.Validate(); err != nil {
		return port.Session{}, fmt.Errorf("setup: %w", err)
	}

	if _, ok := a.setupTries.admit(instanceWide); !ok {
		return port.Session{}, fmt.Errorf("setup: %w", port.ErrRateLimited)
	}

	password, err := a.passwords.hash(ctx, claim.Password)
	if err != nil {
		return port.Session{}, fmt.Errorf("setup: %w", err)
	}

	presented := hashToken(claim.Token)

	var sess port.Session

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		issued, err := tx.SetupToken(ctx)

		switch {
		case errors.Is(err, port.ErrNotFound):
			return port.ErrUnauthenticated
		case err != nil:
			return err
		case !sameHash(issued, presented):
			return port.ErrUnauthenticated
		}

		admin := newAccount(claim.Email, claim.Name, port.RoleAdmin)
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

// CreateInvite returns the only copy of the code; storage keeps its hash.
func (a *App) CreateInvite(ctx context.Context, by port.Principal, req port.InviteRequest) (port.Invite, error) {
	if err := req.Validate(); err != nil {
		return port.Invite{}, fmt.Errorf("create invite: %w", err)
	}

	if by.Account.Role != port.RoleAdmin {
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
	}

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec := port.InviteRecord{ID: inv.ID, CodeHash: h, Email: inv.Email, Role: inv.Role, ExpiresAt: inv.ExpiresAt, CreatedBy: inv.CreatedBy}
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

// AcceptInvite hashes the password before its transaction so that argon2id
// never holds one open.
func (a *App) AcceptInvite(ctx context.Context, acceptance port.InviteAcceptance) (port.Session, error) {
	if err := acceptance.Validate(); err != nil {
		return port.Session{}, fmt.Errorf("accept invite: %w", err)
	}

	password, err := a.passwords.hash(ctx, acceptance.Password)
	if err != nil {
		return port.Session{}, fmt.Errorf("accept invite: %w", err)
	}

	presented := hashToken(acceptance.Code)

	var sess port.Session

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		inv, err := tx.InviteByCode(ctx, presented)
		if err != nil {
			return err
		}

		if err := admissible(inv, acceptance.Email); err != nil {
			return err
		}

		account := newAccount(acceptance.Email, acceptance.Name, inv.Role)
		if err := tx.CreateAccount(ctx, account, password); err != nil {
			return err
		}

		if err := tx.AcceptInvite(ctx, inv.ID); err != nil {
			return err
		}

		sess, err = welcome(ctx, tx, account, fact{inviteStream(inv.ID), port.InviteAccepted{InviteID: inv.ID, AccountID: account.ID}})

		return err
	})
	if err != nil {
		return port.Session{}, fmt.Errorf("accept invite: %w", err)
	}

	return sess, nil
}

func admissible(inv port.InviteRecord, email string) error {
	switch {
	case !time.Now().Before(inv.ExpiresAt):
		return port.ErrExpired
	case inv.Accepted:
		return port.ErrConflict
	case inv.Email != "" && asciiLower(inv.Email) != asciiLower(email):
		return port.ErrForbidden
	default:
		return nil
	}
}

func newAccount(email, name string, role port.Role) port.Account {
	return port.Account{ID: port.AccountID(rand.Text()), Email: email, Name: name, Role: role, CreatedAt: time.Now()}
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
