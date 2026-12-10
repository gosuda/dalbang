package app

import (
	"context"
	"errors"

	"gosuda.org/dalbang/internal/port"
)

// policyOf returns the policy owner's computer starts under: that of
// owner's team, or port.DefaultTeamPolicy for an account in no team.
func policyOf(ctx context.Context, tx port.RepoTx, owner port.AccountID) (port.TeamPolicy, error) {
	m, err := tx.Membership(ctx, owner)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return port.DefaultTeamPolicy, nil
	case err != nil:
		return port.TeamPolicy{}, err
	}

	team, err := tx.Team(ctx, m.Team)
	if err != nil {
		return port.TeamPolicy{}, err
	}

	return team.Policy, nil
}

// policy reads owner's policy as policyOf does, in a transaction of its own.
func (c *computers) policy(ctx context.Context, owner port.AccountID) (port.TeamPolicy, error) {
	var p port.TeamPolicy

	err := c.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		p, err = policyOf(ctx, tx, owner)

		return err
	})

	return p, err
}
