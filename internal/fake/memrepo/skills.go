package memrepo

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"gosuda.org/dalbang/internal/port"
)

// checkSkill refuses what dal's checkSkill refuses.
func checkSkill(s port.Skill) error {
	if s.Name.Validate() != nil || slices.ContainsFunc(s.Files, func(f port.SkillFile) bool { return port.CheckSkillPath(f.Path) != nil }) {
		return fmt.Errorf("memrepo: skill %s has an invalid name or file path", s.ID)
	}

	return nil
}

// skillNameTaken reports whether another skill of s's owner has its name.
func (d *data) skillNameTaken(s port.Skill) bool {
	for _, other := range d.skills {
		if other.ID != s.ID && other.Owner == s.Owner && other.Name == s.Name {
			return true
		}
	}

	return false
}

func ownSkill(s port.Skill) port.Skill {
	s.Files = slices.Clone(s.Files)

	return s
}

func (t *tx) CreateSkill(_ context.Context, s port.Skill) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case checkSkill(s) != nil:
		return checkSkill(s)
	case hasKey(d.skills, s.ID), d.skillNameTaken(s), s.Team != "" && !d.inTeam(s.Team, s.Owner):
		return port.ErrConflict
	case !hasKey(d.accounts, s.Owner):
		return fmt.Errorf("memrepo: skill %s names account %s, which is not stored", s.ID, s.Owner)
	default:
		d.skills[s.ID] = ownSkill(s)

		return nil
	}
}

func (t *tx) Skill(_ context.Context, id port.SkillID) (port.Skill, error) {
	s, err := lookup(t, func(d *data) (port.Skill, bool) {
		s, ok := d.skills[id]

		return s, ok
	})

	return ownSkill(s), err
}

func (t *tx) Skills(_ context.Context, owner port.AccountID) ([]port.Skill, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var skills []port.Skill
	for _, s := range d.skills {
		if s.Owner == owner {
			skills = append(skills, ownSkill(s))
		}
	}

	slices.SortFunc(skills, func(a, b port.Skill) int { return cmp.Compare(a.Name, b.Name) })

	return skills, nil
}

func (t *tx) UpdateSkill(_ context.Context, s port.Skill) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.skills[s.ID]
	if !ok {
		return port.ErrNotFound
	}

	s.Owner, s.CreatedAt = stored.Owner, stored.CreatedAt

	switch {
	case checkSkill(s) != nil:
		return checkSkill(s)
	case d.skillNameTaken(s), s.Team != "" && !d.inTeam(s.Team, s.Owner):
		return port.ErrConflict
	default:
		d.skills[s.ID] = ownSkill(s)

		return nil
	}
}

func (t *tx) DeleteSkill(_ context.Context, id port.SkillID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.skills, id):
		return port.ErrNotFound
	default:
		delete(d.skills, id)

		return nil
	}
}

func (t *tx) TeamSkills(_ context.Context, team port.TeamID) ([]port.Skill, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var skills []port.Skill
	for _, s := range d.skills {
		if s.Team == team {
			skills = append(skills, ownSkill(s))
		}
	}

	slices.SortFunc(skills, func(a, b port.Skill) int { return cmp.Or(cmp.Compare(a.Owner, b.Owner), cmp.Compare(a.Name, b.Name)) })

	return skills, nil
}
