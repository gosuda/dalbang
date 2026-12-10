package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func (a *agent) ListMembers(ctx context.Context, p port.Principal, team port.TeamID) ([]port.Member, error) {
	var members []port.Member

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := authorizeTeam(ctx, tx, p, teamAct{team, port.ViewTeam}); err != nil {
			return err
		}

		ms, err := tx.Members(ctx, team)
		if err != nil {
			return err
		}

		members = make([]port.Member, len(ms))
		for i, m := range ms {
			if members[i], err = memberOf(ctx, tx, m); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}

	return members, nil
}

// memberOf is m with its account, as a member list shows it.
func memberOf(ctx context.Context, tx port.RepoTx, m port.Membership) (port.Member, error) {
	acc, err := tx.Account(ctx, m.Account)
	if err != nil {
		return port.Member{}, err
	}

	return port.Member{Membership: m, Email: acc.Email, Name: acc.Name}, nil
}

// teamMember returns account's membership in team, and fails with
// ErrNotFound when account is in another team or none.
func teamMember(ctx context.Context, tx port.RepoTx, team port.TeamID, account port.AccountID) (port.Membership, error) {
	m, ok, err := membershipOf(ctx, tx, account)

	switch {
	case err != nil:
		return port.Membership{}, err
	case !ok || m.Team != team:
		return port.Membership{}, fmt.Errorf("member %s: %w", account, port.ErrNotFound)
	default:
		return m, nil
	}
}

func (a *agent) SetMemberRole(ctx context.Context, p port.Principal, to port.Membership) (port.Member, error) {
	var member port.Member

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		actor, err := authorizeTeam(ctx, tx, p, teamAct{to.Team, port.ManageMembers})
		if err != nil {
			return err
		}

		m, err := teamMember(ctx, tx, to.Team, to.Account)
		if err != nil {
			return err
		}

		if err := port.CheckMemberChange(actor.Role, m.Role, to.Role); err != nil {
			return err
		}

		if m.Role != to.Role {
			if err := tx.SetMemberRole(ctx, to.Team, to.Account, to.Role); err != nil {
				return err
			}

			changed := port.TeamMemberRoleChanged{Account: to.Account, From: m.Role, To: to.Role}
			if err := logTeam(ctx, tx, p, teamLog(to.Team, changed)); err != nil {
				return err
			}
		}

		m.Role = to.Role
		member, err = memberOf(ctx, tx, m)

		return err
	})
	if err != nil {
		return port.Member{}, fmt.Errorf("set member role: %w", err)
	}

	return member, nil
}

// RemoveMember withdraws what the member shares and archives the chats that
// lose their Team Bot or their owner's team in the transaction that removes
// it, so no state has a member gone and its sharing left. Storage refuses
// the last owner's removal, which rolls the withdrawal back with it.
func (a *agent) RemoveMember(ctx context.Context, p port.Principal, team port.TeamID, account port.AccountID) error {
	var open []openTask

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		action := port.ManageMembers
		if account == p.Account.ID {
			action = port.LeaveTeam
		}

		actor, err := authorizeTeam(ctx, tx, p, teamAct{team, action})
		if err != nil {
			return err
		}

		m, err := teamMember(ctx, tx, team, account)
		if err != nil {
			return err
		}

		if account != p.Account.ID {
			if err := port.CheckMemberChange(actor.Role, m.Role, ""); err != nil {
				return err
			}
		}

		if open, err = withdraw(ctx, tx, p, m); err != nil {
			return err
		}

		if err := tx.RemoveMember(ctx, team, account); err != nil {
			return err
		}

		return logTeam(ctx, tx, p, teamLog(team, port.TeamMemberRemoved{Account: account, Role: m.Role}))
	})
	if err != nil {
		return fmt.Errorf("remove member: %w", err)
	}

	if err := a.stopAll(ctx, open, accountStream(p.Account.ID)); err != nil {
		return fmt.Errorf("remove member: %w", err)
	}

	return nil
}

// JoinTeam checks the invite as AcceptInvite does, against p's own email.
func (a *agent) JoinTeam(ctx context.Context, p port.Principal, code string) (port.Membership, error) {
	if code == "" {
		return port.Membership{}, fmt.Errorf("join team: %w", &port.InvalidError{Field: "code", Reason: "must not be empty"})
	}

	var m port.Membership

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		inv, err := admittingInvite(ctx, tx, hashToken(code), p.Account.Email)

		switch {
		case err != nil:
			return err
		case inv.Team == "":
			return fmt.Errorf("the invite places into no team: %w", port.ErrNotFound)
		}

		if err := tx.AcceptInvite(ctx, inv.ID); err != nil {
			return err
		}

		accepted := fact{inviteStream(inv.ID), port.InviteAccepted{InviteID: inv.ID, AccountID: p.Account.ID}}
		if err := appendEvents(ctx, tx, accountStream(p.Account.ID), accepted); err != nil {
			return err
		}

		m, err = joinByInvite(ctx, tx, p.Account.ID, inv)

		return err
	})
	if err != nil {
		return port.Membership{}, fmt.Errorf("join team: %w", err)
	}

	return m, nil
}

// joinByInvite puts account in the team inv places into, once inv's creator
// may still add a member of its role there: an invite gives no more than
// its creator may give when it is used. An account in a team already fails
// with ErrConflict.
func joinByInvite(ctx context.Context, tx port.RepoTx, account port.AccountID, inv port.InviteRecord) (port.Membership, error) {
	team, err := teamInviteRight(ctx, tx, inv.CreatedBy, inv.TeamRole)

	switch {
	case errors.Is(err, port.ErrForbidden), err == nil && team != inv.Team:
		return port.Membership{}, fmt.Errorf("the invite's creator may no longer add a team %s: %w", inv.TeamRole, port.ErrConflict)
	case err != nil:
		return port.Membership{}, err
	}

	m := port.Membership{Team: inv.Team, Account: account, Role: inv.TeamRole, Since: time.Now()}
	if err := tx.AddMember(ctx, m); err != nil {
		return port.Membership{}, err
	}

	added := fact{port.TeamStream(inv.Team), port.TeamMemberAdded{Account: account, Role: inv.TeamRole, Invite: inv.ID}}

	return m, appendEvents(ctx, tx, accountStream(account), added)
}

// teamInviteRight returns the team creator may invite into with role, or
// ErrForbidden. An invitee joins as a new member moved to role, so a
// manager invites members only, as CheckMemberChange bounds its changes.
func teamInviteRight(ctx context.Context, tx port.RepoTx, creator port.AccountID, role port.TeamRole) (port.TeamID, error) {
	m, ok, err := membershipOf(ctx, tx, creator)

	switch {
	case err != nil:
		return "", err
	case !ok || !m.Role.Allows(port.InviteMembers):
		return "", fmt.Errorf("only a team's owner or manager invites into it: %w", port.ErrForbidden)
	}

	if err := port.CheckMemberChange(m.Role, port.TeamMember, role); err != nil {
		return "", err
	}

	return m.Team, nil
}
