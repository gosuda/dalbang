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

// spaceOf counts blocks in F_bsize, the unit OpenBSD's statfs gives block
// counts in. F_bavail goes negative once root's reserve is in use, which
// leaves nothing free. Free is the blocks available to
// the server's user, not the free ones, which count root's reserve too.
func spaceOf(st *unix.Statfs_t) port.DiskSpace {
	unit := uint64(st.F_bsize)

	return port.DiskSpace{Free: uint64(max(st.F_bavail, 0)) * unit, Total: st.F_blocks * unit}
}
