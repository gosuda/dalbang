package app

import (
	"context"
	"errors"
	"fmt"

	"gosuda.org/dalbang/internal/port"
)

var _ port.Deployment = (*App)(nil)

// SetupClaimed reads the claim from the setup token's store, which refuses
// the token for good once Setup claimed the instance. Before the first
// IssueSetupToken there is no token, and the instance is unclaimed too.
func (a *App) SetupClaimed(ctx context.Context) (bool, error) {
	var claimed bool

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		_, err := tx.SetupToken(ctx)

		switch {
		case errors.Is(err, port.ErrSetupClaimed):
			claimed = true
		case errors.Is(err, port.ErrNotFound):
		case err != nil:
			return err
		}

		return nil
	})
	if err != nil {
		return false, fmt.Errorf("setup claimed: %w", err)
	}

	return claimed, nil
}

// ServerStatus reports voice unavailable on every deployment: this server
// has no speech endpoint to configure, so it can take no voice.
func (a *App) ServerStatus(context.Context, port.Principal) (port.ServerStatus, error) {
	space, err := a.disk.Space()
	if err != nil {
		return port.ServerStatus{}, fmt.Errorf("server status: %w", err)
	}

	return port.ServerStatus{Voice: port.Unavailable, Disk: space.State()}, nil
}
