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
	"strconv"
	"strings"
	"syscall"
	"time"
)

const workerParentPIDEnv = "DALBANG_COMPUTER_PARENT_PID"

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
		return signed, nil
	}

	if err := signWorkerCopy(ctx, exe, signed, dir); err != nil {
		return "", err
	}

	return signed, nil
}

func validCachedWorker(ctx context.Context, dir, signed string) bool {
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

	return bytes.Contains(out, []byte("<key>com.apple.security.hypervisor</key><true/>"))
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

	return installSignedWorker(filepath.Join(work, "worker"), signed)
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

func installSignedWorker(copyPath, signed string) error {
	signedDir := filepath.Dir(signed)
	if err := os.Mkdir(signedDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := privateDir(signedDir); err != nil {
		return err
	}

	return os.Rename(copyPath, signed)
}
