//go:build !linux

package main

import (
	"strings"
	"testing"
)

// TestConfig_computersNeedLinux: off Linux a configured image stops the start
// instead of leaving the operator with a server that runs no computers.
func TestConfig_computersNeedLinux(t *testing.T) {
	_, err := config{DataDir: t.TempDir(), Computers: computers{Image: "/srv/desktop.oci.tar", Platform: "kvm"}}.computers(nil)
	if err == nil || !strings.Contains(err.Error(), "Linux only") {
		t.Errorf("computers with an image off Linux: %v, want the Linux-only error", err)
	}

	if off, err := (config{DataDir: t.TempDir()}).computers(nil); err != nil || off.Host != nil {
		t.Errorf("computers without an image = %+v, %v; want none", off, err)
	}
}
