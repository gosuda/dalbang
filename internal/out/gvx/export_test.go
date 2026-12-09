//go:build linux

package gvx

import (
	"context"
	"log/slog"
)

// TreeMemory lets the external tests walk a fake procfs.
var TreeMemory = treeMemory

// StoreBundle lets the external tests save a bundle without a guest.
var StoreBundle = storeBundle

// WorkerEnv lets the external tests check what reaches a worker.
var WorkerEnv = workerEnv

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
