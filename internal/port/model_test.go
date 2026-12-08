package port_test

import (
	"slices"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestSearchSources_within: a request whose search the model lacks fails at
// the provider mid-task, so Within must refuse each source the capabilities
// lack and accept a request that asks for nothing. The oracle enumerates all
// sixteen pairs.
func TestSearchSources_within(t *testing.T) {
	all := []port.SearchSources{{}, {Web: true}, {X: true}, {Web: true, X: true}}
	names := func(s port.SearchSources) []string {
		var n []string
		if s.Web {
			n = append(n, "web")
		}
		if s.X {
			n = append(n, "x")
		}

		return n
	}

	for _, req := range all {
		for _, c := range all {
			want := true
			for _, n := range names(req) {
				want = want && slices.Contains(names(c), n)
			}
			if got := req.Within(c); got != want {
				t.Errorf("%+v.Within(%+v) = %t, want %t", req, c, got, want)
			}
		}
	}
}
