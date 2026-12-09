package disk_test

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/out/disk"
)

// TestDir_spaceMatchesDf: Space measures the disk of the directory it
// names, as df does: the same size and bytes free to the user, within the
// slack a busy disk needs, since a ZFS dataset's size moves with its free
// space.
func TestDir_spaceMatchesDf(t *testing.T) {
	dir := t.TempDir()

	got, err := disk.Dir(dir).Space()
	if err != nil {
		t.Fatalf("Space: %v", err)
	}

	out, err := exec.CommandContext(t.Context(), "df", "--block-size=1", "--output=size,avail", dir).Output()
	if err != nil {
		t.Fatalf("df: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	size, sizeErr := strconv.ParseUint(fields[0], 10, 64)
	avail, availErr := strconv.ParseUint(fields[1], 10, 64)

	if sizeErr != nil || availErr != nil {
		t.Fatalf("df printed %q", out)
	}

	const slack = 64 << 20
	if max(got.Total, size)-min(got.Total, size) > slack || max(got.Free, avail)-min(got.Free, avail) > slack {
		t.Errorf("Space = %+v, want the %d bytes and %d free df reports", got, size, avail)
	}
}

// TestDir_spaceOfMissingDir: a directory that does not exist fails, rather
// than measuring as an empty disk.
func TestDir_spaceOfMissingDir(t *testing.T) {
	if got, err := disk.Dir(filepath.Join(t.TempDir(), "missing")).Space(); err == nil {
		t.Errorf("Space of a missing directory = %+v, want an error", got)
	}
}
