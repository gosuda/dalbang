package disk

import (
	"fmt"

	"golang.org/x/sys/windows"

	"gosuda.org/dalbang/internal/port"
)

// Space takes the bytes free to the calling user, which honour its disk
// quota, as Free.
func (d Dir) Space() (port.DiskSpace, error) {
	dir, err := windows.UTF16PtrFromString(string(d))
	if err != nil {
		return port.DiskSpace{}, fmt.Errorf("disk of %s: %w", d, err)
	}

	var free, total, freeOnDisk uint64
	if err := windows.GetDiskFreeSpaceEx(dir, &free, &total, &freeOnDisk); err != nil {
		return port.DiskSpace{}, fmt.Errorf("disk of %s: %w", d, err)
	}

	return port.DiskSpace{Free: free, Total: total}, nil
}
