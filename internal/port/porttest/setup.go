package porttest

import (
	"context"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

func setupToken(ctx context.Context, tx port.RepoTx) (port.TokenHash, error) {
	return tx.SetupToken(ctx)
}

// checkSetupTokenLatestPutWins: there is no setup token until one is put,
// and each put replaces the one before, so only the token of the latest
// operator log line claims the instance.
func checkSetupTokenLatestPutWins(t *testing.T, repo port.Repo) {
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error {
		_, err := tx.SetupToken(ctx)

		return err
	})

	first, latest := newHash(), newHash()
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.PutSetupToken(ctx, first)
	})
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.PutSetupToken(ctx, latest)
	})

	equal(t, "setup token after two puts", read(t, repo, setupToken), latest)
}

// checkSetupClaimOnce: once claimed, the instance stays claimed and its
// token is gone, so no setup token, old or new, can claim it again.
func checkSetupClaimOnce(t *testing.T, repo port.Repo) {
	token := newHash()
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.PutSetupToken(ctx, token)
	})
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.ClaimSetup(ctx)
	})

	failsWith(t, repo, port.ErrSetupClaimed, func(ctx context.Context, tx port.RepoTx) error {
		_, err := tx.SetupToken(ctx)

		return err
	})
	failsWith(t, repo, port.ErrSetupClaimed, func(ctx context.Context, tx port.RepoTx) error {
		return tx.PutSetupToken(ctx, newHash())
	})
	failsWith(t, repo, port.ErrSetupClaimed, func(ctx context.Context, tx port.RepoTx) error {
		return tx.ClaimSetup(ctx)
	})
}
