package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var (
	_ port.Skills          = (*App)(nil)
	_ port.SkillPublishing = (*App)(nil)
)

func (a *agent) ListSkills(ctx context.Context, p port.Principal) ([]port.Skill, error) {
	skills, err := a.skillsOf(ctx, p.Account.ID)
	if err != nil {
		return nil, fmt.Errorf("list skills: %w", err)
	}

	return skills, nil
}

// skillsOf returns owner's skills by name.
func (a *agent) skillsOf(ctx context.Context, owner port.AccountID) ([]port.Skill, error) {
	var skills []port.Skill

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		skills, err = tx.Skills(ctx, owner)

		return err
	})

	return skills, err
}

func (a *agent) ReadSkill(ctx context.Context, p port.Principal, id port.SkillID) (port.Skill, []port.SkillFileInput, error) {
	var s port.Skill

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		s, err = ownedSkill(ctx, tx, p, id)

		return err
	})
	if err != nil {
		return port.Skill{}, nil, fmt.Errorf("read skill: %w", err)
	}

	files := make([]port.SkillFileInput, len(s.Files))
	for i, f := range s.Files {
		data, err := a.repo.Blob(ctx, f.Blob)
		if err != nil {
			return port.Skill{}, nil, fmt.Errorf("read skill %s file %s: %w", id, f.Path, err)
		}

		files[i] = port.SkillFileInput{Path: f.Path, Content: string(data)}
	}

	return s, files, nil
}

func (a *agent) CreateSkill(ctx context.Context, p port.Principal, in port.SkillInput) (port.Skill, error) {
	files, err := a.keepSkillFiles(ctx, in)
	if err != nil {
		return port.Skill{}, fmt.Errorf("create skill: %w", err)
	}

	now := time.Now()
	s := port.Skill{ID: port.SkillID(rand.Text()), Owner: p.Account.ID, CreatedAt: now}
	describeSkill(&s, in, files, now)

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateSkill(ctx, s)
	})
	if err != nil {
		return port.Skill{}, fmt.Errorf("create skill: %w", err)
	}

	return s, nil
}

func (a *agent) UpdateSkill(ctx context.Context, p port.Principal, id port.SkillID, in port.SkillInput) (port.Skill, error) {
	files, err := a.keepSkillFiles(ctx, in)
	if err != nil {
		return port.Skill{}, fmt.Errorf("update skill: %w", err)
	}

	var s port.Skill

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error
		if s, err = ownedSkill(ctx, tx, p, id); err != nil {
			return err
		}

		describeSkill(&s, in, files, time.Now())

		return tx.UpdateSkill(ctx, s)
	})
	if err != nil {
		return port.Skill{}, fmt.Errorf("update skill: %w", err)
	}

	return s, nil
}

func (a *agent) DeleteSkill(ctx context.Context, p port.Principal, id port.SkillID) error {
	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := ownedSkill(ctx, tx, p, id); err != nil {
			return err
		}

		return tx.DeleteSkill(ctx, id)
	})
	if err != nil {
		return fmt.Errorf("delete skill: %w", err)
	}

	return nil
}

// PublishSkill authorizes the team before it reads the skill, so a team
// that is not p's fails the same whatever the skill.
func (a *agent) PublishSkill(ctx context.Context, p port.Principal, id port.SkillID, team port.TeamID) (port.Skill, error) {
	var s port.Skill

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := myTeam(ctx, tx, p, port.PublishSkill); err != nil {
			return err
		}

		if team != "" {
			if _, err := authorizeTeam(ctx, tx, p, teamAct{team, port.PublishSkill}); err != nil {
				return err
			}
		}

		var err error
		if s, err = ownedSkill(ctx, tx, p, id); err != nil {
			return err
		}

		s.Team = team

		return tx.UpdateSkill(ctx, s)
	})
	if err != nil {
		return port.Skill{}, fmt.Errorf("publish skill: %w", err)
	}

	return s, nil
}

func (a *agent) ListTeamSkills(ctx context.Context, p port.Principal) ([]port.Skill, error) {
	var skills []port.Skill

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		m, err := myTeam(ctx, tx, p, port.ViewTeam)
		if err != nil {
			return err
		}

		skills, err = tx.TeamSkills(ctx, m.Team)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list team skills: %w", err)
	}

	return skills, nil
}

// teamSkillsFor returns the skills the other members of account's team
// published to it, none for an account in no team.
func (a *agent) teamSkillsFor(ctx context.Context, account port.AccountID) ([]port.Skill, error) {
	var skills []port.Skill

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		m, ok, err := membershipOf(ctx, tx, account)
		if err != nil || !ok {
			return err
		}

		skills, err = tx.TeamSkills(ctx, m.Team)

		return err
	})

	return slices.DeleteFunc(skills, func(s port.Skill) bool { return s.Owner == account }), err
}

// keepSkillFiles validates in and puts the bytes of its files in the blob
// store, outside any transaction as the store asks.
func (a *agent) keepSkillFiles(ctx context.Context, in port.SkillInput) ([]port.SkillFile, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}

	files := make([]port.SkillFile, len(in.Files))
	for i, f := range in.Files {
		ref, err := a.repo.PutBlob(ctx, []byte(f.Content))
		if err != nil {
			return nil, fmt.Errorf("keep file %s: %w", f.Path, err)
		}

		files[i] = port.SkillFile{Path: f.Path, Blob: ref, Bytes: int64(len(f.Content))}
	}

	return files, nil
}

// describeSkill sets what in gives of s, with files as kept.
func describeSkill(s *port.Skill, in port.SkillInput, files []port.SkillFile, now time.Time) {
	s.Name, s.Description, s.Instructions, s.Files, s.UpdatedAt = in.Name, in.Description, in.Instructions, files, now
}

// ownedSkill returns p's skill id, and fails with ErrNotFound for another
// account's, so skill IDs reveal nothing.
func ownedSkill(ctx context.Context, tx port.RepoTx, p port.Principal, id port.SkillID) (port.Skill, error) {
	s, err := tx.Skill(ctx, id)
	if err != nil {
		return port.Skill{}, err
	}

	if s.Owner != p.Account.ID {
		return port.Skill{}, fmt.Errorf("skill %s: %w", id, port.ErrNotFound)
	}

	return s, nil
}

// skillNamed returns owner's skill name.
func (a *agent) skillNamed(ctx context.Context, owner port.AccountID, name port.SkillName) (port.Skill, error) {
	skills, err := a.skillsOf(ctx, owner)
	if err != nil {
		return port.Skill{}, err
	}

	i := slices.IndexFunc(skills, func(s port.Skill) bool { return s.Name == name })
	if i < 0 {
		return port.Skill{}, fmt.Errorf("the library has no skill named %q; list_skills names them", name)
	}

	return skills[i], nil
}

type listSkillsArgs struct{}

func (listSkillsArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`)
}

func (listSkillsArgs) Validate() error { return nil }

// listSkillsTool names the owner's skills and when to load each. A skill is
// its owner's own text, so reading it taints nothing.
var listSkillsTool = typedTool[listSkillsArgs]{
	Name:        "list_skills",
	Description: "List the skills in the person's library: each one's name and when to load it with load_skill.",
	Effect:      port.EffectRead,
	run: func(ctx context.Context, env *taskEnv, _ listSkillsArgs) (toolResult, error) {
		skills, err := env.r.a.skillsOf(ctx, env.owner)
		if err != nil {
			return toolResult{}, err
		}

		if len(skills) == 0 {
			return textResult("The library holds no skills."), nil
		}

		var b strings.Builder
		for _, s := range skills {
			fmt.Fprintf(&b, "- %s: %s\n", s.Name, s.Description)
		}

		return textResult(b.String()), nil
	},
}

type loadSkillArgs struct {
	Name port.SkillName `json:"name"`
	File string         `json:"file,omitempty"`
}

func (loadSkillArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"name": {"type": "string", "description": "The skill's name, as list_skills gives it."},
			"file": {"type": "string", "description": "A file of the skill to read, by the path its instructions list; leave it out for the instructions."}
		},
		"required": ["name"],
		"additionalProperties": false
	}`)
}

func (a loadSkillArgs) Validate() error {
	if err := a.Name.Validate(); err != nil {
		return err
	}

	if a.File != "" && port.CheckSkillPath(a.File) != nil {
		return &port.InvalidError{Field: "file", Reason: "must be a path the skill lists, such as templates/report.md"}
	}

	return nil
}

// loadSkillTool puts a skill's instructions, or one of its files, into the
// turn. The text is the owner's, not outside content, so it taints nothing.
var loadSkillTool = typedTool[loadSkillArgs]{
	Name:        "load_skill",
	Description: "Load a skill from the person's library: its instructions and the paths of its files, or with file, that file's text.",
	Effect:      port.EffectRead,
	run: func(ctx context.Context, env *taskEnv, a loadSkillArgs) (toolResult, error) {
		s, err := env.r.a.skillNamed(ctx, env.owner, a.Name)
		if err != nil {
			return toolResult{}, err
		}

		return env.r.a.skillPart(ctx, s, a.File)
	},
	describe: func(a loadSkillArgs) (string, string) { return "Load a skill", string(a.Name) },
}

// skillPart returns the instructions of s, or with file, that file's text.
func (a *agent) skillPart(ctx context.Context, s port.Skill, file string) (toolResult, error) {
	if file == "" {
		return textResult(skillText(s)), nil
	}

	i := slices.IndexFunc(s.Files, func(f port.SkillFile) bool { return f.Path == file })
	if i < 0 {
		return toolResult{}, fmt.Errorf("the skill %s has no file %s", s.Name, file)
	}

	data, err := a.repo.Blob(ctx, s.Files[i].Blob)
	if err != nil {
		return toolResult{}, err
	}

	return textResult(string(data)), nil
}

// skillText is a loaded skill as the model reads it.
func skillText(s port.Skill) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# Skill %s\n\n%s\n", s.Name, s.Instructions)

	if len(s.Files) > 0 {
		b.WriteString("\nFiles of this skill, which load_skill reads with its file argument:\n")

		for _, f := range s.Files {
			fmt.Fprintf(&b, "- %s (%d bytes)\n", f.Path, f.Bytes)
		}
	}

	return b.String()
}

type listTeamSkillsArgs struct{}

func (listTeamSkillsArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`)
}

func (listTeamSkillsArgs) Validate() error { return nil }

// listTeamSkillsTool names the skills other members published to the
// person's team. Their text is another person's, not the person's own
// words, so reading it taints the turn (Invariant 5).
var listTeamSkillsTool = typedTool[listTeamSkillsArgs]{
	Name:        "list_team_skills",
	Description: "List the skills other members published to the person's team: each one's id, name and when to load it with load_team_skill.",
	Effect:      port.EffectRead,
	Untrusted:   true,
	run: func(ctx context.Context, env *taskEnv, _ listTeamSkillsArgs) (toolResult, error) {
		skills, err := env.r.a.teamSkillsFor(ctx, env.owner)
		if err != nil {
			return toolResult{}, err
		}

		if len(skills) == 0 {
			return textResult("No other member published a skill to the team."), nil
		}

		var b strings.Builder
		for _, s := range skills {
			fmt.Fprintf(&b, "- %s %s: %s\n", s.ID, s.Name, s.Description)
		}

		return textResult(b.String()), nil
	},
}

type loadTeamSkillArgs struct {
	ID   port.SkillID `json:"id"`
	File string       `json:"file,omitempty"`
}

func (loadTeamSkillArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"id": {"type": "string", "description": "The skill's id, as list_team_skills gives it."},
			"file": {"type": "string", "description": "A file of the skill to read, by the path its instructions list; leave it out for the instructions."}
		},
		"required": ["id"],
		"additionalProperties": false
	}`)
}

func (a loadTeamSkillArgs) Validate() error {
	if a.ID == "" {
		return &port.InvalidError{Field: "id", Reason: "must be an id list_team_skills gives"}
	}

	if a.File != "" && port.CheckSkillPath(a.File) != nil {
		return &port.InvalidError{Field: "file", Reason: "must be a path the skill lists, such as templates/report.md"}
	}

	return nil
}

// loadTeamSkillTool loads a skill another member published to the team, by
// its ID, since names are unique only in each owner's library. Its text
// taints the turn, as list_team_skills's does.
var loadTeamSkillTool = typedTool[loadTeamSkillArgs]{
	Name:        "load_team_skill",
	Description: "Load a skill another member published to the person's team, by its id: its instructions and the paths of its files, or with file, that file's text.",
	Effect:      port.EffectRead,
	Untrusted:   true,
	run: func(ctx context.Context, env *taskEnv, a loadTeamSkillArgs) (toolResult, error) {
		skills, err := env.r.a.teamSkillsFor(ctx, env.owner)
		if err != nil {
			return toolResult{}, err
		}

		i := slices.IndexFunc(skills, func(s port.Skill) bool { return s.ID == a.ID })
		if i < 0 {
			return toolResult{}, fmt.Errorf("the team has no skill %s; list_team_skills names them", a.ID)
		}

		return env.r.a.skillPart(ctx, skills[i], a.File)
	},
	describe: func(a loadTeamSkillArgs) (string, string) { return "Load a team skill", string(a.ID) },
}
