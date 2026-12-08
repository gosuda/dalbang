package dal

import "slices"

// Step is a migration step a test adds after the binary's own, as a newer
// dalbang would have it.
type Step struct {
	Name string
	SQL  string
}

// OpenWithSteps opens path as Open does, with extra after the binary's own
// steps.
func OpenWithSteps(path string, extra ...Step) (*Repo, error) {
	steps := slices.Clone(schema)
	for _, s := range extra {
		steps = append(steps, step{name: s.Name, sql: s.SQL})
	}

	return open(path, steps)
}
