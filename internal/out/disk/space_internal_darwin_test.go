package disk

import (
	"testing"

	"golang.org/x/sys/unix"

	"gosuda.org/dalbang/internal/port"
)

// TestSpaceOf: Free is the blocks available to the user, not the free
// blocks root may still use, and both counts are in the block-count unit,
// not the preferred write size.
func TestSpaceOf_availableBlocksInTheirUnit(t *testing.T) {
	st := unix.Statfs_t{Blocks: 100, Bfree: 50, Bavail: 40, Bsize: 1024, Iosize: 4096}

	if got, want := spaceOf(&st), (port.DiskSpace{Free: 40 * 1024, Total: 100 * 1024}); got != want {
		t.Errorf("spaceOf(%+v) = %+v, want %+v", st, got, want)
	}
}
