package port_test

import (
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestSkillInput_Validate: a skill has a hyphenated lowercase name, a
// description bots choose it by, instructions, and up to 16 text files at
// clean paths inside it.
func TestSkillInput_Validate(t *testing.T) {
	ok := port.SkillInput{
		Name: "weekly-report", Description: "Use for the weekly report.", Instructions: "# Report",
		Files: []port.SkillFileInput{{Path: "templates/report.md", Content: "# {{week}}"}},
	}
	skill := func(change func(*port.SkillInput)) port.SkillInput {
		in := ok
		in.Files = append([]port.SkillFileInput(nil), ok.Files...)
		change(&in)

		return in
	}
	file := func(path string) port.SkillFileInput { return port.SkillFileInput{Path: path, Content: "x"} }

	cases := []struct {
		in    port.SkillInput
		field string
	}{
		{ok, ""},
		{skill(func(in *port.SkillInput) { in.Name = "report2" }), ""},
		{skill(func(in *port.SkillInput) { in.Name = "Weekly-Report" }), "name"},
		{skill(func(in *port.SkillInput) { in.Name = "weekly--report" }), "name"},
		{skill(func(in *port.SkillInput) { in.Name = "-report" }), "name"},
		{skill(func(in *port.SkillInput) { in.Name = port.SkillName(strings.Repeat("a", 65)) }), "name"},
		{skill(func(in *port.SkillInput) { in.Description = " " }), "description"},
		{skill(func(in *port.SkillInput) { in.Instructions = "" }), "instructions"},
		{skill(func(in *port.SkillInput) { in.Files = append(in.Files, file("templates/report.md")) }), "files.path"},
		{skill(func(in *port.SkillInput) { in.Files = []port.SkillFileInput{file("../.bashrc")} }), "files.path"},
		{skill(func(in *port.SkillInput) { in.Files = []port.SkillFileInput{file("/etc/passwd")} }), "files.path"},
		{skill(func(in *port.SkillInput) { in.Files = []port.SkillFileInput{file("a/./b")} }), "files.path"},
		{skill(func(in *port.SkillInput) { in.Files = []port.SkillFileInput{file("a b.md")} }), "files.path"},
		{skill(func(in *port.SkillInput) {
			in.Files = []port.SkillFileInput{{Path: "big.txt", Content: strings.Repeat("a", 256<<10+1)}}
		}), "files.content"},
		{skill(func(in *port.SkillInput) {
			in.Files = nil
			for i := range 17 {
				in.Files = append(in.Files, file(strings.Repeat("f", i+1)))
			}
		}), "files"},
	}

	for _, tc := range cases {
		checkField(t, tc.in.Validate(), tc.field)
	}
}
