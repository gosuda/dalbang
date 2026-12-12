package porttest

import (
	"context"
	"errors"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

func accountByID(id port.AccountID) func(ctx context.Context, tx port.RepoTx) (port.Account, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.Account, error) {
		return tx.Account(ctx, id)
	}
}

func accountByEmail(email string) func(ctx context.Context, tx port.RepoTx) (port.Account, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.Account, error) {
		a, _, err := tx.AccountByEmail(ctx, email)

		return a, err
	}
}

// checkAccountsByIDAndEmail: an account is found by its ID and by its email
// in any ASCII letter case, keeps the case it was stored with, and comes with
// the password hash sign-in verifies.
func checkAccountsByIDAndEmail(t *testing.T, repo port.Repo) {
	ada := newAccount("acc-ada", "Ada.Lovelace@Example.com")
	hash := newPasswordHash()
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateAccount(ctx, ada, hash)
	})

	equalAccount(t, "account by ID", read(t, repo, accountByID(ada.ID)), ada)

	var gotHash port.PasswordHash
	byEmail := read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.Account, error) {
		a, h, err := tx.AccountByEmail(ctx, "ada.lovelace@EXAMPLE.COM")
		gotHash = h

		return a, err
	})
	equalAccount(t, "account by email in other case", byEmail, ada)
	equal(t, "password hash", gotHash, hash)

	failsWith(t, repo, port.ErrNotFound, onlyErr(accountByID("acc-nobody")))
	failsWith(t, repo, port.ErrNotFound, onlyErr(accountByEmail("nobody@example.com")))
}

// checkAccountEmailConfirmed: an account keeps whether its email is
// confirmed, read by ID and by email, since the server mails only a
// confirmed address.
func checkAccountEmailConfirmed(t *testing.T, repo port.Repo) {
	confirmed := newAccount("acc-confirmed", "confirmed@example.com")
	confirmed.EmailConfirmed = true
	chosen := newAccount("acc-chosen", "chosen@example.com")

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.CreateAccount(ctx, confirmed, newPasswordHash()), tx.CreateAccount(ctx, chosen, newPasswordHash()))
	})

	for _, want := range []port.Account{confirmed, chosen} {
		equalAccount(t, "account by ID", read(t, repo, accountByID(want.ID)), want)
		equalAccount(t, "account by email", read(t, repo, accountByEmail(want.Email)), want)
	}
}

// checkAccountSSOCreated: an account keeps whether a single sign-on sign-in
// created it, read by ID and by email and through a change of its address,
// since such an account's password is one no one knows.
func checkAccountSSOCreated(t *testing.T, repo port.Repo) {
	made := newAccount("acc-made", "made@example.com")
	made.SSOCreated = true
	chosen := newAccount("acc-chosen", "chosen@example.com")

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.CreateAccount(ctx, made, newPasswordHash()), tx.CreateAccount(ctx, chosen, newPasswordHash()))
	})

	for _, want := range []port.Account{made, chosen} {
		equalAccount(t, "account by ID", read(t, repo, accountByID(want.ID)), want)
		equalAccount(t, "account by email", read(t, repo, accountByEmail(want.Email)), want)
	}

	commit(t, repo, changeAccountEmail(made.ID, "moved@example.com"))
	commit(t, repo, confirmAccountEmail(made.ID))

	made.Email, made.EmailConfirmed = "moved@example.com", true
	equalAccount(t, "account after a change of address", read(t, repo, accountByID(made.ID)), made)
}

// checkAccountConflicts: an account ID, and an email ignoring ASCII letter
// case, belong to one account only.
func checkAccountConflicts(t *testing.T, repo port.Repo) {
	addAccount(t, repo, "acc-ada", "ada@example.com")

	for _, a := range []port.Account{
		newAccount("acc-ada", "other@example.com"),
		newAccount("acc-other", "ADA@example.COM"),
	} {
		failsWith(t, repo, port.ErrConflict, func(ctx context.Context, tx port.RepoTx) error {
			return tx.CreateAccount(ctx, a, newPasswordHash())
		})
	}
}

// checkAccountEmailFoldsASCIIOnly: emails match ignoring ASCII letter case
// only. U+212A KELVIN SIGN folds to k under Unicode rules, so a store that
// folds Unicode would merge two different addresses, and disagree with the
// invite email check of internal/app.
func checkAccountEmailFoldsASCIIOnly(t *testing.T, repo port.Repo) {
	addAccount(t, repo, "acc-kim", "kim@example.com")
	kelvin := addAccount(t, repo, "acc-kelvin", "\u212aim@example.com")

	equal(t, "account by Kelvin sign email", read(t, repo, accountByEmail(kelvin.Email)).ID, kelvin.ID)
}

// checkAccountNeedsPasswordHash: an account is never stored without a
// password hash, so CreateAccount refuses an empty one.
func checkAccountNeedsPasswordHash(t *testing.T, repo port.Repo) {
	refused(t, repo, "CreateAccount with an empty password hash", func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateAccount(ctx, newAccount("acc-ada", "ada@example.com"), "")
	})
}
