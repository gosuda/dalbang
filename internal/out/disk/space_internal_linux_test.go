package disk

import (
	"testing"

	"golang.org/x/sys/unix"

	"gosuda.org/dalbang/internal/port"
)

// TestSpaceOf: Free is the blocks available to the user, not the free
// blocks root may still use, and both counts are in the block-count unit,
// not the preferred write size. A unit that is not positive is refused
// rather than read as a huge or empty disk.
func TestSpaceOf_availableBlocksInTheirUnit(t *testing.T) {
	st := unix.Statfs_t{Blocks: 100, Bfree: 50, Bavail: 40, Bsize: 4096, Frsize: 1024}

	if got, err := spaceOf(&st); err != nil || got != (port.DiskSpace{Free: 40 * 1024, Total: 100 * 1024}) {
		t.Errorf("spaceOf(%+v) = %+v, %v; want 40 KiB free of 100 KiB", st, got, err)
	}

	for _, unit := range []int64{0, -1024} {
		st.Frsize = unit
		if got, err := spaceOf(&st); err == nil {
			t.Errorf("spaceOf with Frsize %d = %+v, want an error", unit, got)
		}
	}
}
