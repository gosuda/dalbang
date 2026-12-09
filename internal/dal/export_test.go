package dal

import (
	"errors"
	"slices"
)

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

// OpenBefore opens path as Open does, with the binary's steps up to the one
// named before, as the dalbang released before that step would.
func OpenBefore(path, before string) (*Repo, error) {
	i := slices.IndexFunc(schema, func(s step) bool { return s.name == before })
	if i < 0 {
		return nil, errors.New("no step is named " + before)
	}

	return open(path, schema[:i])
}
