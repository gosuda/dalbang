//go:build darwin

package gvx_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
)

func TestHost_controlSocketDoesNotGrowWithDataDir(t *testing.T) {
	root := shortDir(t)
	image := filepath.Join(root, "desktop.oci.tar")
	if err := os.WriteFile(image, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	data := filepath.Join(root,
		strings.Repeat("a", 40),
		strings.Repeat("b", 40),
		strings.Repeat("c", 40),
		"computers",
	)
	if len(data) < 100 {
		t.Fatalf("the test data directory has only %d bytes", len(data))
	}

	h, err := gvx.NewHost(gvx.HostConfig{Platform: testPlatform(), Image: image, Dir: data, MemoryBytes: 1 << 30})
	if err != nil {
		t.Fatalf("NewHost() with a data directory longer than a socket path = %v", err)
	}

	var socket, dnsSocket string
	h.SetLaunch(func(_ context.Context, cfg gvx.Config) (*gvx.Computer, error) {
		socket = cfg.ControlSocket
		dnsSocket = cfg.DNSSocket
		cfg.OnExit()()

		return nil, errLaunch
	})

	if _, err := h.Boot(t.Context(), spec(t, "ada")); !errors.Is(err, errLaunch) {
		t.Fatalf("Boot() = %v, want the launch error", err)
	}
	if len(socket) > 100 {
		t.Errorf("the control socket path has %d bytes, over the gvx limit: %q", len(socket), socket)
	}
	if strings.HasPrefix(socket, data) {
		t.Errorf("the control socket path %q still grows with data directory %q", socket, data)
	}
	if len(dnsSocket) > 100 {
		t.Errorf("the DNS socket path has %d bytes, over the gvx limit: %q", len(dnsSocket), dnsSocket)
	}
	if strings.HasPrefix(dnsSocket, data) {
		t.Errorf("the DNS socket path %q still grows with data directory %q", dnsSocket, data)
	}
}
