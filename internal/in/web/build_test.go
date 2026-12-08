package web_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuildWeb_embedsOnlyTheNewBuild: scripts/build-web.sh copies to the
// embed directory only what this build wrote, not a file an earlier build
// left in app/build/web. A stand-in for flutter writes the build.
func TestBuildWeb_embedsOnlyTheNewBuild(t *testing.T) {
	script, err := filepath.Abs("../../../scripts/build-web.sh")
	if err != nil {
		t.Fatal(err)
	}

	repo := t.TempDir()
	bin := t.TempDir()

	// The script finds its checkout through git, which must not see the
	// variables a hook running the tests sets for this checkout.
	env := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "PATH=") && !strings.HasPrefix(kv, "HOME=") {
			env = append(env, kv)
		}
	}

	run := func(name string, args ...string) {
		t.Helper()

		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir, cmd.Env = repo, env

		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}

	write := func(path, content string, mode fs.FileMode) {
		t.Helper()

		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}

	write(filepath.Join(bin, "flutter"), "#!/bin/sh\nif [ \"$1\" = build ]; then mkdir -p build/web && echo new > build/web/index.html; fi\n", 0o755)
	write(filepath.Join(repo, "app/build/web/stale.js"), "left by an earlier build", 0o644)
	write(filepath.Join(repo, "internal/in/web/dist/not-built/index.html"), "not built", 0o644)

	run("git", "init", "-q")
	run("sh", script)

	dist := filepath.Join(repo, "internal/in/web/dist/web")
	if _, err := os.Stat(filepath.Join(dist, "index.html")); err != nil {
		t.Fatalf("the new build's index.html: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dist, "stale.js")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the earlier build's stale.js was embedded: %v", err)
	}
}
