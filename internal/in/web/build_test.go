package web_test

import (
	"errors"
	"fmt"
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
	dist := buildWeb(t, "echo new > build/web/index.html", map[string]string{"app/build/web/stale.js": "left by an earlier build"})

	if _, err := os.Stat(filepath.Join(dist, "index.html")); err != nil {
		t.Fatalf("the new build's index.html: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dist, "stale.js")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the earlier build's stale.js was embedded: %v", err)
	}
}

// TestBuildWeb_keepsThePluginsFixedPaths: content hashing renames every
// asset, but flutter_soloud's init_soloud.js, which index.html loads, loads
// its engine and worker by fixed name, and record_web loads its worklet by
// fixed path. The embedded build serves each of them at that path too, and
// keeps the hashed name the asset manifest gives; no other file gets a
// second name.
func TestBuildWeb_keepsThePluginsFixedPaths(t *testing.T) {
	fixed := []string{
		"assets/packages/flutter_soloud/web/init_soloud.js",
		"assets/packages/flutter_soloud/web/libflutter_soloud_plugin.js",
		"assets/packages/flutter_soloud/web/libflutter_soloud_plugin.wasm",
		"assets/packages/flutter_soloud/web/libflutter_soloud_plugin_mt.js",
		"assets/packages/flutter_soloud/web/libflutter_soloud_plugin_mt.wasm",
		"assets/packages/flutter_soloud/web/worker.dart.js",
		"assets/packages/record_web/assets/js/record.worklet.js",
	}

	hashed := func(name string) string {
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)

		return stem + "." + fmt.Sprintf("%08x", len(name)) + ext
	}

	var writes strings.Builder
	for _, name := range append(fixed, "main.dart.js") {
		fmt.Fprintf(&writes, "mkdir -p build/web/%s && echo %s > build/web/%s\n", filepath.Dir(name), filepath.Base(name), hashed(name))
	}

	dist := buildWeb(t, writes.String(), nil)

	for _, name := range fixed {
		for _, served := range []string{name, hashed(name)} {
			got, err := os.ReadFile(filepath.Join(dist, served))
			if err != nil || string(got) != filepath.Base(name)+"\n" {
				t.Errorf("%s holds %q (%v), want the build's %s", served, got, err, filepath.Base(name))
			}
		}
	}

	if _, err := os.Stat(filepath.Join(dist, "main.dart.js")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the entrypoint got a name without its hash: %v", err)
	}
}

// buildWeb runs scripts/build-web.sh in a new checkout holding files, with
// a stand-in for flutter whose build runs build in app/, and returns the
// embed directory.
func buildWeb(t *testing.T, build string, files map[string]string) string {
	t.Helper()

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

	write(filepath.Join(bin, "flutter"), "#!/bin/sh\nif [ \"$1\" = build ]; then mkdir -p build/web\n"+build+"\nfi\n", 0o755)
	write(filepath.Join(repo, "internal/in/web/dist/not-built/index.html"), "not built", 0o644)

	if err := os.MkdirAll(filepath.Join(repo, "app"), 0o755); err != nil {
		t.Fatal(err)
	}

	for path, content := range files {
		write(filepath.Join(repo, path), content, 0o644)
	}

	run("git", "init", "-q")
	run("sh", script)

	return filepath.Join(repo, "internal/in/web/dist/web")
}
