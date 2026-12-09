// Package disk is a port.DiskMeter for tests, which reports the
// measurement it is given.
package disk

import "gosuda.org/dalbang/internal/port"

// Meter answers Space with Reading, or fails with Err when it is set.
type Meter struct {
	Reading port.DiskSpace
	Err     error
}

var _ port.DiskMeter = (*Meter)(nil)

func (m *Meter) Space() (port.DiskSpace, error) {
	if m.Err != nil {
		return port.DiskSpace{}, m.Err
	}

	return m.Reading, nil
}
