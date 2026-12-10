package app_test

import (
	"reflect"
	"strings"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

func weeklyReport(instructions string) port.SkillInput {
	return port.SkillInput{
		Name: "weekly-report", Description: "Use when asked for the weekly report.", Instructions: instructions,
		Files: []port.SkillFileInput{{Path: "templates/report.md", Content: "Week {{n}}"}, {Path: "empty.txt"}},
	}
}

// TestSkills_ownersLibrary: a skill keeps its files' text, an update
// replaces every file, a name is unique in a library but not across them,
// and another account's skill is unknown to every use case, publishing
// included, while an account in no team has no team to publish its own to.
func TestSkills_ownersLibrary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		bob := b.person("bob")
		ctx := t.Context()

		s := createSkill(t, b.app, b.p, weeklyReport("Write it."))

		_, err := b.app.CreateSkill(ctx, b.p, weeklyReport("Again."))
		wantCode(t, "a second skill of one name", err, port.CodeConflict)

		createSkill(t, b.app, bob, weeklyReport("Bob's."))

		update := port.SkillInput{Name: "weekly-report", Description: "New.", Instructions: "Shorter.", Files: []port.SkillFileInput{{Path: "b.md", Content: "B"}}}
		if _, err := b.app.UpdateSkill(ctx, b.p, s.ID, update); err != nil {
			t.Fatalf("UpdateSkill: %v", err)
		}

		got, files, err := b.app.ReadSkill(ctx, b.p, s.ID)
		if err != nil || got.Instructions != "Shorter." || !reflect.DeepEqual(files, update.Files) {
			t.Errorf("after the update: %+v %+v, %v; want only the new file", got, files, err)
		}

		wantUnknownSkill(t, b.app, bob, s.ID)
		_, err = b.app.PublishSkill(ctx, b.p, s.ID, "team-1")
		wantCode(t, "a publish from no team", err, port.CodeNotFound)

		if err := b.app.DeleteSkill(ctx, b.p, s.ID); err != nil {
			t.Fatalf("DeleteSkill: %v", err)
		}

		if left, err := b.app.ListSkills(ctx, b.p); err != nil || len(left) != 0 {
			t.Errorf("after the delete ada has %+v, %v", left, err)
		}
	})
}

// createSkill creates in in p's library and checks it reads back with its
// files' text.
func createSkill(t *testing.T, a *app.App, p port.Principal, in port.SkillInput) port.Skill {
	t.Helper()

	s, err := a.CreateSkill(t.Context(), p, in)
	if err != nil {
		t.Fatalf("CreateSkill: %v", err)
	}

	if _, files, err := a.ReadSkill(t.Context(), p, s.ID); err != nil || !reflect.DeepEqual(files, in.Files) {
		t.Errorf("ReadSkill: files %+v, %v; want them as created", files, err)
	}

	return s
}

// wantUnknownSkill fails the test unless every use case answers p of
// skill id as of an unknown one.
func wantUnknownSkill(t *testing.T, a *app.App, p port.Principal, id port.SkillID) {
	t.Helper()

	ctx := t.Context()
	_, _, err := a.ReadSkill(ctx, p, id)
	wantCode(t, "another's read", err, port.CodeNotFound)
	_, err = a.UpdateSkill(ctx, p, id, weeklyReport("Taken."))
	wantCode(t, "another's update", err, port.CodeNotFound)
	wantCode(t, "another's delete", a.DeleteSkill(ctx, p, id), port.CodeNotFound)
	_, err = a.PublishSkill(ctx, p, id, "team-1")
	wantCode(t, "another's publish", err, port.CodeNotFound)
}

// TestLoadSkill_isTheOwnersText: list_skills and load_skill put the
// owner's skill into the turn, a file of it on request, and leave the turn
// untainted, so an external call after them runs without a card where one
// after a fetch asks.
func TestLoadSkill_isTheOwnersText(t *testing.T) {
	cases := []struct {
		name      string
		read      port.ToolCall
		wantCards int
	}{
		{"skill", model.Call("call-1", "load_skill", map[string]string{"name": "weekly-report"}), 0},
		{"fetch", model.Call("call-1", "fetch", map[string]string{"url": "https://example.com/page"}), 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Web: hostileWeb{}})
				probed := app.AddProbeTool(b.app, port.EffectExternal)

				if _, err := b.app.CreateSkill(t.Context(), b.p, weeklyReport("Count the week's tasks.")); err != nil {
					t.Fatalf("CreateSkill: %v", err)
				}

				list := model.Call("call-0", "list_skills", map[string]string{})
				file := model.Call("call-2", "load_skill", map[string]string{"name": "weekly-report", "file": "templates/report.md"})
				probe := model.Call("call-3", "probe", map[string]string{"url": "https://example.com/"})
				b.model.Script(model.Calls(list, tc.read, file), model.Calls(probe), model.Text("Done."))

				b.post("Write the weekly report")
				synctest.Wait()

				if got := len(b.cards()); got != tc.wantCards {
					t.Fatalf("the probe raised %d cards, want %d", got, tc.wantCards)
				}

				if tc.wantCards == 0 && probed.Load() != 1 {
					t.Errorf("the probe ran %d times, want once", probed.Load())
				}

				msgs := b.transcript()
				wantTrusted(t, msgs, list.ID, "- weekly-report: Use when asked for the weekly report.")
				wantTrusted(t, msgs, file.ID, "Week {{n}}")

				if tc.wantCards == 0 {
					wantTrusted(t, msgs, tc.read.ID, "Count the week's tasks.", "templates/report.md (10 bytes)")
				}
			})
		})
	}
}

// wantTrusted fails the test unless call id's result is trusted and holds
// each of want.
func wantTrusted(t *testing.T, msgs []port.Message, id port.ToolCallID, want ...string) {
	t.Helper()

	res, ok := lastResult(msgs, id)
	if !ok || res.Failed || res.Untrusted {
		t.Fatalf("call %s: result %+v, want a trusted success", id, res)
	}

	for _, w := range want {
		if !strings.Contains(resultText(res), w) {
			t.Errorf("call %s returned %q, want it to hold %q", id, resultText(res), w)
		}
	}
}
