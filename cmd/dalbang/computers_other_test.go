//go:build !linux && !darwin

package main

import (
	"strings"
	"testing"
)

// TestConfig_computersNeedASupportedOS: off Linux and macOS a configured image
// stops the start instead of leaving the operator with a server that runs no computers.
func TestConfig_computersNeedASupportedOS(t *testing.T) {
	_, err := config{DataDir: t.TempDir(), Computers: computers{Image: "/srv/desktop.oci.tar", Platform: "kvm"}}.computers(nil)
	if err == nil || !strings.Contains(err.Error(), "Linux and macOS only") {
		t.Errorf("computers with an image off Linux and macOS: %v, want the supported-OS error", err)
	}

	if off, err := (config{DataDir: t.TempDir()}).computers(nil); err != nil || off.Host != nil {
		t.Errorf("computers without an image = %+v, %v; want none", off, err)
	}
}
