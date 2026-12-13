//go:build linux || darwin

package gvx

import (
	"archive/tar"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gosuda.org/dalbang/internal/port"
)

// A saved bundle is the file <ref>.tar in the checkpoint dir, where ref is a
// rand.Text: 26 characters of the base32 alphabet. A save in progress is a
// file named savePrefix plus a random suffix there.
const (
	refLength    = 26
	refAlphabet  = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	bundleSuffix = ".tar"
	savePrefix   = ".save-"
)

// bundleFiles are the members of a gvx checkpoint bundle, all of which
// Restore needs.
var bundleFiles = [...]string{"manifest.json", "state.img", "pages.meta", "pages.img"}

// UnpackBundle writes the checkpoint bundle that Checkpoint produced into
// dir, which must exist and must not hold the bundle's files yet. The bundle
// comes from a sandboxed process, so anything but the four plain files of a
// bundle, each once, is refused.
func UnpackBundle(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("gvx: unpack bundle: %w", err)
	}
	defer root.Close()

	seen, err := unpackMembers(tar.NewReader(r), root)
	if err != nil {
		return fmt.Errorf("gvx: unpack bundle: %w", err)
	}

	for _, name := range bundleFiles {
		if !slices.Contains(seen, name) {
			return fmt.Errorf("gvx: unpack bundle: %s is missing", name)
		}
	}

	return nil
}

// unpackMembers writes each member of tr into root and returns their names.
func unpackMembers(tr *tar.Reader, root *os.Root) ([]string, error) {
	var seen []string

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return seen, nil
		}

		if err != nil {
			return nil, err
		}

		if hdr.Typeflag != tar.TypeReg || !slices.Contains(bundleFiles[:], hdr.Name) || slices.Contains(seen, hdr.Name) {
			return nil, fmt.Errorf("unexpected member %q (type %q)", hdr.Name, hdr.Typeflag)
		}

		seen = append(seen, hdr.Name)

		if err := writeMember(root, hdr.Name, tr); err != nil {
			return nil, fmt.Errorf("%s: %w", hdr.Name, err)
		}
	}
}

func writeMember(root *os.Root, name string, r io.Reader) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}

	_, copyErr := io.Copy(f, r)

	return errors.Join(copyErr, f.Close())
}

// storeBundle saves what write writes as a new bundle in dir and returns its
// ref. The bundle appears under its ref only once write and the flush to disk
// succeeded, so a failed save leaves nothing behind.
func storeBundle(dir string, write func(io.Writer) error) (port.CheckpointRef, error) {
	f, err := os.CreateTemp(dir, savePrefix+"*")
	if err != nil {
		return "", err
	}

	if err := errors.Join(write(f), f.Sync(), f.Close()); err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}

	ref := port.CheckpointRef(rand.Text())

	if err := os.Rename(f.Name(), filepath.Join(dir, string(ref)+bundleSuffix)); err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}

	return ref, nil
}

// bundleName is the file name of ref's bundle. Storage hands refs back, so
// one that storeBundle could not have made is refused rather than joined into
// a path.
func bundleName(ref port.CheckpointRef) (string, error) {
	if len(ref) != refLength || strings.ContainsFunc(string(ref), func(r rune) bool { return !strings.ContainsRune(refAlphabet, r) }) {
		return "", fmt.Errorf("gvx: %q is not a checkpoint ref of this host", ref)
	}

	return string(ref) + bundleSuffix, nil
}
