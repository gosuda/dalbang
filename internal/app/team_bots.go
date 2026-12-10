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

var errChat = fmt.Errorf("a chat with a Team Bot takes the Team Bot's settings and is never shared: %w", port.ErrConflict)

// archived is a bot a transaction archived, and the task it left running,
// if any, which its caller stops once the transaction commits.
type archived struct {
	bot  port.BotID
	task port.TaskID
}

// archive archives b, so no message starts a task on it after the
// transaction commits, and returns what its caller has to stop.
func archive(ctx context.Context, tx port.RepoTx, b *port.Bot) ([]archived, error) {
	b.Status = port.BotArchived
	if err := tx.UpdateBot(ctx, *b); err != nil {
		return nil, err
	}

	task, err := tx.OpenTask(ctx, b.ID)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return []archived{{bot: b.ID}}, nil
	case err != nil:
		return nil, err
	default:
		return []archived{{bot: b.ID, task: task.ID}}, nil
	}
}

// stopAll ends what the archived bots still run, as actor: the listeners
// of their channels, and each task left open.
func (a *agent) stopAll(ctx context.Context, gone []archived, actor string) error {
	var errs []error

	for _, g := range gone {
		a.listen.stopBot(g.bot)

		if g.task != "" {
			errs = append(errs, a.stop(ctx, g.bot, g.task, actor))
		}
	}

	return errors.Join(errs...)
}

// unshare makes the Team Bot b private and archives every active chat with
// it, logging the change on its team's audit log.
func unshare(ctx context.Context, tx port.RepoTx, p port.Principal, b *port.Bot) ([]archived, error) {
	team := b.Team
	if err := tx.SetBotTeam(ctx, b.ID, ""); err != nil {
		return nil, err
	}

	b.Team = ""

	chats, err := tx.TeamBotChats(ctx, b.ID)
	if err != nil {
		return nil, err
	}

	var gone []archived

	for _, c := range chats {
		if c.Status == port.BotArchived {
			continue
		}

		stop, err := archive(ctx, tx, &c)
		if err != nil {
			return nil, err
		}

		gone = append(gone, stop...)
	}

	return gone, logTeam(ctx, tx, p, teamLog(team, port.BotSharingChanged{Bot: b.ID, Shared: false}))
}

// withdraw makes private what m's account shares with its team and archives
// its chats with the team's Team Bots, as its leaving needs: storage keeps
// no shared bot or skill whose owner is outside its team.
func withdraw(ctx context.Context, tx port.RepoTx, p port.Principal, m port.Membership) ([]archived, error) {
	gone, err := withdrawBots(ctx, tx, p, m)
	if err != nil {
		return nil, err
	}

	skills, err := tx.Skills(ctx, m.Account)
	if err != nil {
		return nil, err
	}

	for _, s := range skills {
		if s.Team != m.Team {
			continue
		}

		s.Team = ""
		if err := tx.UpdateSkill(ctx, s); err != nil {
			return nil, err
		}
	}

	return gone, nil
}

// withdrawBots unshares m's account's Team Bots and archives its chats.
func withdrawBots(ctx context.Context, tx port.RepoTx, p port.Principal, m port.Membership) ([]archived, error) {
	bots, err := tx.Bots(ctx, m.Account)
	if err != nil {
		return nil, err
	}

	var gone []archived

	for _, b := range bots {
		var stop []archived

		switch {
		case b.Team == m.Team:
			stop, err = unshare(ctx, tx, p, &b)
		case b.TeamBot != "" && b.Status == port.BotActive:
			stop, err = archive(ctx, tx, &b)
		}

		if err != nil {
			return nil, err
		}

		gone = append(gone, stop...)
	}

	return gone, nil
}

// shareWith shares b with the team b.Team names.
func shareWith(ctx context.Context, tx port.RepoTx, p port.Principal, b port.Bot) error {
	if err := tx.SetBotTeam(ctx, b.ID, b.Team); err != nil {
		return err
	}

	return logTeam(ctx, tx, p, teamLog(b.Team, port.BotSharingChanged{Bot: b.ID, Shared: true}))
}

// shareable refuses to share or unshare a chat or an archived bot.
func shareable(b port.Bot) error {
	switch {
	case b.TeamBot != "":
		return errChat
	case b.Status == port.BotArchived:
		return errArchived
	default:
		return nil
	}
}

// ShareBot resolves p's team before the bot, so an account in no team
// learns nothing of which bots exist.
func (a *agent) ShareBot(ctx context.Context, p port.Principal, id port.BotID, share bool) (port.Bot, error) {
	var (
		b    port.Bot
		gone []archived
	)

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		m, err := myTeam(ctx, tx, p, port.ShareBot)
		if err != nil {
			return err
		}

		if b, err = ownedBot(ctx, tx, p, id); err != nil {
			return err
		}

		if err := shareable(b); err != nil {
			return err
		}

		switch {
		case share && b.Team == "":
			b.Team = m.Team

			return shareWith(ctx, tx, p, b)
		case !share && b.Team != "":
			gone, err = unshare(ctx, tx, p, &b)

			return err
		default:
			return nil
		}
	})
	if err != nil {
		return port.Bot{}, fmt.Errorf("share bot: %w", err)
	}

	if err := a.stopAll(ctx, gone, accountStream(p.Account.ID)); err != nil {
		return port.Bot{}, fmt.Errorf("share bot: %w", err)
	}

	return b, nil
}

func (a *agent) ListTeamBots(ctx context.Context, p port.Principal) ([]port.Bot, error) {
	var bots []port.Bot

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		m, err := myTeam(ctx, tx, p, port.ViewTeam)
		if err != nil {
			return err
		}

		bots, err = tx.TeamBots(ctx, m.Team)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list team bots: %w", err)
	}

	return bots, nil
}

// OpenTeamBotChat answers a bot that is not a Team Bot of p's team, a chat
// included, as an unknown one.
func (a *agent) OpenTeamBotChat(ctx context.Context, p port.Principal, teamBot port.BotID) (port.Bot, bool, error) {
	var (
		chat    port.Bot
		created bool
	)

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		m, err := myTeam(ctx, tx, p, port.UseTeamBot)
		if err != nil {
			return err
		}

		tb, err := tx.Bot(ctx, teamBot)

		switch {
		case err != nil:
			return err
		case tb.Team != m.Team:
			return fmt.Errorf("team bot %s: %w", teamBot, port.ErrNotFound)
		case tb.Owner == p.Account.ID:
			chat = tb

			return nil
		}

		chat, created, err = chatWith(ctx, tx, p.Account.ID, tb)

		return err
	})
	if err != nil {
		return port.Bot{}, false, fmt.Errorf("open team bot chat: %w", err)
	}

	return chat, created, nil
}

// chatWith returns owner's chat with the Team Bot tb, active and with tb's
// settings: the one it has, archived or not, or a new one.
func chatWith(ctx context.Context, tx port.RepoTx, owner port.AccountID, tb port.Bot) (port.Bot, bool, error) {
	chats, err := tx.TeamBotChats(ctx, tb.ID)
	if err != nil {
		return port.Bot{}, false, err
	}

	if i := slices.IndexFunc(chats, func(c port.Bot) bool { return c.Owner == owner }); i >= 0 {
		chat := chats[i]
		if chat.Status == port.BotActive {
			return chat, false, nil
		}

		chat.Status = port.BotActive

		return chat, false, follow(ctx, tx, &chat, tb)
	}

	chat := port.Bot{ID: port.BotID(rand.Text()), Owner: owner, Status: port.BotActive, CreatedAt: time.Now(), TeamBot: tb.ID}
	takeSettings(&chat, tb)

	if err := tx.CreateBot(ctx, chat); err != nil {
		return port.Bot{}, false, err
	}

	return chat, true, keepAvatar(ctx, tx, chat)
}

// follow gives the stored chat tb's settings.
func follow(ctx context.Context, tx port.RepoTx, chat *port.Bot, tb port.Bot) error {
	takeSettings(chat, tb)

	if err := tx.UpdateBot(ctx, *chat); err != nil {
		return err
	}

	return keepAvatar(ctx, tx, *chat)
}

func takeSettings(chat *port.Bot, tb port.Bot) {
	chat.Name, chat.Avatar, chat.Model, chat.Instructions = tb.Name, tb.Avatar, tb.Model, tb.Instructions
}

// keepAvatar makes the chat's avatar, the Team Bot's, an image of the
// chat's owner, whose client fetches it as any avatar of its bots.
func keepAvatar(ctx context.Context, tx port.RepoTx, chat port.Bot) error {
	if chat.Avatar == "" {
		return nil
	}

	return tx.KeepImage(ctx, chat.Owner, chat.Avatar)
}

// followAll gives every active chat with the Team Bot tb its settings.
func followAll(ctx context.Context, tx port.RepoTx, tb port.Bot) error {
	chats, err := tx.TeamBotChats(ctx, tb.ID)
	if err != nil {
		return err
	}

	for _, c := range chats {
		if c.Status != port.BotActive {
			continue
		}

		if err := follow(ctx, tx, &c, tb); err != nil {
			return err
		}
	}

	return nil
}
