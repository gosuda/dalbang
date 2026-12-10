package dal

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

func policyText(p port.TeamPolicy) (string, error) {
	if p.Validate() != nil {
		return "", errors.New("the team policy is invalid")
	}

	if p.Network.Rules == nil {
		p.Network.Rules = []port.NetworkRule{}
	}

	b, err := json.Marshal(p)

	return string(b), err
}

func (t *tx) CreateTeam(ctx context.Context, team port.Team, owner port.AccountID) error {
	policy, err := policyText(team.Policy)
	if err != nil {
		return fmt.Errorf("create team %s: %w", team.ID, err)
	}

	if _, err := t.exec(ctx, `INSERT INTO teams (id, name, policy, created_at) VALUES (?, ?, ?, ?)`,
		string(team.ID), team.Name, policy, timeText(team.CreatedAt)); err != nil {
		return fmt.Errorf("create team %s: %w", team.ID, err)
	}

	m := port.Membership{Team: team.ID, Account: owner, Role: port.TeamOwner, Since: team.CreatedAt}
	if err := t.AddMember(ctx, m); err != nil {
		return fmt.Errorf("create team %s: %w", team.ID, err)
	}

	return nil
}

const teamColumns = `id, name, policy, created_at`

func scanTeam(row scanner) (port.Team, error) {
	var (
		team   port.Team
		policy string
	)

	if err := row.Scan(&team.ID, &team.Name, &policy, timeColumn(&team.CreatedAt)); err != nil {
		return port.Team{}, err
	}

	return team, json.Unmarshal([]byte(policy), &team.Policy)
}

func (t *tx) Team(ctx context.Context, id port.TeamID) (port.Team, error) {
	team, err := scanTeam(t.sql.QueryRowContext(ctx, `SELECT `+teamColumns+` FROM teams WHERE id = ?`, string(id)))
	if err != nil {
		return port.Team{}, fmt.Errorf("team %s: %w", id, classify(err))
	}

	return team, nil
}

// Teams sorts in Go, for the reason Bots does.
func (t *tx) Teams(ctx context.Context) ([]port.Team, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+teamColumns+` FROM teams`)
	teams, err := scanAll(rows, err, scanTeam)
	if err != nil {
		return nil, fmt.Errorf("teams: %w", err)
	}

	slices.SortFunc(teams, func(a, b port.Team) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return teams, nil
}

func (t *tx) UpdateTeam(ctx context.Context, team port.Team) error {
	policy, err := policyText(team.Policy)
	if err != nil {
		return fmt.Errorf("update team %s: %w", team.ID, err)
	}

	n, err := t.exec(ctx, `UPDATE teams SET name = ?, policy = ? WHERE id = ?`, team.Name, policy, string(team.ID))

	switch {
	case err != nil:
		return fmt.Errorf("update team %s: %w", team.ID, err)
	case n == 0:
		return fmt.Errorf("update team %s: %w", team.ID, port.ErrNotFound)
	default:
		return nil
	}
}

const membershipColumns = `team, account, role, since`

func scanMembership(row scanner) (port.Membership, error) {
	var m port.Membership
	err := row.Scan(&m.Team, &m.Account, &m.Role, timeColumn(&m.Since))

	return m, err
}

func (t *tx) Membership(ctx context.Context, account port.AccountID) (port.Membership, error) {
	m, err := scanMembership(t.sql.QueryRowContext(ctx,
		`SELECT `+membershipColumns+` FROM team_members WHERE account = ?`, string(account)))
	if err != nil {
		return port.Membership{}, fmt.Errorf("membership of %s: %w", account, classify(err))
	}

	return m, nil
}

// Members sorts in Go, for the reason Bots does.
func (t *tx) Members(ctx context.Context, team port.TeamID) ([]port.Membership, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+membershipColumns+` FROM team_members WHERE team = ?`, string(team))
	members, err := scanAll(rows, err, scanMembership)
	if err != nil {
		return nil, fmt.Errorf("members of %s: %w", team, err)
	}

	slices.SortFunc(members, func(a, b port.Membership) int {
		return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.Account, b.Account))
	})

	return members, nil
}

func (t *tx) AddMember(ctx context.Context, m port.Membership) error {
	if m.Role.Validate() != nil {
		return fmt.Errorf("add %s to team %s: the role is invalid", m.Account, m.Team)
	}

	if _, err := t.exec(ctx, `INSERT INTO team_members (`+membershipColumns+`) VALUES (?, ?, ?, ?)`,
		string(m.Team), string(m.Account), string(m.Role), timeText(m.Since)); err != nil {
		return fmt.Errorf("add %s to team %s: %w", m.Account, m.Team, err)
	}

	return nil
}

// member returns account's role in team, or ErrNotFound when account is not
// in team.
func (t *tx) member(ctx context.Context, team port.TeamID, account port.AccountID) (port.TeamRole, error) {
	var role port.TeamRole

	err := t.sql.QueryRowContext(ctx, `SELECT role FROM team_members WHERE team = ? AND account = ?`,
		string(team), string(account)).Scan(&role)
	if err != nil {
		return "", classify(err)
	}

	return role, nil
}

// lastOwner reports whether account is team's only owner.
func (t *tx) lastOwner(ctx context.Context, team port.TeamID, role port.TeamRole) (bool, error) {
	if role != port.TeamOwner {
		return false, nil
	}

	var owners int
	if err := t.sql.QueryRowContext(ctx, `SELECT count(*) FROM team_members WHERE team = ? AND role = 'owner'`,
		string(team)).Scan(&owners); err != nil {
		return false, classify(err)
	}

	return owners == 1, nil
}

func (t *tx) SetMemberRole(ctx context.Context, team port.TeamID, account port.AccountID, role port.TeamRole) error {
	if role.Validate() != nil {
		return fmt.Errorf("set the role of %s in team %s: the role is invalid", account, team)
	}

	from, err := t.member(ctx, team, account)
	if err != nil {
		return fmt.Errorf("set the role of %s in team %s: %w", account, team, err)
	}

	last, err := t.lastOwner(ctx, team, from)

	switch {
	case err != nil:
		return fmt.Errorf("set the role of %s in team %s: %w", account, team, err)
	case last && role != port.TeamOwner:
		return fmt.Errorf("set the role of %s in team %s: the team's last owner: %w", account, team, port.ErrConflict)
	}

	if _, err := t.exec(ctx, `UPDATE team_members SET role = ? WHERE account = ?`, string(role), string(account)); err != nil {
		return fmt.Errorf("set the role of %s in team %s: %w", account, team, err)
	}

	return nil
}

func (t *tx) RemoveMember(ctx context.Context, team port.TeamID, account port.AccountID) error {
	role, err := t.member(ctx, team, account)
	if err != nil {
		return fmt.Errorf("remove %s from team %s: %w", account, team, err)
	}

	last, err := t.lastOwner(ctx, team, role)
	if err != nil {
		return fmt.Errorf("remove %s from team %s: %w", account, team, err)
	}

	var shares bool
	if err := t.sql.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM bots WHERE owner = ?1 AND team = ?2)
			OR EXISTS (SELECT 1 FROM skills WHERE owner = ?1 AND team = ?2)`, string(account), string(team)).Scan(&shares); err != nil {
		return fmt.Errorf("remove %s from team %s: %w", account, team, classify(err))
	}

	switch {
	case last:
		return fmt.Errorf("remove %s from team %s: the team's last owner: %w", account, team, port.ErrConflict)
	case shares:
		return fmt.Errorf("remove %s from team %s: it shares a bot or a skill: %w", account, team, port.ErrConflict)
	}

	if _, err := t.exec(ctx, `DELETE FROM team_members WHERE account = ?`, string(account)); err != nil {
		return fmt.Errorf("remove %s from team %s: %w", account, team, err)
	}

	return nil
}

// inTeam reports whether account is in team, for the writes that need it.
func (t *tx) inTeam(ctx context.Context, team port.TeamID, account port.AccountID) (bool, error) {
	_, err := t.member(ctx, team, account)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	default:
		return true, nil
	}
}

func (t *tx) ExportCursor(ctx context.Context) (int64, error) {
	var seq int64

	err := t.sql.QueryRowContext(ctx, `SELECT seq FROM export_cursor WHERE id = 1`).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("export cursor: %w", classify(err))
	}

	return seq, nil
}

func (t *tx) SetExportCursor(ctx context.Context, seq int64) error {
	current, err := t.ExportCursor(ctx)

	switch {
	case err != nil:
		return err
	case seq < current:
		return fmt.Errorf("move the export cursor back from %d to %d: %w", current, seq, port.ErrConflict)
	}

	if _, err := t.exec(ctx, `INSERT INTO export_cursor (id, seq) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET seq = excluded.seq`, seq); err != nil {
		return fmt.Errorf("move the export cursor to %d: %w", seq, err)
	}

	return nil
}
