//go:build netbsd || solaris

package disk

import (
	"fmt"

	"golang.org/x/sys/unix"

	"gosuda.org/dalbang/internal/port"
)

func (d Dir) Space() (port.DiskSpace, error) {
	var st unix.Statvfs_t
	if err := unix.Statvfs(string(d), &st); err != nil {
		return port.DiskSpace{}, fmt.Errorf("statvfs %s: %w", d, err)
	}

	return spaceOf(&st), nil
}

// spaceOf counts blocks in Frsize, the unit statvfs gives block counts in. Free is the blocks available to
// the server's user, not the free ones, which count root's reserve too.
func spaceOf(st *unix.Statvfs_t) port.DiskSpace {
	unit := st.Frsize

	return port.DiskSpace{Free: st.Bavail * unit, Total: st.Blocks * unit}
}
