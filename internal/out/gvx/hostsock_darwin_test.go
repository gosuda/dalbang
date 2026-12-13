//go:build darwin

package gvx_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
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
	assertHostSocket(t, socket, data)
	assertHostSocket(t, dnsSocket, data)
}

func assertHostSocket(t *testing.T, socket, data string) {
	t.Helper()

	if len(socket) > 100 {
		t.Errorf("the socket path has %d bytes, over the gvx limit: %q", len(socket), socket)
	}
	if strings.HasPrefix(socket, data) {
		t.Errorf("the socket path %q still grows with data directory %q", socket, data)
	}
	if dir := filepath.Base(filepath.Dir(socket)); !strings.HasSuffix(dir, strconv.Itoa(os.Getuid())) {
		t.Errorf("the socket directory %q does not separate this uid in shared /tmp", dir)
	}
}
