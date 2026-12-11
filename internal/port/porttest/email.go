package porttest

import (
	"context"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// emailChecks are the contracts of the stores that confirm an address: the
// account's email and its confirmation, and the links waiting to be followed.
var emailChecks = []check{
	{"AccountEmailChange", checkAccountEmailChange},
	{"AccountEmailChangeRefusals", checkAccountEmailChangeRefusals},
	{"EmailConfirmationTakenOnce", checkEmailConfirmationTakenOnce},
	{"EmailConfirmationNamesStoredAccount", checkEmailConfirmationNamesStoredAccount},
	{"RaceToTakeEmailConfirmation", checkRaceToTakeEmailConfirmation},
	{"LapsedEmailConfirmationsDeleted", checkLapsedEmailConfirmationsDeleted},
	{"EmailConfirmationsCounted", checkEmailConfirmationsCounted},
}

func changeAccountEmail(id port.AccountID, email string) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.ChangeAccountEmail(ctx, id, email) }
}

func confirmAccountEmail(id port.AccountID) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.ConfirmAccountEmail(ctx, id) }
}

// checkAccountEmailChange: changing an account's email moves it: the account
// is found by the new email in any ASCII letter case and no longer by the old
// one, a confirmed account comes out unconfirmed, and the account's own email
// in another letter case is no other account's. Confirming sets the flag.
func checkAccountEmailChange(t *testing.T, repo port.Repo) {
	ada := newAccount("acc-ada", "ada@example.com")
	ada.EmailConfirmed = true
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateAccount(ctx, ada, newPasswordHash())
	})

	commit(t, repo, changeAccountEmail(ada.ID, "Ada.Lovelace@example.org"))

	moved := ada
	moved.Email, moved.EmailConfirmed = "Ada.Lovelace@example.org", false
	equalAccount(t, "account after the change", read(t, repo, accountByID(ada.ID)), moved)
	equalAccount(t, "account by the new email in another case", read(t, repo, accountByEmail("ada.lovelace@EXAMPLE.org")), moved)
	failsWith(t, repo, port.ErrNotFound, onlyErr(accountByEmail("ada@example.com")))

	commit(t, repo, confirmAccountEmail(ada.ID))

	moved.EmailConfirmed = true
	equalAccount(t, "account after the confirmation", read(t, repo, accountByID(ada.ID)), moved)

	commit(t, repo, changeAccountEmail(ada.ID, "ADA.LOVELACE@example.org"))

	moved.Email, moved.EmailConfirmed = "ADA.LOVELACE@example.org", false
	equalAccount(t, "account after a change of letter case", read(t, repo, accountByID(ada.ID)), moved)
}

// checkAccountEmailChangeRefusals: another account's email, in any ASCII
// letter case, is refused and changes nothing, and an unknown account is
// not found, to change or to confirm.
func checkAccountEmailChangeRefusals(t *testing.T, repo port.Repo) {
	addAccount(t, repo, "acc-ada", "ada@example.com")
	bob := addAccount(t, repo, "acc-bob", "bob@example.com")

	failsWith(t, repo, port.ErrConflict, changeAccountEmail(bob.ID, "ADA@example.COM"))
	equalAccount(t, "bob after the refused change", read(t, repo, accountByID(bob.ID)), bob)
	equalAccount(t, "bob by his email after the refused change", read(t, repo, accountByEmail(bob.Email)), bob)

	failsWith(t, repo, port.ErrNotFound, changeAccountEmail("acc-nobody", "nobody@example.com"))
	failsWith(t, repo, port.ErrNotFound, confirmAccountEmail("acc-nobody"))
}

func newEmailConfirmation(account port.AccountID, email string) port.EmailConfirmationRecord {
	return port.EmailConfirmationRecord{
		Hash: newHash(), Account: account, Email: email, ExpiresAt: created.Add(port.EmailConfirmationLifetime),
	}
}

func createEmailConfirmation(rec port.EmailConfirmationRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateEmailConfirmation(ctx, rec) }
}

func takeEmailConfirmation(h port.TokenHash) func(ctx context.Context, tx port.RepoTx) (port.EmailConfirmationRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.EmailConfirmationRecord, error) {
		return tx.TakeEmailConfirmation(ctx, h)
	}
}

func countEmailConfirmationsOf(account port.AccountID) func(ctx context.Context, tx port.RepoTx) (int, error) {
	return func(ctx context.Context, tx port.RepoTx) (int, error) {
		return tx.CountEmailConfirmationsOf(ctx, account)
	}
}

func countEmailConfirmationsTo(email string) func(ctx context.Context, tx port.RepoTx) (int, error) {
	return func(ctx context.Context, tx port.RepoTx) (int, error) {
		return tx.CountEmailConfirmationsTo(ctx, email)
	}
}

// checkEmailConfirmationTakenOnce: a link comes back whole from its one take
// and is gone after; a taken hash conflicts.
func checkEmailConfirmationTakenOnce(t *testing.T, repo port.Repo) {
	rec := newEmailConfirmation(addAccount(t, repo, "acc-ada", "ada@example.com").ID, "Ada@Example.com")
	commit(t, repo, createEmailConfirmation(rec))

	failsWith(t, repo, port.ErrConflict, createEmailConfirmation(rec))
	deepEqual(t, "taken link", read(t, repo, takeEmailConfirmation(rec.Hash)), rec)
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeEmailConfirmation(rec.Hash)))
}

// checkEmailConfirmationNamesStoredAccount: a link of a missing account is
// refused.
func checkEmailConfirmationNamesStoredAccount(t *testing.T, repo port.Repo) {
	refused(t, repo, "link of a missing account", createEmailConfirmation(newEmailConfirmation("acc-nobody", "nobody@example.com")))
}

// checkRaceToTakeEmailConfirmation: of takes racing on one link, exactly one
// gets it.
func checkRaceToTakeEmailConfirmation(t *testing.T, repo port.Repo) {
	rec := newEmailConfirmation(addAccount(t, repo, "acc-ada", "ada@example.com").ID, "ada@example.com")
	commit(t, repo, createEmailConfirmation(rec))

	oneWins(t, race(t, repo, func(int) txFunc { return onlyErr(takeEmailConfirmation(rec.Hash)) }), port.ErrNotFound)
}

// checkLapsedEmailConfirmationsDeleted: deleting the lapsed links deletes
// those whose expiry is not after the time given, at the instant included,
// and keeps the rest.
func checkLapsedEmailConfirmationsDeleted(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID

	lapsed, lapsing, live := newEmailConfirmation(ada, "ada@example.com"), newEmailConfirmation(ada, "ada@example.com"), newEmailConfirmation(bob, "bob@example.com")
	lapsed.ExpiresAt = created.Add(-time.Second)
	lapsing.ExpiresAt = created.Add(500 * time.Millisecond)
	live.ExpiresAt = created.Add(time.Second + time.Nanosecond)

	for _, rec := range []port.EmailConfirmationRecord{lapsed, lapsing, live} {
		commit(t, repo, createEmailConfirmation(rec))
	}

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.DeleteLapsedEmailConfirmations(ctx, created.Add(500*time.Millisecond))
	})

	deepEqual(t, "ada's links after the lapsed went", read(t, repo, countEmailConfirmationsOf(ada)), 0)
	deepEqual(t, "bob's links after the lapsed went", read(t, repo, countEmailConfirmationsOf(bob)), 1)
	deepEqual(t, "the live link", read(t, repo, takeEmailConfirmation(live.Hash)), live)
}

// checkEmailConfirmationsCounted: links are counted by the account that
// asked and, apart, by the address they were mailed to, ignoring ASCII
// letter case and whichever account asked; a link taken is no longer counted.
func checkEmailConfirmationsCounted(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID

	toAda, again := newEmailConfirmation(ada, "Ada@Example.com"), newEmailConfirmation(ada, "ada@example.com")
	toAdaFromBob, toBob := newEmailConfirmation(bob, "ADA@EXAMPLE.COM"), newEmailConfirmation(bob, "bob@example.com")

	for _, rec := range []port.EmailConfirmationRecord{toAda, again, toAdaFromBob, toBob} {
		commit(t, repo, createEmailConfirmation(rec))
	}

	deepEqual(t, "links of ada", read(t, repo, countEmailConfirmationsOf(ada)), 2)
	deepEqual(t, "links of bob", read(t, repo, countEmailConfirmationsOf(bob)), 2)
	deepEqual(t, "links to ada's address", read(t, repo, countEmailConfirmationsTo("aDa@example.com")), 3)
	deepEqual(t, "links to bob's address", read(t, repo, countEmailConfirmationsTo("bob@example.com")), 1)
	deepEqual(t, "links to an address nobody asked for", read(t, repo, countEmailConfirmationsTo("cy@example.com")), 0)

	read(t, repo, takeEmailConfirmation(toAda.Hash))

	deepEqual(t, "links of ada after a take", read(t, repo, countEmailConfirmationsOf(ada)), 1)
	deepEqual(t, "links to ada's address after a take", read(t, repo, countEmailConfirmationsTo("ada@example.com")), 2)
}
