package http_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func skillJSON(s port.Skill, contents []port.SkillFileInput) map[string]any {
	files := []any{}
	for i, f := range s.Files {
		file := map[string]any{"path": f.Path, "bytes": float64(f.Bytes)}
		if contents != nil {
			file["content"] = contents[i].Content
		}

		files = append(files, file)
	}

	return map[string]any{
		"id": string(s.ID), "name": string(s.Name), "description": s.Description, "instructions": s.Instructions,
		"files":      files,
		"created_at": s.CreatedAt.UTC().Format(time.RFC3339Nano), "updated_at": s.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

// TestNew_skillRoutes: each skill route hands its use case the skill and
// input the request names, and answers with the skill; a read shows each
// file's text, even an empty one, and no answer shows a blob.
func TestNew_skillRoutes(t *testing.T) {
	t.Parallel()

	input := map[string]any{
		"name": "weekly-report", "description": "Use when asked for the weekly report.", "instructions": "# Weekly report",
		"files": []any{map[string]any{"path": "templates/report.md", "content": "Week {{n}}"}},
	}
	wantInput := port.SkillInput{
		Name: "weekly-report", Description: "Use when asked for the weekly report.", Instructions: "# Weekly report",
		Files: []port.SkillFileInput{{Path: "templates/report.md", Content: "Week {{n}}"}},
	}

	f := newFakeApp()
	p := f.principal
	cases := []struct {
		name, method, path string
		body               map[string]any
		wantStatus         int
		want               map[string]any
		wantCall           any
	}{
		{"list", "GET", "/v1/skills", nil, 200, map[string]any{"skills": []any{skillJSON(f.skill, nil)}}, nil},
		{"read", "GET", "/v1/skills/skill-1", nil, 200, skillJSON(f.skill, f.files), readSkillCall{p, "skill-1"}},
		{"create", "POST", "/v1/skills", input, 201, skillJSON(f.skill, nil), createSkillCall{p, wantInput}},
		{"update", "PUT", "/v1/skills/skill-1", input, 200, skillJSON(f.skill, nil), updateSkillCall{p, "skill-1", wantInput}},
		{"delete", "DELETE", "/v1/skills/skill-1", nil, 204, nil, deleteSkillCall{p, "skill-1"}},
		{"publish", "POST", "/v1/skills/skill-1/publish", map[string]any{"team_id": "team-1"}, 200, skillJSON(f.skill, nil), publishSkillCall{p, "skill-1", "team-1"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()

			body := ""
			if tc.body != nil {
				body = jsonObject(t, tc.body)
			}

			r := newRequest(t, tc.method, tc.path, body)
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newHandler(t, f), r)

			if rec.Code != tc.wantStatus || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("answer %d %v, want %d %v", rec.Code, got, tc.wantStatus, tc.want)
			}

			if calls := f.fakeLibrary.recorded(); tc.wantCall != nil && (len(calls) != 1 || !reflect.DeepEqual(calls[0], tc.wantCall)) {
				t.Errorf("the use cases got %+v, want %+v", calls, tc.wantCall)
			}
		})
	}
}

// TestNew_skillBodyCap: a skill route takes a body of up to 8 MiB, past the
// 1 MiB every other route keeps, and refuses a longer one before the use
// case sees it.
func TestNew_skillBodyCap(t *testing.T) {
	t.Parallel()

	const limit = 8 << 20

	// sized is a skill input of exactly n bytes, its bulk in the
	// instructions.
	sized := func(n int) string {
		head := `{"name":"big","description":"Big.","instructions":"`
		return head + strings.Repeat("i", n-len(head)-len(`"}`)) + `"}`
	}

	for _, tc := range []struct {
		size      int
		wantField string
	}{
		{2 << 20, ""},
		{limit, ""},
		{limit + 1, "body"},
	} {
		t.Run(fmt.Sprint(tc.size), func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			r := newRequest(t, "POST", "/v1/skills", sized(tc.size))
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newHandler(t, f), r)
			calls := f.fakeLibrary.recorded()

			if tc.wantField == "" {
				if rec.Code != 201 || len(calls) != 1 {
					t.Errorf("a %d-byte skill answered %d with %d use case calls, want 201 with 1", tc.size, rec.Code, len(calls))
				}

				return
			}

			if rec.Code != 400 || got["field"] != tc.wantField || got["message"] != "body: must be at most 8 MiB" || len(calls) != 0 {
				t.Errorf("a %d-byte skill answered %d %v with %d use case calls, want invalid body before the use case", tc.size, rec.Code, got, len(calls))
			}
		})
	}
}

// TestNew_skillErrors: the skill routes answer a failed use case with the
// error contract; a publish to a team, which no server has yet, is
// forbidden.
func TestNew_skillErrors(t *testing.T) {
	t.Parallel()

	for _, fail := range []struct {
		err        error
		wantStatus int
		wantCode   string
	}{
		{port.ErrForbidden, 403, "forbidden"}, {port.ErrNotFound, 404, "not_found"}, {errors.New("disk on fire"), 500, "internal"},
	} {
		f := newFakeApp()
		f.fakeLibrary.err = fail.err

		r := newRequest(t, "POST", "/v1/skills/skill-1/publish", `{"team_id":"team-1"}`)
		r.Header.Set("Authorization", "Bearer "+f.accessToken)

		if rec, got := serve(t, newHandler(t, f), r); rec.Code != fail.wantStatus || got["code"] != fail.wantCode {
			t.Errorf("a publish that fails with %v answered %d %v, want %d %s", fail.err, rec.Code, got, fail.wantStatus, fail.wantCode)
		}
	}
}
