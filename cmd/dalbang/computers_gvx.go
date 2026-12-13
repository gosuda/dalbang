//go:build linux || darwin

package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/out/rfb"
)

// computerMemory caps each guest. Chromium open on the desktop took at most
// 1.9 GB RSS in the Wave 0 spikes (docs/spikes.md), which this leaves room
// above.
const computerMemory = 6 << 30

// platformCommands holds the worker that serve starts for each computer.
func platformCommands() map[string]func(args []string) error {
	return map[string]func(args []string) error{gvx.WorkerCommand: workerCommand}
}

// workerCommand runs one computer for serve, which sends its config on
// stdin. It takes no context: gvx locks the whole process down, so the
// worker owns it, its signals included.
func workerCommand(args []string) error {
	if len(args) > 0 {
		return errors.New("takes no arguments; it reads its config on stdin")
	}

	return gvx.RunWorker(os.Stdin, os.Stderr)
}

// computers is the computer backend of c: none without computers.image, and
// otherwise a gvx host under the data directory whose workers log to log.
func (c config) computers(log *slog.Logger) (app.Computers, error) {
	if c.Computers.Image == "" {
		return app.Computers{}, nil
	}

	host, err := gvx.NewHost(c.hostConfig(log))
	if err != nil {
		return app.Computers{}, fmt.Errorf("computers: %w", err)
	}

	return app.Computers{Host: host, Screens: rfb.Dialer{}}, nil
}

// hostConfig is the gvx host config of c's computers.
func (c config) hostConfig(log *slog.Logger) gvx.HostConfig {
	return gvx.HostConfig{
		Platform:    gvx.Platform(c.Computers.Platform),
		Image:       c.Computers.Image,
		Dir:         filepath.Join(c.DataDir, "computers"),
		MemoryBytes: computerMemory,
		LAN:         c.Computers.lan,
		Log:         log,
	}
}
