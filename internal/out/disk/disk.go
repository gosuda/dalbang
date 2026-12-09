// Package disk measures the disk that holds a directory with the operating
// system's file system statistics: statfs or statvfs on Unix systems, and
// GetDiskFreeSpaceEx on Windows.
package disk

import "gosuda.org/dalbang/internal/port"

// Dir is a directory whose disk Space measures. Free counts only the bytes
// the server's user may write, so blocks a file system keeps for root do
// not count.
type Dir string

var _ port.DiskMeter = Dir("")
