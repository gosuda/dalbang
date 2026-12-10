package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var (
	_ port.Teams       = (*App)(nil)
	_ port.TeamMembers = (*App)(nil)
	_ port.TeamBots    = (*App)(nil)
)

// maxAuditPage bounds one read of a team's audit log, as docs/api.md says.
const maxAuditPage = 200

// membershipOf returns account's membership, and false for an account in no
// team.
func membershipOf(ctx context.Context, tx port.RepoTx, account port.AccountID) (port.Membership, bool, error) {
	m, err := tx.Membership(ctx, account)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return port.Membership{}, false, nil
	case err != nil:
		return port.Membership{}, false, err
	default:
		return m, true, nil
	}
}

// teamAct is an action in a team, as port.AuthorizeTeam decides it.
type teamAct struct {
	team   port.TeamID
	action port.TeamAction
}

// authorizeTeam returns p's membership once port.AuthorizeTeam lets it do
// act. Every team use case calls it, or myTeam, before it reads anything of
// a team, so another team's data fails as an unknown one does.
func authorizeTeam(ctx context.Context, tx port.RepoTx, p port.Principal, act teamAct) (port.Membership, error) {
	m, ok, err := membershipOf(ctx, tx, p.Account.ID)
	if err != nil {
		return port.Membership{}, err
	}

	var in *port.Membership
	if ok {
		in = &m
	}

	if err := port.AuthorizeTeam(in, act.team, act.action); err != nil {
		return port.Membership{}, err
	}

	return m, nil
}

// myTeam is authorizeTeam on p's own team, for the use cases that name none.
func myTeam(ctx context.Context, tx port.RepoTx, p port.Principal, action port.TeamAction) (port.Membership, error) {
	m, ok, err := membershipOf(ctx, tx, p.Account.ID)

	switch {
	case err != nil:
		return port.Membership{}, err
	case !ok:
		return port.Membership{}, port.ErrNoTeam
	default:
		return authorizeTeam(ctx, tx, p, teamAct{m.Team, action})
	}
}

// logTeam logs what p's account did on team's audit log.
func logTeam(ctx context.Context, tx port.RepoTx, p port.Principal, f teamFact) error {
	facts := make([]fact, len(f.payloads))
	for i, payload := range f.payloads {
		facts[i] = fact{port.TeamStream(f.team), payload}
	}

	return appendEvents(ctx, tx, accountStream(p.Account.ID), facts...)
}

// teamFact is what happened in a team, for its audit log.
type teamFact struct {
	team     port.TeamID
	payloads []port.EventPayload
}

func teamLog(team port.TeamID, payloads ...port.EventPayload) teamFact {
	return teamFact{team: team, payloads: payloads}
}

// inTeam reports whether account is in a team.
func (a *agent) inTeam(ctx context.Context, account port.AccountID) (bool, error) {
	var ok bool

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		_, ok, err = membershipOf(ctx, tx, account)

		return err
	})

	return ok, err
}

// CreateTeam checks the caller's role before the input, so a member learns
// nothing of which accounts exist.
func (a *agent) CreateTeam(ctx context.Context, p port.Principal, in port.TeamInput) (port.Team, error) {
	if err := p.InstanceAdmin(); err != nil {
		return port.Team{}, fmt.Errorf("create team: %w", err)
	}

	if err := in.Validate(); err != nil {
		return port.Team{}, fmt.Errorf("create team: %w", err)
	}

	t := port.Team{ID: port.TeamID(rand.Text()), Name: in.Name, Policy: port.DefaultTeamPolicy, CreatedAt: time.Now()}

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := tx.Account(ctx, in.Owner); err != nil {
			return err
		}

		if err := tx.CreateTeam(ctx, t, in.Owner); err != nil {
			return err
		}

		return logTeam(ctx, tx, p, teamLog(t.ID,
			port.TeamCreated{Team: t.ID, Name: t.Name, Owner: in.Owner},
			port.TeamMemberAdded{Account: in.Owner, Role: port.TeamOwner}))
	})
	if err != nil {
		return port.Team{}, fmt.Errorf("create team: %w", err)
	}

	return t, nil
}

// ListTeams checks the caller's role before it reads anything, so no one but
// the instance admin learns even that a team exists.
func (a *agent) ListTeams(ctx context.Context, p port.Principal) ([]port.TeamSummary, error) {
	if err := p.InstanceAdmin(); err != nil {
		return nil, fmt.Errorf("list teams: %w", err)
	}

	var summaries []port.TeamSummary

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		teams, err := tx.Teams(ctx)
		if err != nil {
			return err
		}

		summaries = make([]port.TeamSummary, len(teams))

		// shortcut: one point read of the provider per team. An instance
		// holds a handful of teams and only its admin lists them, so a
		// bulk read would widen the repo port for nothing.
		for i, t := range teams {
			summaries[i] = port.TeamSummary{ID: t.ID, Name: t.Name}

			switch _, err := tx.SSOProvider(ctx, t.ID); {
			case err == nil:
				summaries[i].HasSSOProvider = true
			case !errors.Is(err, port.ErrNotFound):
				return err
			}
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list teams: %w", err)
	}

	return summaries, nil
}

func (a *agent) MyTeam(ctx context.Context, p port.Principal) (port.Team, port.Membership, error) {
	var (
		t port.Team
		m port.Membership
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error
		if m, err = myTeam(ctx, tx, p, port.ViewTeam); err != nil {
			return err
		}

		t, err = tx.Team(ctx, m.Team)

		return err
	})
	if err != nil {
		return port.Team{}, port.Membership{}, fmt.Errorf("my team: %w", err)
	}

	return t, m, nil
}

// SetTeamPolicy authorizes before it validates, so only an owner learns
// what the team's policy accepts.
func (a *agent) SetTeamPolicy(ctx context.Context, p port.Principal, in port.Team) (port.Team, error) {
	var t port.Team

	err := a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := authorizeTeam(ctx, tx, p, teamAct{in.ID, port.SetPolicy}); err != nil {
			return err
		}

		var err error
		if t, err = tx.Team(ctx, in.ID); err != nil {
			return err
		}

		t.Name, t.Policy = in.Name, in.Policy
		if t.Policy.Network.Rules == nil {
			t.Policy.Network.Rules = []port.NetworkRule{}
		}

		if err := t.Validate(); err != nil {
			return err
		}

		if err := tx.UpdateTeam(ctx, t); err != nil {
			return err
		}

		return logTeam(ctx, tx, p, teamLog(t.ID, port.TeamPolicyChanged{Name: t.Name, Policy: t.Policy}))
	})
	if err != nil {
		return port.Team{}, fmt.Errorf("set team policy: %w", err)
	}

	return t, nil
}

func (a *agent) TeamAudit(ctx context.Context, p port.Principal, q port.AuditQuery) ([]port.Event, error) {
	var events []port.Event

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := authorizeTeam(ctx, tx, p, teamAct{q.Team, port.ViewAudit}); err != nil {
			return err
		}

		switch {
		case q.Limit < 1 || q.Limit > maxAuditPage:
			return &port.InvalidError{Field: "limit", Reason: fmt.Sprintf("must be 1 to %d", maxAuditPage)}
		case q.After < 0:
			return &port.InvalidError{Field: "after", Reason: "must not be negative"}
		}

		var err error

		events, err = tx.StreamEvents(ctx, port.TeamStream(q.Team), q.After, q.Limit)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("team audit: %w", err)
	}

	return events, nil
}
