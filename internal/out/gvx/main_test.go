//go:build linux || darwin

package gvx_test

import (
	"fmt"
	"os"
	"runtime"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
)

// A test binary started as "<binary> computer" is a worker that Start
// launched, as the dalbang binary would be.
func TestMain(m *testing.M) {
	if os.Getenv("DALBANG_TEST_WATCH_PARENT_DEATH") == "1" {
		gvx.WatchParentDeath()
		select {}
	}

	if len(os.Args) == 2 && os.Args[1] == gvx.WorkerCommand {
		if err := gvx.RunWorker(os.Stdin, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "worker:", err)
			os.Exit(1)
		}

		os.Exit(0)
	}

	home := ""
	if runtime.GOOS == "darwin" {
		var err error
		home, err = os.MkdirTemp("/tmp", "home")
		if err != nil {
			fmt.Fprintln(os.Stderr, "test home:", err)
			os.Exit(1)
		}
		if err := os.Setenv("HOME", home); err != nil {
			fmt.Fprintln(os.Stderr, "test home:", err)
			os.Exit(1)
		}
	}

	status := m.Run()
	if home != "" {
		_ = os.RemoveAll(home)
	}
	os.Exit(status)
}
