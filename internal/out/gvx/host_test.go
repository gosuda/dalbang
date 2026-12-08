//go:build linux

package gvx_test

import (
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/port"
)

// newHost is a host under a fresh directory whose image is an empty file, so
// a worker it starts fails to load it and exits.
func newHost(t *testing.T) (*gvx.Host, string) {
	t.Helper()

	// The control socket path must stay under 100 bytes; t.TempDir can be long.
	dir, err := os.MkdirTemp("", "host")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	image := filepath.Join(dir, "desktop.oci.tar")
	if err := os.WriteFile(image, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	h, err := gvx.NewHost(gvx.HostConfig{Platform: gvx.PlatformKVM, Image: image, Dir: filepath.Join(dir, "c"), MemoryBytes: 1 << 30})
	if err != nil {
		t.Fatalf("NewHost() = %v", err)
	}

	return h, filepath.Join(dir, "c")
}

// saveBundle stores a well-formed bundle in h's checkpoint dir, as a
// successful Checkpoint would.
func saveBundle(t *testing.T, dir string) port.CheckpointRef {
	t.Helper()

	ref, err := gvx.StoreBundle(filepath.Join(dir, "checkpoints"), func(w io.Writer) error {
		_, err := bundleTar(t, fullBundle()...).WriteTo(w)
		return err
	})
	if err != nil {
		t.Fatalf("StoreBundle() = %v", err)
	}

	return ref
}

// files lists every entry under dir that is not a directory.
func files(t *testing.T, dir string) []string {
	t.Helper()

	var found []string

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found = append(found, path)
		}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return found
}

func spec() port.ComputerSpec {
	return port.ComputerSpec{Owner: "ada", ScreenPassword: rand.Text()[:8]}
}

// TestHost_restoreUsesUpTheCheckpoint: a restore that fails still uses its
// ref up, as the port requires, and leaves no bundle, unpacked state or
// socket behind; a second restore of the ref is refused.
func TestHost_restoreUsesUpTheCheckpoint(t *testing.T) {
	h, dir := newHost(t)
	ref := saveBundle(t, dir)

	if _, err := h.Restore(t.Context(), spec(), ref); err == nil {
		t.Fatal("Restore() from an image that does not load succeeded")
	}

	if left := files(t, dir); len(left) != 0 {
		t.Errorf("after the failed restore the host dir holds %q", left)
	}

	if _, err := h.Restore(t.Context(), spec(), ref); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("second Restore() = %v, want the checkpoint gone", err)
	}
}

// TestHost_discardCheckpoint deletes the bundle, and discarding it again
// succeeds.
func TestHost_discardCheckpoint(t *testing.T) {
	h, dir := newHost(t)
	ref := saveBundle(t, dir)

	for range 2 {
		if err := h.DiscardCheckpoint(t.Context(), ref); err != nil {
			t.Fatalf("DiscardCheckpoint() = %v", err)
		}
	}

	if left := files(t, dir); len(left) != 0 {
		t.Errorf("after the discard the host dir holds %q", left)
	}
}

// TestHost_refusesRefsItDidNotMake: a ref comes back from storage, so one
// shaped like a path must not reach a file outside the checkpoints.
func TestHost_refusesRefsItDidNotMake(t *testing.T) {
	h, dir := newHost(t)

	victim := filepath.Join(dir, "victim.tar")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, ref := range []port.CheckpointRef{"", "../victim", "../../c/victim", port.CheckpointRef(strings.Repeat("a", 26))} {
		if err := h.DiscardCheckpoint(t.Context(), ref); err == nil {
			t.Errorf("DiscardCheckpoint(%q) succeeded", ref)
		}

		if _, err := h.Restore(t.Context(), spec(), ref); err == nil {
			t.Errorf("Restore(%q) succeeded", ref)
		}
	}

	if _, err := os.Stat(victim); err != nil {
		t.Errorf("the file outside the checkpoints: %v", err)
	}
}

// TestStoreBundle_failedSaveLeavesNothing: a save that fails midway leaves
// no file a later restore could take for a bundle.
func TestStoreBundle_failedSaveLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	broken := errors.New("stream broke")

	_, err := gvx.StoreBundle(dir, func(w io.Writer) error {
		_, _ = w.Write([]byte("partial"))
		return broken
	})
	if !errors.Is(err, broken) {
		t.Fatalf("StoreBundle() = %v, want the write error", err)
	}

	if left := files(t, dir); len(left) != 0 {
		t.Errorf("the failed save left %q", left)
	}
}

// TestNewHost_refuses a host its workers could not run under, before any
// computer starts.
func TestNewHost_refuses(t *testing.T) {
	dir := t.TempDir()

	image := filepath.Join(dir, "desktop.oci.tar")
	if err := os.WriteFile(image, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	valid := gvx.HostConfig{Platform: gvx.PlatformSystrap, Image: image, Dir: filepath.Join(dir, "c"), MemoryBytes: 1 << 30}

	cases := []struct {
		name   string
		mutate func(*gvx.HostConfig)
	}{
		{"missing image", func(c *gvx.HostConfig) { c.Image = filepath.Join(dir, "missing.oci.tar") }},
		{"unknown platform", func(c *gvx.HostConfig) { c.Platform = "hvf" }},
		{"memory below the gvx minimum", func(c *gvx.HostConfig) { c.MemoryBytes = 1 << 20 }},
		{"socket path too long", func(c *gvx.HostConfig) { c.Dir = filepath.Join("/", strings.Repeat("d", 90)) }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)

			if _, err := gvx.NewHost(cfg); err == nil {
				t.Fatal("NewHost() succeeded")
			}
		})
	}

	if _, err := os.Stat(filepath.Join("/", strings.Repeat("d", 90))); err == nil {
		t.Error("NewHost created the directory of a host it refused")
	}
}
