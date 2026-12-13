//go:build !linux && !darwin

package main

import (
	"fmt"
	"log/slog"
	"runtime"

	"gosuda.org/dalbang/internal/app"
)

// platformCommands is empty: computers and their workers run on Linux and macOS only.
func platformCommands() map[string]func(args []string) error {
	return map[string]func(args []string) error{}
}

// computers refuses computers.image, since the gvx backends that run
// computers exist on Linux and macOS only; without it serve runs no computers.
func (c config) computers(*slog.Logger) (app.Computers, error) {
	if c.Computers.Image != "" {
		return app.Computers{}, fmt.Errorf("computers.image (%s) is set, but computers run on Linux and macOS only, not on %s",
			envName("computers.image"), runtime.GOOS)
	}

	return app.Computers{}, nil
}
