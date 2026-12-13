//go:build linux || darwin

package gvx

import (
	"context"
	"net"
	"path/filepath"
	"sync"
	"testing"

	"z.gfire.dev/gvx/pkg/gvx/control"
)

// serveControl serves handler as a worker's control server that grants
// capability, and returns a client connected to it.
func serveControl(t *testing.T, capability string, handler control.Handler) *control.Client {
	t.Helper()

	sock := filepath.Join(shortDir(t), "control.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	server := control.NewServer(ln, control.ServerConfig{Capabilities: []string{capability}, Handler: handler})

	var serving sync.WaitGroup

	serving.Go(func() { _ = server.Serve(context.WithoutCancel(t.Context())) })
	t.Cleanup(func() {
		_ = server.Close()
		serving.Wait()
	})

	client, err := control.Dial(t.Context(), control.DialOptions{Endpoint: sock, ClientName: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	return client
}
