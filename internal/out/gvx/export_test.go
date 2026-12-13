//go:build linux || darwin

package gvx

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"testing"

	"filippo.io/age"
	"z.gfire.dev/gvx/pkg/hostlockdown"

	"gosuda.org/dalbang/internal/port"
)

// StoreBundle lets the external tests save a bundle without a guest.
var StoreBundle = storeBundle

// DNSBrokerLockdownHelper runs in a disposable copy of this test binary. It
// connects before applying the same lockdown mode as a NAT worker, proves a
// new Unix-socket connect is closed, then resolves through the existing one.
func DNSBrokerLockdownHelper() {
	ctx := context.Background()
	client, err := dialDNSBroker(ctx, os.Getenv("DALBANG_TEST_DNS_BROKER_SOCKET"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect before lockdown:", err)
		os.Exit(1)
	}

	if _, err := hostlockdown.Apply(hostlockdown.Options{AllowOutboundNet: true}); err != nil {
		fmt.Fprintln(os.Stderr, "apply lockdown:", err)
		os.Exit(1)
	}

	if conn, err := net.Dial("unix", os.Getenv("DALBANG_TEST_DNS_BROKER_BLOCKED")); err == nil {
		_ = conn.Close()
		fmt.Fprintln(os.Stderr, "a new Unix-socket connect succeeded after lockdown")
		os.Exit(1)
	}

	addrs, err := client.lookup(ctx, "localhost")
	if err != nil {
		fmt.Fprintln(os.Stderr, "lookup after lockdown:", err)
		os.Exit(1)
	}
	if !slices.ContainsFunc(addrs, netip.Addr.IsLoopback) {
		fmt.Fprintln(os.Stderr, "localhost resolved to", addrs)
		os.Exit(1)
	}

	os.Exit(0)
}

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
