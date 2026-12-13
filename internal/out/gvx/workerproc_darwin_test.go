//go:build darwin

package gvx

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestWatchParentDeath_exitsWithoutItsServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(os.Environ(),
		"DALBANG_TEST_WATCH_PARENT_DEATH=1",
		workerParentPIDEnv+"=999999999",
	)

	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the parent watch helper = %v, want exit status 1", err)
	}
}

func TestWorkerExecutable_signsTheHypervisorEntitlement(t *testing.T) {
	exe, cleanup, err := workerExecutable(t.Context())
	if err != nil {
		t.Fatalf("workerExecutable(t.Context()) = %v", err)
	}
	defer cleanup()

	original, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe == original {
		t.Fatalf("workerExecutable(t.Context()) = the unsigned test binary itself")
	}

	assertHypervisorEntitlement(t, exe)
}

func TestWorkerExecutable_survivesPruningBeforeLaunch(t *testing.T) {
	cached, err := cachedWorkerExecutable(t.Context())
	if err != nil {
		t.Fatalf("cachedWorkerExecutable(t.Context()) = %v", err)
	}

	launch, cleanup, err := workerExecutable(t.Context())
	if err != nil {
		t.Fatalf("workerExecutable(t.Context()) = %v", err)
	}
	defer cleanup()

	if err := os.RemoveAll(filepath.Dir(cached)); err != nil {
		t.Fatal(err)
	}

	assertHypervisorEntitlement(t, launch)
}

func TestWorkerExecutable_replacesACorruptedCacheCopy(t *testing.T) {
	exe, err := cachedWorkerExecutable(t.Context())
	if err != nil {
		t.Fatalf("cachedWorkerExecutable(t.Context()) = %v", err)
	}

	corrupt, err := os.OpenFile(exe, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := corrupt.WriteAt([]byte{0xff}, 1024); err != nil {
		_ = corrupt.Close()
		t.Fatal(err)
	}
	if err := corrupt.Close(); err != nil {
		t.Fatal(err)
	}

	repaired, err := cachedWorkerExecutable(t.Context())
	if err != nil {
		t.Fatalf("cachedWorkerExecutable(t.Context()) after corruption = %v", err)
	}

	assertHypervisorEntitlement(t, repaired)
}

func TestWorkerExecutable_replacesALegacyCacheFile(t *testing.T) {
	exe, err := cachedWorkerExecutable(t.Context())
	if err != nil {
		t.Fatalf("cachedWorkerExecutable(t.Context()) = %v", err)
	}

	entry := filepath.Dir(exe)
	if err := os.RemoveAll(entry); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	repaired, err := cachedWorkerExecutable(t.Context())
	if err != nil {
		t.Fatalf("cachedWorkerExecutable(t.Context()) with a legacy cache file = %v", err)
	}

	assertHypervisorEntitlement(t, repaired)
}

func TestLinkLaunchWorker_refreshesTheLaunchClock(t *testing.T) {
	dir := t.TempDir()
	cachedDir := filepath.Join(dir, ".worker-cached")
	if err := os.Mkdir(cachedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cached := filepath.Join(cachedDir, "worker")
	if err := os.WriteFile(cached, []byte("worker"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-workerCacheMaxAge)
	if err := os.Chtimes(cached, old, old); err != nil {
		t.Fatal(err)
	}

	launch, err := linkLaunchWorker(cached)
	if err != nil {
		t.Fatalf("linkLaunchWorker() = %v", err)
	}
	defer os.Remove(launch)

	info, err := os.Stat(launch)
	if err != nil {
		t.Fatal(err)
	}
	if age := time.Since(info.ModTime()); age > time.Minute {
		t.Errorf("a new launch link is %s old, so cache pruning can delete it before exec", age)
	}
}

func TestPruneWorkerCache_removesInterruptedAndSupersededBuilds(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	makeEntry := func(name string, age time.Duration) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		at := now.Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	makeLaunch := func(name string, age time.Duration) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o700); err != nil {
			t.Fatal(err)
		}
		at := now.Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}

	for i := range 6 {
		makeEntry(".worker-fresh-"+strconv.Itoa(i), time.Duration(i)*time.Hour)
	}
	makeEntry(".worker-expired", workerCacheMaxAge+time.Hour)
	makeEntry(".signing-interrupted", workerCacheSigningMaxAge+time.Hour)
	makeEntry(".signing-active", workerCacheSigningMaxAge/2)
	makeLaunch(".launch-interrupted", workerCacheSigningMaxAge+time.Hour)
	makeLaunch(".launch-active", workerCacheSigningMaxAge/2)

	pruneWorkerCache(dir, ".worker-fresh-0")

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)

	want := []string{
		".launch-active",
		".signing-active",
		".worker-fresh-0",
		".worker-fresh-1",
		".worker-fresh-2",
		".worker-fresh-3",
		".worker-fresh-4",
	}
	if !slices.Equal(names, want) {
		t.Errorf("after pruning the cache holds %q, want %q", names, want)
	}
}

func TestWorkerCmd_marksTheParentAndStopsHVFSelfReexec(t *testing.T) {
	cmd := workerCmd(t.Context(), nil, &outputLog{log: slog.New(slog.DiscardHandler)}, "/bin/sh")

	if !slices.Contains(cmd.Env, "GVX_HVF_SIGNED=1") {
		t.Error("the worker environment does not stop gvx's self-reexec, whose restarted image could not reread stdin")
	}

	want := workerParentPIDEnv + "=" + strconv.Itoa(os.Getpid())
	if !slices.Contains(cmd.Env, want) {
		t.Errorf("the worker environment lacks %s, so the worker cannot end with this server", want)
	}
}

func assertHypervisorEntitlement(t *testing.T, exe string) {
	t.Helper()

	if err := exec.Command("/usr/bin/codesign", "--verify", "--strict", exe).Run(); err != nil {
		t.Fatalf("codesign --verify: %v", err)
	}

	out, err := exec.Command("/usr/bin/codesign", "-d", "--entitlements", "-", "--xml", exe).Output()
	if err != nil {
		t.Fatalf("codesign -d: %v", err)
	}

	if !bytes.Contains(out, []byte("<key>com.apple.security.hypervisor</key><true/>")) {
		t.Fatalf("the worker copy's entitlements are %s", out)
	}
}
