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

// OpenNamed opens path as Open does, with the binary's steps that names
// lists, in the binary's order, as the dalbang that had those steps and no
// others would. It fails for a name no step has.
func OpenNamed(path string, names []string) (*Repo, error) {
	for _, name := range names {
		if !slices.ContainsFunc(schema, func(s step) bool { return s.name == name }) {
			return nil, errors.New("no step is named " + name)
		}
	}

	return open(path, slices.DeleteFunc(slices.Clone(schema), func(s step) bool { return !slices.Contains(names, s.name) }))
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
