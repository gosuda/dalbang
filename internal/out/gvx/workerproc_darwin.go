//go:build darwin

package gvx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const workerParentPIDEnv = "DALBANG_COMPUTER_PARENT_PID"

const (
	// workerCacheMaxAge keeps a signed copy while a server of its build is
	// likely to start more workers. validCachedWorker refreshes the copy it
	// uses, so this age does not expire one in routine use.
	workerCacheMaxAge = 24 * time.Hour
	// workerCacheSigningMaxAge leaves an interrupted signing directory long
	// enough that a concurrent signer is never deleting another one mid-copy.
	workerCacheSigningMaxAge = time.Hour
	// workerCacheKeep bounds how many superseded builds stay cached beside the current one.
	workerCacheKeep = 4
)

const hypervisorEntitlement = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>com.apple.security.hypervisor</key>
	<true/>
</dict>
</plist>
`

func workerSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

func platformWorkerEnv(env []string) []string {
	return append(env,
		"GVX_HVF_SIGNED=1",
		workerParentPIDEnv+"="+strconv.Itoa(os.Getpid()),
	)
}

func watchParentDeath() {
	parent, err := strconv.Atoi(os.Getenv(workerParentPIDEnv))
	if err != nil || parent <= 0 {
		return
	}

	var check func()
	check = func() {
		if os.Getppid() != parent {
			os.Exit(1)
		}
		time.AfterFunc(100*time.Millisecond, check)
	}
	time.AfterFunc(100*time.Millisecond, check)
}

func workerExecutable(ctx context.Context) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}

	sum, err := executableSum(exe)
	if err != nil {
		return "", err
	}

	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}

	dir := filepath.Join(cache, "dalbang", "workers")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	if err := privateDir(dir); err != nil {
		return "", err
	}

	signedDir := filepath.Join(dir, ".worker-"+sum[:16])
	signed := filepath.Join(signedDir, "worker")
	if validCachedWorker(ctx, signedDir, signed) {
		pruneWorkerCache(dir, filepath.Base(signedDir))
		return signed, nil
	}

	if err := signWorkerCopy(ctx, exe, signed, dir); err != nil {
		return "", err
	}

	pruneWorkerCache(dir, filepath.Base(signedDir))

	return signed, nil
}

func validCachedWorker(ctx context.Context, dir, signed string) bool {
	if err := privateDir(dir); err != nil {
		return false
	}

	st, err := os.Stat(signed)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}

	verify := exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--strict", "worker")
	verify.Dir = dir
	if err := verify.Run(); err != nil {
		return false
	}

	show := exec.CommandContext(ctx, "/usr/bin/codesign", "-d", "--entitlements", "-", "--xml", "worker")
	show.Dir = dir
	out, err := show.Output()
	if err != nil {
		return false
	}

	if !bytes.Contains(out, []byte("<key>com.apple.security.hypervisor</key><true/>")) {
		return false
	}

	now := time.Now()
	_ = os.Chtimes(dir, now, now)

	return true
}

// pruneWorkerCache removes interrupted signing directories and old signed
// builds. The cache lives under the user's cache directory, so deletion is
// safe: a running worker keeps its unlinked executable, and a later start of
// the same build signs it again. Errors are ignored because no pruning
// failure should keep a computer from starting.
func pruneWorkerCache(dir, keep string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}

	workers := liveWorkerCacheEntries(dir, entries, keep, time.Now())
	removeSupersededWorkers(dir, workers)
}

type cachedWorker struct {
	name    string
	modTime time.Time
}

func liveWorkerCacheEntries(dir string, entries []os.DirEntry, keep string, now time.Time) []cachedWorker {
	var workers []cachedWorker

	for _, entry := range entries {
		name := entry.Name()
		worker := strings.HasPrefix(name, ".worker-")
		signing := strings.HasPrefix(name, ".signing-")
		if !worker && !signing || name == keep {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			continue
		}
		if cacheEntryExpired(info.ModTime(), signing, now) {
			_ = os.RemoveAll(filepath.Join(dir, name))
			continue
		}
		if worker {
			workers = append(workers, cachedWorker{name: name, modTime: info.ModTime()})
		}
	}

	return workers
}

func cacheEntryExpired(modTime time.Time, signing bool, now time.Time) bool {
	cutoff := now.Add(-workerCacheMaxAge)
	if signing {
		cutoff = now.Add(-workerCacheSigningMaxAge)
	}

	return modTime.Before(cutoff)
}

func removeSupersededWorkers(dir string, workers []cachedWorker) {
	slices.SortFunc(workers, func(a, b cachedWorker) int { return b.modTime.Compare(a.modTime) })
	for _, old := range workers[min(len(workers), workerCacheKeep):] {
		path := filepath.Join(dir, old.name)
		if info, err := os.Stat(path); err == nil && info.ModTime().Equal(old.modTime) {
			_ = os.RemoveAll(path)
		}
	}
}

func executableSum(path string) (string, error) {
	f, err := openExecutable(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

func openExecutable(path string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}

	f, openErr := root.Open(filepath.Base(path))
	closeErr := root.Close()
	if err := errors.Join(openErr, closeErr); err != nil {
		if f != nil {
			_ = f.Close()
		}

		return nil, err
	}

	return f, nil
}

func signWorkerCopy(ctx context.Context, exe, signed, dir string) error {
	work, err := os.MkdirTemp(dir, ".signing-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	root, err := os.OpenRoot(work)
	if err != nil {
		return err
	}
	defer root.Close()

	if err := copyExecutable(root, exe); err != nil {
		return err
	}
	if err := root.WriteFile("entitlements.plist", []byte(hypervisorEntitlement), 0o600); err != nil {
		return err
	}
	if err := codesignWorker(ctx, work); err != nil {
		return err
	}
	if err := root.Remove("entitlements.plist"); err != nil {
		return err
	}

	return installSignedWorker(ctx, work, filepath.Dir(signed), signed)
}

func copyExecutable(root *os.Root, exe string) error {
	copyFile, err := root.OpenFile("worker", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}

	src, err := openExecutable(exe)
	if err != nil {
		_ = copyFile.Close()
		return err
	}

	_, copyErr := io.Copy(copyFile, src)
	chmodErr := copyFile.Chmod(0o700)
	closeErr := copyFile.Close()
	srcCloseErr := src.Close()

	return errors.Join(copyErr, chmodErr, closeErr, srcCloseErr)
}

func codesignWorker(ctx context.Context, dir string) error {
	cmd := exec.CommandContext(ctx, "/usr/bin/codesign", "--force", "--sign", "-", "--entitlements", "entitlements.plist", "worker")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("codesign the worker copy: %w: %s", err, strings.TrimSpace(string(out)))
	}

	return nil
}

// installSignedWorker moves the completed signing directory into place in
// one rename, so no concurrent server can use a half-written cache entry. A
// corrupt or legacy entry is removed only after validation rejects it; one
// that another server finished first is used instead.
func installSignedWorker(ctx context.Context, work, signedDir, signed string) error {
	var installErr error
	for range 2 {
		installErr = os.Rename(work, signedDir)
		if installErr == nil {
			return nil
		}

		if validCachedWorker(ctx, signedDir, signed) {
			return nil
		}
		if err := os.RemoveAll(signedDir); err != nil {
			return err
		}
	}

	return fmt.Errorf("install the signed worker copy: %w", installErr)
}
