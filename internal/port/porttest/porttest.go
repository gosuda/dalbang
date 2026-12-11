// Package porttest checks an implementation of port.Repo against the
// contract package port documents, so every implementation, the SQLite one
// and the fakes alike, behaves the same for the code that relies on it.
package porttest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// Run checks every documented port.Repo and port.RepoTx contract against the
// repos open returns, one fresh repo per case. open must return an empty,
// ready repo and close it through t.Cleanup.
func Run(t *testing.T, open func(t *testing.T) port.Repo) {
	t.Helper()

	cases := slices.Concat([]check{
		{"Ready", checkReady},
		{"SetupTokenLatestPutWins", checkSetupTokenLatestPutWins},
		{"SetupClaimOnce", checkSetupClaimOnce},
		{"AccountsByIDAndEmail", checkAccountsByIDAndEmail},
		{"AccountEmailConfirmed", checkAccountEmailConfirmed},
		{"AccountSSOCreated", checkAccountSSOCreated},
		{"AccountConflicts", checkAccountConflicts},
		{"AccountEmailFoldsASCIIOnly", checkAccountEmailFoldsASCIIOnly},
		{"AccountNeedsPasswordHash", checkAccountNeedsPasswordHash},
		{"SessionsByTokenHashes", checkSessionsByTokenHashes},
		{"SessionConflicts", checkSessionConflicts},
		{"SessionNamesStoredAccount", checkSessionNamesStoredAccount},
		{"RotationKeepsRefreshHistory", checkRotationKeepsRefreshHistory},
		{"RevokedSessionsStayFindable", checkRevokedSessionsStayFindable},
		{"ReuseRevocationKeptWhenFnSucceeds", checkReuseRevocationKept},
		{"InvitesByCode", checkInvitesByCode},
		{"InviteConflicts", checkInviteConflicts},
		{"InviteAcceptOnce", checkInviteAcceptOnce},
		{"InviteNamesStoredAccount", checkInviteNamesStoredAccount},
		{"ComputerRoundTrip", checkComputerRoundTrip},
		{"ComputerPutReplaces", checkComputerPutReplaces},
		{"ComputerMissingIsNotFound", checkComputerMissingIsNotFound},
		{"ComputerNamesStoredAccount", checkComputerNamesStoredAccount},
		{"ComputersInOwnerOrder", checkComputersInOwnerOrder},
		{"EventsInCommitOrder", checkEventsInCommitOrder},
		{"EventsPage", checkEventsPage},
		{"StreamEventsPage", checkStreamEventsPage},
		{"EventIDConflict", checkEventIDConflict},
		{"EventPayloadIsJSON", checkEventPayloadIsJSON},
		{"RollbackOnError", checkRollbackOnError},
		{"RollbackOnPanic", checkRollbackOnPanic},
		{"CodedFailureChangesNothing", checkCodedFailureChangesNothing},
		{"TxDeadAfterReturn", checkTxDeadAfterReturn},
		{"TxWaitEndsWithContext", checkTxWaitEndsWithContext},
		{"RaceToClaimSetup", checkRaceToClaimSetup},
		{"RaceToAcceptInvite", checkRaceToAcceptInvite},
		{"SerializableReadThenWrite", checkSerializableReadThenWrite},
	}, agentChecks, blobChecks, safetyChecks, memoryChecks, routineChecks, libraryChecks, channelChecks, teamChecks, retentionChecks, nativeChecks, emailChecks)

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.check(t, open(t))
		})
	}
}

// check is one documented contract, checked on a fresh repo.
type check struct {
	name  string
	check func(t *testing.T, repo port.Repo)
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

// refused runs fn in one transaction and reports an error unless the
// transaction fails with a storage failure: an error that carries no port
// error code, which is how storage refuses a write the port forbids.
func refused(t *testing.T, repo port.Repo, what string, fn txFunc) {
	t.Helper()

	err := repo.Tx(t.Context(), fn)
	if code, _ := port.Classify(err); err == nil || code != port.CodeInternal {
		t.Errorf("%s: error %v, want a storage failure", what, err)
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
