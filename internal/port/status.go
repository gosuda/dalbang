package port

import (
	"context"
	"math/bits"
)

// ServerStatus is what every signed-in client shows about the deployment
// beside its own work.
type ServerStatus struct {
	// Voice says whether the deployment has a speech endpoint configured,
	// which every Voice use case needs.
	Voice Availability
	// Realtime says whether the deployment has a realtime model configured,
	// which a VoiceRealtime conversation needs besides the speech endpoint.
	Realtime Availability
	// Disk is the state of the disk that holds the computers' volumes and
	// checkpoints.
	Disk DiskState
	// Push says whether browsers may subscribe to Web Push, which takes an
	// https origin.
	Push Availability
	// PushKey is the server's VAPID public key (PushKey.Public), set
	// exactly when Push is Available.
	PushKey string
	// Email says whether the server mails the account the status is for.
	Email EmailState
}

// EmailState says what the server does about notification email for one
// account.
type EmailState string

const (
	// EmailAvailable: the operator configured an SMTP relay, and the address
	// of the account is confirmed (Account.EmailConfirmed), so the server
	// mails the attentions no device acknowledged.
	EmailAvailable EmailState = "available"
	// EmailUnconfirmed: the server has a relay and a public origin to link
	// to, and mails the account nothing until its holder confirms the
	// address with the link the server mails to it.
	EmailUnconfirmed EmailState = "unconfirmed"
	// EmailUnavailable: the server mails the account nothing, and has no
	// way to confirm its address: it has no relay, or the address is
	// unconfirmed and there is no public origin to link to.
	EmailUnavailable EmailState = "unavailable"
)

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
	// DiskNearlyFull: free space is below DiskLowBytes or a tenth of the
	// disk, so a checkpoint or a first wake may fail.
	DiskNearlyFull DiskState = "nearly_full"
)

// A hibernate writes a checkpoint of up to 1.5 times the computer's memory,
// 4.5 GiB at the 3 GiB the boot spike allows (docs/spikes.md), so less free
// space than two of those may fail the next one.
const DiskLowBytes = 10 << 30

// DiskSpace is the size of a disk and the part of it the server may still
// write, in bytes.
type DiskSpace struct {
	Free, Total uint64
}

// State is DiskNearlyFull when Free is below DiskLowBytes or below a tenth
// of Total. The tenth is compared in 128 bits, so it is exact at any size.
func (s DiskSpace) State() DiskState {
	hi, tenfold := bits.Mul64(s.Free, 10)
	if s.Free < DiskLowBytes || hi == 0 && tenfold < s.Total {
		return DiskNearlyFull
	}

	return DiskOK
}

// DiskMeter measures the disk that holds the server's data directory, and
// with it the computers' volumes and checkpoints.
type DiskMeter interface {
	Space() (DiskSpace, error)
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
