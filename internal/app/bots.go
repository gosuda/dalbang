package app

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var errArchived = fmt.Errorf("the bot is archived: %w", port.ErrConflict)

// maxAvatarBytes bounds an avatar, which every fetch of it reads whole into
// memory: a generated image fits, a video or a raw capture does not.
const maxAvatarBytes = 4 << 20

func (a *agent) CreateBot(ctx context.Context, p port.Principal, s port.BotSettings) (port.Bot, error) {
	if err := a.checkSettings(ctx, p, s); err != nil {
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
// and that its avatar is an image of p's account.
func (a *agent) checkSettings(ctx context.Context, p port.Principal, s port.BotSettings) error {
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

	return a.checkAvatar(ctx, p, s.Avatar)
}

// checkAvatar checks that ref is an image of p's account small enough for
// an avatar.
func (a *agent) checkAvatar(ctx context.Context, p port.Principal, ref port.BlobRef) error {
	kept, err := a.keptImage(ctx, p, ref)
	if err != nil {
		return err
	}

	if !kept {
		// The same answer for an image of another account as for none, so a
		// ref tells nothing of what other accounts' computers showed.
		return &port.InvalidError{Field: "avatar", Reason: "must name an image your bots' tasks made"}
	}

	small, err := a.avatarSized(ctx, ref)
	if err != nil {
		return err
	}

	if !small {
		return &port.InvalidError{Field: "avatar", Reason: fmt.Sprintf("must name an image of at most %d bytes", maxAvatarBytes)}
	}

	return nil
}

// avatarSized reports whether the image ref is small enough for an avatar,
// without reading it.
func (a *agent) avatarSized(ctx context.Context, ref port.BlobRef) (bool, error) {
	size, err := a.repo.BlobSize(ctx, ref)
	if err != nil {
		return false, err
	}

	return size <= maxAvatarBytes, nil
}

// keptImage reports whether ref is an image of p's account: a blob has no
// owner, and equal bytes from two accounts share one ref.
func (a *agent) keptImage(ctx context.Context, p port.Principal, ref port.BlobRef) (bool, error) {
	var kept bool

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		kept, err = tx.HasImage(ctx, p.Account.ID, ref)

		return err
	})

	return kept, err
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
	if err := a.checkSettings(ctx, p, s); err != nil {
		return port.Bot{}, fmt.Errorf("update bot: %w", err)
	}

	var b port.Bot

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		b, err = ownedBot(ctx, tx, p, id)
		if err != nil {
			return err
		}

		switch {
		case b.Status == port.BotArchived:
			return errArchived
		case b.TeamBot != "":
			return errChat
		}

		b.Name, b.Avatar, b.Model, b.Instructions = s.Name, s.Avatar, s.Model, s.Instructions

		if err := tx.UpdateBot(ctx, b); err != nil {
			return err
		}

		if b.Team == "" {
			return nil
		}

		return followAll(ctx, tx, b)
	})
	if err != nil {
		return port.Bot{}, fmt.Errorf("update bot: %w", err)
	}

	return b, nil
}

// ArchiveBot archives the bot first, so no message starts a task after
// the stop, then stops the listeners of its channels and the task it has.
func (a *agent) ArchiveBot(ctx context.Context, p port.Principal, id port.BotID) (port.Bot, error) {
	var (
		b    port.Bot
		gone []archived
	)

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		b, err = ownedBot(ctx, tx, p, id)
		if err != nil || b.Status == port.BotArchived {
			return err
		}

		if b.Team != "" {
			if gone, err = unshare(ctx, tx, p, &b); err != nil {
				return err
			}
		}

		stop, err := archive(ctx, tx, &b)
		gone = append(gone, stop...)

		return err
	})
	if err != nil {
		return port.Bot{}, fmt.Errorf("archive bot: %w", err)
	}

	if err := a.stopAll(ctx, gone, sessionStream(p.SessionID)); err != nil {
		return port.Bot{}, fmt.Errorf("archive bot: %w", err)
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

// Image returns the image ref names when one of p's bots names it and it is
// an image of p's account. Only a bot's avatar names an image yet.
func (a *agent) Image(ctx context.Context, p port.Principal, ref port.BlobRef) ([]byte, error) {
	bots, err := a.ListBots(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}

	kept, err := a.keptImage(ctx, p, ref)
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}

	if ref == "" || !kept || !slices.ContainsFunc(bots, func(b port.Bot) bool { return b.Avatar == ref }) {
		return nil, fmt.Errorf("image %s: %w", ref, port.ErrNotFound)
	}

	small, err := a.avatarSized(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("image %s: %w", ref, err)
	}

	if !small {
		return nil, fmt.Errorf("image %s is larger than an avatar may be: %w", ref, port.ErrNotFound)
	}

	data, err := a.repo.Blob(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("image %s: %w", ref, err)
	}

	return data, nil
}
