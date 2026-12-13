//go:build linux || darwin

package gvx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"z.gfire.dev/gvx/pkg/gvx/control"
)

// checkpointServer is a worker's control server whose checkpoint stream is
// bundle.
type checkpointServer struct {
	bundle []byte
}

func (s checkpointServer) HandleStream(ctx context.Context, stream *control.Stream, req control.RequestEnvelope, _ []int) error {
	if req.Method != control.MethodCheckpointStream {
		return control.NewErrorf(control.CodeUnsupported, "method %q", req.Method)
	}

	if err := stream.SendResponse(control.CheckpointStreamResponse{}); err != nil {
		return err
	}

	if err := stream.WriteData(ctx, control.ChannelGeneric, s.bundle, false); err != nil {
		return err
	}

	return stream.CloseChannel(control.ChannelGeneric)
}

func (checkpointServer) HandleLegacyCheckpoint(context.Context, control.LegacyCheckpointRequest) error {
	return errors.New("no legacy checkpoints here")
}

// checkpointClient is a control client of a worker whose checkpoint
// streams memory.
func checkpointClient(t *testing.T, memory []byte) *control.Client {
	t.Helper()

	sock := filepath.Join(shortDir(t), "control.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	server := control.NewServer(ln, control.ServerConfig{Capabilities: []string{control.CapCheckpointStream}, Handler: checkpointServer{memory}})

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

// TestCheckpoint_sealsTheBundle: the bundle a checkpoint saves is an age
// file that holds none of the guest's memory in plaintext, opens with the
// owner's key to exactly what the guest streamed, and does not open with
// another account's key.
func TestCheckpoint_sealsTheBundle(t *testing.T) {
	memory := []byte("guest memory with API_KEY=" + t.Name())
	client := checkpointClient(t, memory)
	dir, owner := t.TempDir(), NewSealer(t)

	ref, err := (&Computer{client: client, checkpoints: dir, sealer: owner}).Checkpoint(t.Context())
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}

	stored, err := os.ReadFile(filepath.Join(dir, string(ref)+bundleSuffix))
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.HasPrefix(stored, []byte("age-encryption.org/v1\n")) || bytes.Contains(stored, []byte("API_KEY")) {
		t.Errorf("the stored bundle is not sealed: %q", stored[:min(len(stored), 64)])
	}

	opened, err := owner.Open(bytes.NewReader(stored))
	if err != nil {
		t.Fatalf("open with the owner's key: %v", err)
	}

	if got, err := io.ReadAll(opened); err != nil || !bytes.Equal(got, memory) {
		t.Errorf("the opened bundle = %q, %v; want what the guest streamed", got, err)
	}

	if _, err := NewSealer(t).Open(bytes.NewReader(stored)); err == nil {
		t.Error("another account's key opened the bundle")
	}
}
