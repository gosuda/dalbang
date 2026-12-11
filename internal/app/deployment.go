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

// emailState is what the server does about notification email for account.
func (a *App) emailState(account port.Account) port.EmailState {
	switch {
	case a.notices.mailer == nil:
		return port.EmailUnavailable
	case account.EmailConfirmed:
		return port.EmailAvailable
	case a.notices.origin != "":
		return port.EmailUnconfirmed
	default:
		return port.EmailUnavailable
	}
}

// ServerStatus reports voice and realtime conversations available when the
// server was started with a speech endpoint and a realtime model, and
// measures the disk on every call. Push is available once StartEscalation
// made the VAPID key of a server that pushes. Email is available to p when
// the server has a relay and p's address is confirmed, and unconfirmed when
// p can confirm it: the server can mail the link too, which takes a public
// origin.
func (a *App) ServerStatus(ctx context.Context, p port.Principal) (port.ServerStatus, error) {
	space, err := a.disk.Space()
	if err != nil {
		return port.ServerStatus{}, fmt.Errorf("server status: %w", err)
	}

	status := port.ServerStatus{Voice: availability(a.speech != nil), Realtime: availability(a.realtime != nil), Disk: space.State(), Push: port.Unavailable, Email: a.emailState(p.Account)}

	if a.notices.pusher == nil {
		return status, nil
	}

	var key port.PushKey

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		key, err = tx.PushKey(ctx)

		return err
	})

	switch {
	case errors.Is(err, port.ErrNotFound):
		return status, nil
	case err != nil:
		return port.ServerStatus{}, fmt.Errorf("server status: %w", err)
	}

	if status.PushKey, err = key.Public(); err != nil {
		return port.ServerStatus{}, fmt.Errorf("server status: %w", err)
	}

	status.Push = port.Available

	return status, nil
}

func availability(configured bool) port.Availability {
	if configured {
		return port.Available
	}

	return port.Unavailable
}
