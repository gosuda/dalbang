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
	if os.Getenv("DALBANG_TEST_DNS_BROKER_LOCKDOWN") == "1" {
		gvx.DNSBrokerLockdownHelper()
	}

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

	testDirs := setupDarwinTestDirs()

	status := m.Run()
	for _, dir := range testDirs {
		_ = os.RemoveAll(dir)
	}
	os.Exit(status)
}

func setupDarwinTestDirs() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}

	home := mustTempDir("home")
	mustSetenv("HOME", home)
	tmp := mustTempDir("tmp")
	mustSetenv("TMPDIR", tmp)

	return []string{home, tmp}
}

func mustTempDir(pattern string) string {
	dir, err := os.MkdirTemp("/tmp", pattern)
	if err != nil {
		fmt.Fprintln(os.Stderr, "test directory:", err)
		os.Exit(1)
	}

	return dir
}

func mustSetenv(name, value string) {
	if err := os.Setenv(name, value); err != nil {
		fmt.Fprintln(os.Stderr, "test environment:", err)
		os.Exit(1)
	}
}
