package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var errArchived = fmt.Errorf("the bot is archived: %w", port.ErrConflict)

func (a *agent) CreateBot(ctx context.Context, p port.Principal, s port.BotSettings) (port.Bot, error) {
	if err := a.checkSettings(ctx, s); err != nil {
		return port.Bot{}, fmt.Errorf("create bot: %w", err)
	}

	b := port.Bot{
		ID:           port.BotID(rand.Text()),
		Owner:        p.Account.ID,
		Status:       port.BotActive,
		CreatedAt:    time.Now(),
		Name:         s.Name,
		Avatar:       s.Avatar,
		Model:        s.Model,
		Instructions: s.Instructions,
	}

	if err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateBot(ctx, b) }); err != nil {
		return port.Bot{}, fmt.Errorf("create bot: %w", err)
	}

	return b, nil
}

// checkSettings validates s and checks that the deployment offers its model
// and the blob store holds its avatar. It reads the blob store, so it runs
// before any transaction.
func (a *agent) checkSettings(ctx context.Context, s port.BotSettings) error {
	if err := s.Validate(); err != nil {
		return err
	}

	if a.model == nil || len(a.model.Offered()) == 0 {
		return &port.InvalidError{Field: "model", Reason: "must be a model the deployment offers, and it offers none: " +
			"the server's operator must give a model provider an API key and list its models in the server's config"}
	}

	if !a.offered(s.Model) {
		return &port.InvalidError{Field: "model", Reason: "must be a model the deployment offers"}
	}

	if s.Avatar == "" {
		return nil
	}

	_, err := a.repo.Blob(ctx, s.Avatar)
	if errors.Is(err, port.ErrNotFound) {
		return &port.InvalidError{Field: "avatar", Reason: "must name an uploaded image"}
	}

	return err
}

func (a *agent) ListBots(ctx context.Context, p port.Principal) ([]port.Bot, error) {
	var bots []port.Bot

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		bots, err = tx.Bots(ctx, p.Account.ID)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list bots: %w", err)
	}

	return bots, nil
}

func (a *agent) UpdateBot(ctx context.Context, p port.Principal, id port.BotID, s port.BotSettings) (port.Bot, error) {
	if err := a.checkSettings(ctx, s); err != nil {
		return port.Bot{}, fmt.Errorf("update bot: %w", err)
	}

	var b port.Bot

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		b, err = ownedBot(ctx, tx, p, id)
		if err != nil {
			return err
		}

		if b.Status == port.BotArchived {
			return errArchived
		}

		b.Name, b.Avatar, b.Model, b.Instructions = s.Name, s.Avatar, s.Model, s.Instructions

		return tx.UpdateBot(ctx, b)
	})
	if err != nil {
		return port.Bot{}, fmt.Errorf("update bot: %w", err)
	}

	return b, nil
}

// ArchiveBot archives the bot first, so no message starts a task after
// the stop, then stops the task it has.
func (a *agent) ArchiveBot(ctx context.Context, p port.Principal, id port.BotID) (port.Bot, error) {
	var (
		b    port.Bot
		open port.TaskID
	)

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		b, err = ownedBot(ctx, tx, p, id)
		if err != nil || b.Status == port.BotArchived {
			return err
		}

		b.Status = port.BotArchived
		if err := tx.UpdateBot(ctx, b); err != nil {
			return err
		}

		task, err := tx.OpenTask(ctx, id)

		switch {
		case errors.Is(err, port.ErrNotFound):
			return nil
		case err != nil:
			return err
		default:
			open = task.ID

			return nil
		}
	})
	if err != nil {
		return port.Bot{}, fmt.Errorf("archive bot: %w", err)
	}

	if open != "" {
		if err := a.stop(ctx, id, open, sessionStream(p.SessionID)); err != nil {
			return port.Bot{}, fmt.Errorf("archive bot: %w", err)
		}
	}

	return b, nil
}

func (a *agent) ListModels(context.Context, port.Principal) ([]port.ModelOffer, error) {
	if a.model == nil {
		return []port.ModelOffer{}, nil
	}

	models := a.model.Offered()
	offers := make([]port.ModelOffer, 0, len(models))

	for _, m := range models {
		caps, err := a.model.Capabilities(m)
		if err != nil {
			return nil, fmt.Errorf("list models: %w", err)
		}

		offers = append(offers, port.ModelOffer{
			Model:      m,
			ImageInput: caps.ImageInput,
			Computer:   caps.ImageInput && caps.Computer != "",
			Search:     caps.Search,
		})
	}

	return offers, nil
}

// Image returns the image ref names when one of p's bots names it. Only a
// bot's avatar names an image yet.
func (a *agent) Image(ctx context.Context, p port.Principal, ref port.BlobRef) ([]byte, error) {
	bots, err := a.ListBots(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}

	if ref == "" || !slices.ContainsFunc(bots, func(b port.Bot) bool { return b.Avatar == ref }) {
		return nil, fmt.Errorf("image %s: %w", ref, port.ErrNotFound)
	}

	data, err := a.repo.Blob(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("image %s: %w", ref, err)
	}

	return data, nil
}
