//go:build linux || darwin

package gvx

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"filippo.io/age"

	"gosuda.org/dalbang/internal/port"
)

// StoreBundle lets the external tests save a bundle without a guest.
var StoreBundle = storeBundle

// WorkerEnv lets the external tests check what reaches a worker.
var WorkerEnv = workerEnv

// WatchParentDeath lets the external tests run the worker's parent watch in a helper.
var WatchParentDeath = watchParentDeath

// SandboxConfig lets the external tests check the gvx config of a worker.
var SandboxConfig = sandboxConfig

// SetLaunch makes h start its computers with launch instead of Start. gvx
// opens the platform before the image, so no real worker can be held at
// start long enough for a test to race a second start against it.
func (h *Host) SetLaunch(launch func(context.Context, Config) (*Computer, error)) { h.launch = launch }

// OnExit is what the worker of c runs once it has exited.
func (c Config) OnExit() func() { return c.onExit }

// SetOnExit makes onExit what the worker of c runs once it has exited.
func (c *Config) SetOnExit(onExit func()) { c.onExit = onExit }

// LogOutput feeds writes to the logger of a worker's output, then ends it.
func LogOutput(log *slog.Logger, writes ...string) {
	o := &outputLog{log: log}
	for _, w := range writes {
		_, _ = o.Write([]byte(w))
	}

	o.flush(context.Background())
}

// Sealer seals checkpoints to one age identity, as the app's sealer of an
// account does.
type Sealer struct{ id *age.HybridIdentity }

// NewSealer returns a sealer with a fresh identity: another account's key.
func NewSealer(t *testing.T) Sealer {
	t.Helper()

	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatalf("GenerateHybridIdentity: %v", err)
	}

	return Sealer{id}
}

func (s Sealer) Seal(dst io.Writer) (io.WriteCloser, error) {
	return age.Encrypt(dst, s.id.Recipient())
}
func (s Sealer) Open(src io.Reader) (io.Reader, error) { return age.Decrypt(src, s.id) }

var _ port.CheckpointSealer = Sealer{}
