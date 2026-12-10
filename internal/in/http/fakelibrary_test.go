package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeLibrary is a port.Skills, SkillPublishing and Pages whose answers
// each test sets. Every use case records its call.
type fakeLibrary struct {
	skill port.Skill
	files []port.SkillFileInput
	page  port.Page
	// err fails every use case.
	err error

	mu sync.Mutex
	// +checklocks:mu
	calls []any
}

type (
	readSkillCall struct {
		p  port.Principal
		id port.SkillID
	}
	createSkillCall struct {
		p  port.Principal
		in port.SkillInput
	}
	updateSkillCall struct {
		p  port.Principal
		id port.SkillID
		in port.SkillInput
	}
	deleteSkillCall struct {
		p  port.Principal
		id port.SkillID
	}
	publishSkillCall struct {
		p    port.Principal
		id   port.SkillID
		team port.TeamID
	}
	deletePageCall struct {
		p  port.Principal
		id port.PageID
	}
	viewPageCall struct {
		viewer *port.Principal
		id     port.PageID
	}
)

func newFakeLibrary() *fakeLibrary {
	created := time.Date(2026, 12, 9, 9, 30, 0, 0, seoul)

	return &fakeLibrary{
		skill: port.Skill{
			ID: "skill-1", Owner: "account-ada", Name: "weekly-report", Description: "Use when asked for the weekly report.",
			Instructions: "# Weekly report", Files: []port.SkillFile{{Path: "templates/report.md", Blob: "sha256-00", Bytes: 0}},
			CreatedAt: created, UpdatedAt: created.Add(time.Hour),
		},
		files: []port.SkillFileInput{{Path: "templates/report.md", Content: ""}},
		page: port.Page{
			ID: port.NewPageID(), Bot: "bot-1", Title: "Weekly report", Format: port.PageMarkdown,
			Body: "# Week 49", Access: port.AccessLink, CreatedAt: created, UpdatedAt: created.Add(time.Hour),
		},
	}
}

func (f *fakeLibrary) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeLibrary) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...)
}

func (f *fakeLibrary) ListSkills(context.Context, port.Principal) ([]port.Skill, error) {
	return []port.Skill{f.skill}, f.err
}

func (f *fakeLibrary) ReadSkill(_ context.Context, p port.Principal, id port.SkillID) (port.Skill, []port.SkillFileInput, error) {
	f.record(readSkillCall{p, id})

	return f.skill, f.files, f.err
}

func (f *fakeLibrary) CreateSkill(_ context.Context, p port.Principal, in port.SkillInput) (port.Skill, error) {
	f.record(createSkillCall{p, in})

	return f.skill, f.err
}

func (f *fakeLibrary) UpdateSkill(_ context.Context, p port.Principal, id port.SkillID, in port.SkillInput) (port.Skill, error) {
	f.record(updateSkillCall{p, id, in})

	return f.skill, f.err
}

func (f *fakeLibrary) DeleteSkill(_ context.Context, p port.Principal, id port.SkillID) error {
	f.record(deleteSkillCall{p, id})

	return f.err
}

func (f *fakeLibrary) PublishSkill(_ context.Context, p port.Principal, id port.SkillID, team port.TeamID) (port.Skill, error) {
	f.record(publishSkillCall{p, id, team})

	return f.skill, f.err
}

func (f *fakeLibrary) ListTeamSkills(context.Context, port.Principal) ([]port.Skill, error) {
	return []port.Skill{f.skill}, f.err
}

func (f *fakeLibrary) ListPages(context.Context, port.Principal) ([]port.Page, error) {
	return []port.Page{f.page}, f.err
}

func (f *fakeLibrary) DeletePage(_ context.Context, p port.Principal, id port.PageID) error {
	f.record(deletePageCall{p, id})

	return f.err
}

func (f *fakeLibrary) ViewPage(_ context.Context, viewer *port.Principal, id port.PageID) (port.Page, error) {
	f.record(viewPageCall{viewer, id})

	return f.page, f.err
}
