package memrepo_test

import (
	"testing"

	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
	"gosuda.org/dalbang/internal/port/porttest"
)

func TestRepo_conformance(t *testing.T) {
	porttest.Run(t, func(*testing.T) port.Repo {
		return memrepo.New()
	})
}
