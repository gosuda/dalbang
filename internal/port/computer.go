package port

import (
	"context"
	"io"
)

// The guest ports the desktop serves on its loopback: Xvnc's RFB on display
// :1, and the Chrome DevTools Protocol of the browser wrapper the boot
// installs.
const (
	GuestScreenPort  uint16 = 5901
	GuestBrowserPort uint16 = 9222
)

// GuestBrowserCommand is the browser wrapper the boot installs: run as the
// desktop user, it opens the browser on the desktop with its DevTools on
// GuestBrowserPort, or hands its arguments to the browser already open.
const GuestBrowserCommand = "/usr/local/bin/chromium"

// CheckpointRef names a computer's saved state for ComputerHost.Restore.
// Storage keeps it and the app passes it back; like the IDs, it is opaque:
// store and compare it, never parse it.
type CheckpointRef string

// ComputerSpec says whose computer to start and how its screen is locked.
type ComputerSpec struct {
	// Owner names the account whose volumes the computer mounts at
	// /home/ubuntu and /workspace. The first boot creates them.
	Owner AccountID
	// ScreenPassword is the VNC Authentication password of the guest's RFB
	// server for this start: 6 to 8 bytes of printable ASCII without spaces,
	// since the protocol keys DES with the first eight. Only the screen
	// relay uses it, so a fresh one per start leaves nothing to store.
	ScreenPassword string
	// Checkpoints seals the computer's checkpoints with the owner's key. A
	// host refuses a start without it, so no checkpoint is ever written in
	// plaintext.
	Checkpoints CheckpointSealer
	// Policy is the owner's team policy when the computer starts, or
	// DefaultTeamPolicy for an account in no team. The computer runs under
	// it until it ends: its guest connections open only where
	// Policy.Network admits them, and its guest UDP reaches only the
	// sandbox's own resolver.
	Policy TeamPolicy
}

// ComputerHost starts computers, implemented by internal/out/gvx and the
// in-process fake. The app runs at most one computer per owner; the host
// refuses to start a second one beside a running one.
type ComputerHost interface {
	// Boot starts spec.Owner's computer cold from its volumes, with a fresh
	// root filesystem. ctx bounds only the start: the computer runs until
	// Stop, Checkpoint or its own end.
	Boot(ctx context.Context, spec ComputerSpec) (Computer, error)

	// Restore resumes spec.Owner's computer from ref, with the windows and
	// processes it had when saved. ctx bounds only the start, as for Boot.
	// Restore uses ref up, whether the restore succeeds or not: once a
	// restored computer runs, its volumes move past the saved state, so the
	// state must never be restored again. The host frees it once the
	// computer no longer reads it.
	Restore(ctx context.Context, spec ComputerSpec, ref CheckpointRef) (Computer, error)

	// DiscardCheckpoint deletes the saved state of a ref that will not be
	// restored, as when a Hibernated computer is reset or destroyed.
	// Discarding a ref that is gone already, used up by Restore included,
	// succeeds.
	DiscardCheckpoint(ctx context.Context, ref CheckpointRef) error

	// DestroyVolumes deletes owner's volumes, the files under /home/ubuntu
	// and /workspace, for good; the next Boot creates empty ones. It fails
	// while owner's computer runs, and destroying volumes that are gone
	// already succeeds.
	DestroyVolumes(ctx context.Context, owner AccountID) error
}

// GuestDialer reaches TCP services on a running computer's loopback.
type GuestDialer interface {
	// DialGuest opens a TCP connection to port on the guest's loopback. ctx
	// bounds only the dial; the connection lasts until Close or the end of
	// the computer.
	DialGuest(ctx context.Context, port uint16) (io.ReadWriteCloser, error)
}

// GuestAccess runs commands in a running computer and reaches its services.
type GuestAccess interface {
	GuestDialer

	// Exec runs spec in the guest and returns its exit status. When ctx
	// ends first, the command is killed and Exec fails with the cause of ctx.
	Exec(ctx context.Context, spec ExecSpec) (int, error)

	// Import unpacks the tar archive read from archive into spec.Dir, which
	// must exist, and gives each file and folder of it to spec.User. A folder
	// that a path of the archive needs but the archive does not hold is made
	// root's. archive must end: Import reads it to its end.
	Import(ctx context.Context, spec ImportSpec, archive io.Reader) error
}

// Computer is one running computer. Its methods are safe for concurrent use.
type Computer interface {
	GuestAccess

	// Checkpoint saves the computer's whole state and, when the save
	// succeeds, ends the computer. The save ends every connection from
	// DialGuest. It fails while an Exec runs, and the backend can refuse it
	// for reasons of its own, such as the guest's recently closed network
	// connections. Call Stop
	// afterwards either way, to release the computer or to end it.
	Checkpoint(ctx context.Context) (CheckpointRef, error)

	// Stop ends the computer without saving it: the guest gets a grace
	// period to shut down, then is killed, and so is the computer when ctx
	// ends first. Stopping an ended computer releases what it held and
	// succeeds.
	Stop(ctx context.Context) error

	// Memory measures what the computer takes from the host now.
	Memory() (MemoryUsage, error)

	// Done is closed once the computer has ended.
	Done() <-chan struct{}

	// Err is why the computer ended: nil while it runs and when it ended
	// after a call to Stop or Checkpoint, and the cause when it ended by
	// itself, such as a crash, the memory cap or the guest's init exiting.
	Err() error
}

// ExecSpec is one guest command. A command still running blocks Checkpoint,
// so to leave a program running, start it through a launcher that exits, such
// as "setsid -f".
type ExecSpec struct {
	Argv []string
	// User is a user name or uid. Empty means the desktop user, ubuntu, which
	// holds no capabilities and cannot read root's files, the screen password
	// among them.
	User string
	// Env holds KEY=VALUE pairs over the guest's environment.
	Env []string
	// Secrets are command variables the command gets in its environment
	// after Env, as Environ joins them.
	Secrets []SecretVar
	WorkDir string
	// Stdin is what the command reads on its standard input; nil gives it
	// an empty one. Once the command has exited, or been killed, Exec
	// closes Stdin, whose Close must end a Read of it under way, and
	// returns once Stdin is no longer read, so what a command leaves unread
	// stays in Stdin.
	Stdin io.ReadCloser
	// Stdout and Stderr receive the command's output; nil discards it.
	Stdout, Stderr io.Writer
}

// ImportSpec is where an archive unpacks in the guest, and whose its files
// become.
type ImportSpec struct {
	Dir string
	// User is a user name or uid. Empty means the desktop user, as for
	// ExecSpec.
	User string
}

// MemoryUsage is the memory of a computer's host processes, in bytes. RSS
// counts a page in every process that maps it; PSS splits each shared page
// among the processes that map it, so its sum counts the page once.
type MemoryUsage struct {
	RSS int64
	PSS int64
}
