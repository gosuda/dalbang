package port

import "context"

// ServerStatus is what every signed-in client shows about the deployment
// beside its own work.
type ServerStatus struct {
	// Voice says whether the deployment has a speech endpoint configured.
	Voice Availability
	// Disk is the state of the disk that holds the computers' volumes and
	// checkpoints.
	Disk DiskState
}

// Availability says whether a deployment capability can serve.
type Availability string

const (
	Available   Availability = "available"
	Unavailable Availability = "unavailable"
)

// DiskState is how full the computers' disk is.
type DiskState string

const (
	DiskOK DiskState = "ok"
	// DiskNearlyFull: free space is below DiskLowBytes or DiskLowFraction of
	// the disk, so a checkpoint or a first wake may fail.
	DiskNearlyFull DiskState = "nearly_full"
)

// A hibernate writes a checkpoint of up to 1.5 times the computer's memory,
// 4.5 GiB at the 3 GiB the boot spike allows (docs/spikes.md), so less free
// space than two of those may fail the next one.
const (
	DiskLowBytes    = 10 << 30
	DiskLowFraction = 0.10
)

// DiskStateOf returns the state of a disk with free of total bytes free.
func DiskStateOf(free, total uint64) DiskState {
	if free < DiskLowBytes || float64(free) < DiskLowFraction*float64(total) {
		return DiskNearlyFull
	}

	return DiskOK
}

// Deployment is what clients learn about the deployment itself.
type Deployment interface {
	// SetupClaimed reports whether the instance has its first admin. A
	// client that finds it unclaimed shows the first-run screen, which takes
	// the setup token from the operator log. It needs no session.
	SetupClaimed(ctx context.Context) (bool, error)

	// ServerStatus returns the deployment's status for p's clients.
	ServerStatus(ctx context.Context, p Principal) (ServerStatus, error)
}
