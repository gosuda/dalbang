package port_test

import (
	"math"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestDiskSpace_state: each rule trips on its own, one byte past its
// boundary and not at it, and a disk too large for ten times its free space
// to fit in 64 bits is still judged by its tenth.
func TestDiskSpace_state(t *testing.T) {
	const gib = 1 << 30

	cases := []struct {
		name        string
		free, total uint64
		want        port.DiskState
	}{
		{"both rules met exactly", 10 * gib, 100 * gib, port.DiskOK},
		{"a byte under 10 GiB on a small disk", 10*gib - 1, 20 * gib, port.DiskNearlyFull},
		{"a tenth exactly", 20 * gib, 200 * gib, port.DiskOK},
		{"a byte short of a tenth", 20 * gib, 200*gib + 10, port.DiskNearlyFull},
		{"an empty report", 0, 0, port.DiskNearlyFull},
		{"2^61 free of 2^64-1", 1 << 61, math.MaxUint64, port.DiskOK},
		{"2^60 free of 2^64-1", 1 << 60, math.MaxUint64, port.DiskNearlyFull},
	}

	for _, tc := range cases {
		if got := (port.DiskSpace{Free: tc.free, Total: tc.total}).State(); got != tc.want {
			t.Errorf("%s: State of %d free of %d = %q, want %q", tc.name, tc.free, tc.total, got, tc.want)
		}
	}
}
