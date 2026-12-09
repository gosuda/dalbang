package port

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
)

// SkillID identifies a skill; like every ID here it is opaque.
type SkillID string

// TeamID identifies a team of accounts; like every ID here it is opaque.
// Teams arrive with Wave 9: until then no team exists, so nothing is
// published to one.
type TeamID string

// ErrNoTeams refuses to publish to a team on a server that has no teams. It
// has the code of ErrForbidden but is not one: no other account would be
// allowed, so its text names why.
var ErrNoTeams error = &codeError{
	code: CodeForbidden,
	text: "this server has no teams yet, so a skill stays in its owner's private library",
}

// SkillName is a skill's name as a bot asks for it: lowercase letters and
// digits in words joined by single hyphens, at most 64 bytes, unique in its
// owner's library.
type SkillName string

const maxSkillNameBytes = 64

// Validate accepts a name such as write-weekly-report.
func (n SkillName) Validate() error {
	words := strings.Split(string(n), "-")
	valid := n != "" && len(n) <= maxSkillNameBytes

	for _, w := range words {
		valid = valid && w != "" && !strings.ContainsFunc(w, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
	}

	if !valid {
		return &InvalidError{Field: "name", Reason: "must be lowercase words of letters and digits joined by hyphens, such as weekly-report, at most 64 bytes"}
	}

	return nil
}

// SkillFile is a file a skill carries beside its instructions, such as a
// template or a script, whose bytes the blob store keeps.
type SkillFile struct {
	// Path is relative to the skill, such as templates/report.md.
	Path  string  `json:"path"`
	Blob  BlobRef `json:"blob"`
	Bytes int64   `json:"bytes"`
}

// Skill is a named set of instructions in an account's private library,
// which a bot loads through a tool when a task needs it.
type Skill struct {
	ID    SkillID
	Owner AccountID
	Name  SkillName
	// Description tells a bot when to load the skill; bots see it before
	// they load one.
	Description string
	// Instructions are Markdown.
	Instructions string
	Files        []SkillFile
	// Team is the team the skill is published to, and empty while it is
	// private, as every skill is until teams exist.
	Team      TeamID
	CreatedAt time.Time
	UpdatedAt time.Time
}

// SkillFileInput is one file of a skill as its owner sends it: text, since
// skills carry templates, notes and scripts.
type SkillFileInput struct {
	Path    string
	Content string
}

// SkillInput is what a skill's owner sets.
type SkillInput struct {
	Name         SkillName
	Description  string
	Instructions string
	Files        []SkillFileInput
}

// The caps keep a skill within one request body and a bot's load of it
// within a turn's context.
const (
	maxSkillDescriptionRunes  = 1024
	maxSkillInstructionsRunes = 65536
	MaxSkillFiles             = 16
	maxSkillFileBytes         = 256 << 10
	maxSkillPathBytes         = 255
)

// Validate reports every invalid field; Classify shows the first. File paths
// are unique, relative and clean.
func (in SkillInput) Validate() error {
	errs := []error{
		in.Name.Validate(),
		required("description", strings.TrimSpace(in.Description)),
		checkText("description", in.Description, maxSkillDescriptionRunes),
		required("instructions", in.Instructions),
		checkText("instructions", in.Instructions, maxSkillInstructionsRunes),
	}

	if len(in.Files) > MaxSkillFiles {
		errs = append(errs, &InvalidError{Field: "files", Reason: fmt.Sprintf("must hold at most %d files", MaxSkillFiles)})
	}

	seen := map[string]bool{}
	for _, f := range in.Files {
		if seen[f.Path] {
			errs = append(errs, &InvalidError{Field: "files.path", Reason: "must name each file once"})
		}

		seen[f.Path] = true
		errs = append(errs, CheckSkillPath(f.Path))

		if len(f.Content) > maxSkillFileBytes {
			errs = append(errs, &InvalidError{Field: "files.content", Reason: fmt.Sprintf("must be at most %d bytes", maxSkillFileBytes)})
		} else {
			errs = append(errs, checkText("files.content", f.Content, maxSkillFileBytes))
		}
	}

	return errors.Join(errs...)
}

// CheckSkillPath accepts a clean relative path of letters, digits, '.',
// '_', '-' and '/', no part of it "." or "..", of at most 255 bytes.
func CheckSkillPath(p string) error {
	valid := p != "" && len(p) <= maxSkillPathBytes && path.Clean(p) == p && !path.IsAbs(p) &&
		!strings.ContainsFunc(p, func(r rune) bool { return !isASCIIAlnum(r) && !strings.ContainsRune("._-/", r) })

	for part := range strings.SplitSeq(p, "/") {
		valid = valid && part != "." && part != ".."
	}

	if !valid {
		return &InvalidError{Field: "files.path", Reason: "must be a clean relative path such as templates/report.md"}
	}

	return nil
}

// SkillStore keeps the skills of accounts' libraries. Each names a stored
// account, and CreateSkill refuses a skill of a missing one with a storage
// failure. Skill names are unique per owner.
type SkillStore interface {
	// CreateSkill stores s. It fails with ErrConflict when s.ID is taken or
	// its owner has a skill of its name.
	CreateSkill(ctx context.Context, s Skill) error

	Skill(ctx context.Context, id SkillID) (Skill, error)

	// Skills returns owner's skills by name in byte order. An owner with
	// none, stored or not, has an empty list.
	Skills(ctx context.Context, owner AccountID) ([]Skill, error)

	// UpdateSkill replaces the name, description, instructions, files, team
	// and UpdatedAt of the stored skill s.ID with s's; its owner and
	// CreatedAt stay as created. It fails with ErrConflict when another of
	// the owner's skills has the name.
	UpdateSkill(ctx context.Context, s Skill) error

	// DeleteSkill deletes skill id.
	DeleteSkill(ctx context.Context, id SkillID) error
}

// Skills is how a person keeps their library of skills. A skill that is not
// p's fails as an unknown one does, with ErrNotFound. A name p's library
// has already fails with ErrConflict.
type Skills interface {
	// ListSkills returns p's skills by name.
	ListSkills(ctx context.Context, p Principal) ([]Skill, error)

	// ReadSkill returns p's skill with the text of each of its files, in the
	// order of Skill.Files, so its owner can edit it.
	ReadSkill(ctx context.Context, p Principal, id SkillID) (Skill, []SkillFileInput, error)

	// CreateSkill adds a private skill to p's library, its files kept in the
	// blob store.
	CreateSkill(ctx context.Context, p Principal, in SkillInput) (Skill, error)

	// UpdateSkill replaces p's skill with in, its files included.
	UpdateSkill(ctx context.Context, p Principal, id SkillID, in SkillInput) (Skill, error)

	// DeleteSkill deletes p's skill.
	DeleteSkill(ctx context.Context, p Principal, id SkillID) error
}

// SkillPublishing shares skills with teams. A skill that is not p's fails as
// for Skills.
type SkillPublishing interface {
	// PublishSkill publishes p's skill to team. Until teams exist it fails
	// with ErrNoTeams.
	PublishSkill(ctx context.Context, p Principal, id SkillID, team TeamID) (Skill, error)
}
