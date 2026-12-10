package dal

import (
	"context"
	"encoding/json"
	"fmt"

	"gosuda.org/dalbang/internal/port"
)

const skillColumns = `id, owner, name, description, instructions, files, team, created_at, updated_at`

// checkSkill refuses a skill whose name breaks SkillName.Validate or whose
// file paths break CheckSkillPath, as a storage failure.
func checkSkill(s port.Skill) (string, error) {
	if s.Name.Validate() != nil {
		return "", fmt.Errorf("skill %s has an invalid name", s.ID)
	}

	for _, f := range s.Files {
		if port.CheckSkillPath(f.Path) != nil {
			return "", fmt.Errorf("skill %s has a file at an invalid path", s.ID)
		}
	}

	files := s.Files
	if files == nil {
		files = []port.SkillFile{}
	}

	b, err := json.Marshal(files)

	return string(b), err
}

// publishable fails with ErrConflict when s is published to a team its
// owner is not in.
func (t *tx) publishable(ctx context.Context, s port.Skill) error {
	if s.Team == "" {
		return nil
	}

	in, err := t.inTeam(ctx, s.Team, s.Owner)

	switch {
	case err != nil:
		return err
	case !in:
		return fmt.Errorf("skill %s: its owner is not in team %s: %w", s.ID, s.Team, port.ErrConflict)
	default:
		return nil
	}
}

func (t *tx) CreateSkill(ctx context.Context, s port.Skill) error {
	files, err := checkSkill(s)
	if err != nil {
		return fmt.Errorf("create skill: %w", err)
	}

	if err := t.publishable(ctx, s); err != nil {
		return fmt.Errorf("create skill: %w", err)
	}

	if _, err := t.exec(ctx, `INSERT INTO skills (`+skillColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(s.ID), string(s.Owner), string(s.Name), s.Description, s.Instructions, files, string(s.Team),
		timeText(s.CreatedAt), timeText(s.UpdatedAt)); err != nil {
		return fmt.Errorf("create skill %s: %w", s.ID, err)
	}

	return nil
}

func scanSkill(row scanner) (port.Skill, error) {
	var (
		s     port.Skill
		files string
	)

	if err := row.Scan(&s.ID, &s.Owner, &s.Name, &s.Description, &s.Instructions, &files, &s.Team,
		timeColumn(&s.CreatedAt), timeColumn(&s.UpdatedAt)); err != nil {
		return port.Skill{}, err
	}

	return s, json.Unmarshal([]byte(files), &s.Files)
}

func (t *tx) Skill(ctx context.Context, id port.SkillID) (port.Skill, error) {
	s, err := scanSkill(t.sql.QueryRowContext(ctx, `SELECT `+skillColumns+` FROM skills WHERE id = ?`, string(id)))
	if err != nil {
		return port.Skill{}, fmt.Errorf("skill %s: %w", id, classify(err))
	}

	return s, nil
}

// Skills orders by name in SQL, for the reason VaultItems does.
func (t *tx) Skills(ctx context.Context, owner port.AccountID) ([]port.Skill, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+skillColumns+` FROM skills WHERE owner = ? ORDER BY name`, string(owner))
	skills, err := scanAll(rows, err, scanSkill)
	if err != nil {
		return nil, fmt.Errorf("skills of %s: %w", owner, err)
	}

	return skills, nil
}

func (t *tx) UpdateSkill(ctx context.Context, s port.Skill) error {
	files, err := checkSkill(s)
	if err != nil {
		return fmt.Errorf("update skill: %w", err)
	}

	stored, err := t.Skill(ctx, s.ID)
	if err != nil {
		return fmt.Errorf("update skill: %w", err)
	}

	s.Owner = stored.Owner
	if err := t.publishable(ctx, s); err != nil {
		return fmt.Errorf("update skill: %w", err)
	}

	n, err := t.exec(ctx, `
		UPDATE skills SET name = ?, description = ?, instructions = ?, files = ?, team = ?, updated_at = ? WHERE id = ?`,
		string(s.Name), s.Description, s.Instructions, files, string(s.Team), timeText(s.UpdatedAt), string(s.ID))

	switch {
	case err != nil:
		return fmt.Errorf("update skill %s: %w", s.ID, err)
	case n == 0:
		return fmt.Errorf("update skill %s: %w", s.ID, port.ErrNotFound)
	default:
		return nil
	}
}

func (t *tx) DeleteSkill(ctx context.Context, id port.SkillID) error {
	return t.deleteRow(ctx, `DELETE FROM skills WHERE id = ?`, "skill", string(id))
}

func (t *tx) TeamSkills(ctx context.Context, team port.TeamID) ([]port.Skill, error) {
	rows, err := t.sql.QueryContext(ctx, `SELECT `+skillColumns+` FROM skills WHERE team = ? ORDER BY owner, name`, string(team))
	skills, err := scanAll(rows, err, scanSkill)
	if err != nil {
		return nil, fmt.Errorf("skills of team %s: %w", team, err)
	}

	return skills, nil
}
