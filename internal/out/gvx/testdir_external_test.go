//go:build linux || darwin

package gvx_test

import (
	"os"
	"runtime"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
)

func shortDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("/tmp", "d")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}

func testPlatform() gvx.Platform {
	if runtime.GOOS == "darwin" {
		return gvx.PlatformHVF
	}

	return gvx.PlatformKVM
}
