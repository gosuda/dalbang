package app

import (
	"context"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var _ port.Usage = (*App)(nil)

// UsageSummary sums p's account's usage records of this month, the ledger
// the runner writes for every model call.
func (a *agent) UsageSummary(ctx context.Context, p port.Principal) (port.UsageSummary, error) {
	var s port.UsageSummary

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		s, err = a.monthUsage(ctx, tx, p.Account.ID, time.Now())

		return err
	})
	if err != nil {
		return port.UsageSummary{}, fmt.Errorf("usage summary: %w", err)
	}

	return s, nil
}

// monthUsage is account's usage in the month that holds now, against the
// budget. The runner's budget check reads it too, so the budget a person
// sees reached is the one that stops their tasks.
func (a *agent) monthUsage(ctx context.Context, tx port.RepoTx, account port.AccountID, now time.Time) (port.UsageSummary, error) {
	from, to := port.UsageMonth(now)

	used, err := tx.AccountTokens(ctx, account, from, to)
	if err != nil {
		return port.UsageSummary{}, fmt.Errorf("tokens of the month: %w", err)
	}

	return port.UsageSummary{From: from, To: to, Tokens: used, Budget: a.budget, Reached: a.budget.Reached(used)}, nil
}
