// Package porttest checks an implementation of port.Repo against the
// contract package port documents, so every implementation, the SQLite one
// and the fakes alike, behaves the same for the code that relies on it.
package porttest

import (
	"context"
	"errors"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// Run checks every documented port.Repo and port.RepoTx contract against the
// repos open returns, one fresh repo per case. open must return an empty,
// ready repo and close it through t.Cleanup.
func Run(t *testing.T, open func(t *testing.T) port.Repo) {
	t.Helper()

	cases := []struct {
		name  string
		check func(t *testing.T, repo port.Repo)
	}{
		{"Ready", checkReady},
		{"SetupTokenLatestPutWins", checkSetupTokenLatestPutWins},
		{"SetupClaimOnce", checkSetupClaimOnce},
		{"AccountsByIDAndEmail", checkAccountsByIDAndEmail},
		{"AccountConflicts", checkAccountConflicts},
		{"AccountEmailFoldsASCIIOnly", checkAccountEmailFoldsASCIIOnly},
		{"AccountNeedsPasswordHash", checkAccountNeedsPasswordHash},
		{"SessionsByTokenHashes", checkSessionsByTokenHashes},
		{"SessionConflicts", checkSessionConflicts},
		{"RotationKeepsRefreshHistory", checkRotationKeepsRefreshHistory},
		{"RevokedSessionsStayFindable", checkRevokedSessionsStayFindable},
		{"ReuseRevocationKeptWhenFnSucceeds", checkReuseRevocationKept},
		{"InvitesByCode", checkInvitesByCode},
		{"InviteConflicts", checkInviteConflicts},
		{"InviteAcceptOnce", checkInviteAcceptOnce},
		{"EventsInCommitOrder", checkEventsInCommitOrder},
		{"EventsPage", checkEventsPage},
		{"EventIDConflict", checkEventIDConflict},
		{"RollbackOnError", checkRollbackOnError},
		{"RollbackOnPanic", checkRollbackOnPanic},
		{"CodedFailureChangesNothing", checkCodedFailureChangesNothing},
		{"TxDeadAfterReturn", checkTxDeadAfterReturn},
		{"RaceToClaimSetup", checkRaceToClaimSetup},
		{"RaceToAcceptInvite", checkRaceToAcceptInvite},
		{"SerializableReadThenWrite", checkSerializableReadThenWrite},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.check(t, open(t))
		})
	}
}

type txFunc = func(ctx context.Context, tx port.RepoTx) error

// commit runs fn in one transaction and stops the test when it fails.
func commit(t *testing.T, repo port.Repo, fn txFunc) {
	t.Helper()

	if err := repo.Tx(t.Context(), fn); err != nil {
		t.Fatalf("Tx: %v", err)
	}
}

// read runs get in one transaction and returns what it found, stopping the
// test when it fails.
func read[T any](t *testing.T, repo port.Repo, get func(ctx context.Context, tx port.RepoTx) (T, error)) T {
	t.Helper()

	var v T
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		var err error
		v, err = get(ctx, tx)

		return err
	})

	return v
}

// failsWith runs fn in one transaction and reports an error unless the
// transaction fails with want.
func failsWith(t *testing.T, repo port.Repo, want error, fn txFunc) {
	t.Helper()

	if err := repo.Tx(t.Context(), fn); !errors.Is(err, want) {
		t.Errorf("Tx error = %v, want %v", err, want)
	}
}

// onlyErr turns a lookup into a txFunc that keeps only its error.
func onlyErr[T any](get func(ctx context.Context, tx port.RepoTx) (T, error)) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error {
		_, err := get(ctx, tx)

		return err
	}
}

func equal[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()

	if got != want {
		t.Errorf("%s = %+v, want %+v", what, got, want)
	}
}
