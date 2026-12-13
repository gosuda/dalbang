//go:build linux || darwin

package gvx_test

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
)

type member struct {
	name     string
	typeflag byte
	body     string
}

func bundleTar(t *testing.T, members ...member) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer

	tw := tar.NewWriter(&buf)
	for _, m := range members {
		hdr := &tar.Header{Name: m.name, Typeflag: m.typeflag, Mode: 0o600, Size: int64(len(m.body))}
		if m.typeflag == tar.TypeSymlink {
			hdr.Linkname, hdr.Size = "/etc/passwd", 0
		}

		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}

		if hdr.Size > 0 {
			if _, err := tw.Write([]byte(m.body)); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	return &buf
}

func fullBundle() []member {
	return []member{
		{"manifest.json", tar.TypeReg, "{}"},
		{"state.img", tar.TypeReg, "state"},
		{"pages.meta", tar.TypeReg, "meta"},
		{"pages.img", tar.TypeReg, "pages"},
	}
}

func TestUnpackBundle_writesTheFourFiles(t *testing.T) {
	dir := t.TempDir()

	if err := gvx.UnpackBundle(bundleTar(t, fullBundle()...), dir); err != nil {
		t.Fatalf("UnpackBundle() = %v", err)
	}

	for _, m := range fullBundle() {
		got, err := os.ReadFile(filepath.Join(dir, m.name))
		if err != nil || string(got) != m.body {
			t.Errorf("%s = %q, %v; want %q", m.name, got, err, m.body)
		}
	}
}

func TestUnpackBundle_refuses(t *testing.T) {
	full := fullBundle()

	tests := []struct {
		name    string
		members []member
	}{
		{"path out of the dir", append(full[:3:3], member{"../pages.img", tar.TypeReg, "x"})},
		{"nested path", append(full[:3:3], member{"sub/pages.img", tar.TypeReg, "x"})},
		{"symlink member", append(full[:3:3], member{"pages.img", tar.TypeSymlink, ""})},
		{"unknown member", append(fullBundle(), member{"extra.bin", tar.TypeReg, "x"})},
		{"duplicate member", append(fullBundle(), member{"state.img", tar.TypeReg, "again"})},
		{"missing member", full[:3:3]},
		{"empty archive", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "bundle")

			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}

			if err := gvx.UnpackBundle(bundleTar(t, tt.members...), dir); err == nil {
				t.Fatal("UnpackBundle() = nil, want an error")
			}

			if _, err := os.Lstat(filepath.Join(parent, "pages.img")); err == nil {
				t.Fatal("a member was written outside the bundle dir")
			}
		})
	}
}

func TestUnpackBundle_keepsExistingFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.img")

	if err := os.WriteFile(path, []byte("older"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := gvx.UnpackBundle(bundleTar(t, fullBundle()...), dir); err == nil {
		t.Fatal("UnpackBundle() over an existing file = nil, want an error")
	}

	if got, _ := os.ReadFile(path); string(got) != "older" {
		t.Fatalf("existing state.img = %q, want it untouched", got)
	}
}
