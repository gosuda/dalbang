//go:build darwin

package gvx

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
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
	exe, err := workerExecutable(t.Context())
	if err != nil {
		t.Fatalf("workerExecutable(t.Context()) = %v", err)
	}

	original, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe == original {
		t.Fatalf("workerExecutable(t.Context()) = the unsigned test binary itself")
	}

	assertHypervisorEntitlement(t, exe)
}

func TestWorkerExecutable_replacesACorruptedCacheCopy(t *testing.T) {
	exe, err := workerExecutable(t.Context())
	if err != nil {
		t.Fatalf("workerExecutable(t.Context()) = %v", err)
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

	repaired, err := workerExecutable(t.Context())
	if err != nil {
		t.Fatalf("workerExecutable(t.Context()) after corruption = %v", err)
	}

	assertHypervisorEntitlement(t, repaired)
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
