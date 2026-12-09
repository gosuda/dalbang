package disk

import (
	"fmt"

	"golang.org/x/sys/unix"

	"gosuda.org/dalbang/internal/port"
)

func (d Dir) Space() (port.DiskSpace, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(string(d), &st); err != nil {
		return port.DiskSpace{}, fmt.Errorf("statfs %s: %w", d, err)
	}

	return spaceOf(&st), nil
}

// spaceOf counts blocks in Bsize, the unit macOS's statfs gives
// block counts in. Free is Bavail, the blocks
// the server's user may write, not Bfree, which counts root's reserve too.
func spaceOf(st *unix.Statfs_t) port.DiskSpace {
	unit := uint64(st.Bsize)

	return port.DiskSpace{Free: st.Bavail * unit, Total: st.Blocks * unit}
}
