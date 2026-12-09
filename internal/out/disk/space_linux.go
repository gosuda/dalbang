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

	space, err := spaceOf(&st)
	if err != nil {
		return port.DiskSpace{}, fmt.Errorf("statfs %s: %w", d, err)
	}

	return space, nil
}

// spaceOf counts blocks in Frsize, the unit statfs gives block counts in;
// Bsize is only the preferred size of a write. Free is Bavail, the blocks
// the server's user may write, not Bfree, which counts root's reserve too.
func spaceOf(st *unix.Statfs_t) (port.DiskSpace, error) {
	if st.Frsize <= 0 {
		return port.DiskSpace{}, fmt.Errorf("block count unit %d is not positive", st.Frsize)
	}

	unit := uint64(st.Frsize)

	return port.DiskSpace{Free: st.Bavail * unit, Total: st.Blocks * unit}, nil
}
