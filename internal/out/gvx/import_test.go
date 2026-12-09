//go:build linux

package gvx

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"z.gfire.dev/gvx/pkg/gvx/control"

	"gosuda.org/dalbang/internal/port"
)

// importServer is a worker's control server whose fs.import ends the caller's
// ctx once it holds the request, answers nothing, and closes cancelled when
// its own ctx ends.
type importServer struct {
	endCallerCtx context.CancelFunc
	cancelled    chan struct{}
}

func (s importServer) HandleStream(ctx context.Context, _ *control.Stream, req control.RequestEnvelope, _ []int) error {
	if req.Method != control.MethodFSImport {
		return control.NewErrorf(control.CodeUnsupported, "method %q", req.Method)
	}

	s.endCallerCtx()
	<-ctx.Done()
	close(s.cancelled)

	return ctx.Err()
}

func (importServer) HandleLegacyCheckpoint(context.Context, control.LegacyCheckpointRequest) error {
	return errors.New("no checkpoints here")
}

// TestImport_cancelsTheWorkerWhenCtxEndsBeforeTheReply: when ctx ends while
// the worker still holds the request, the worker's handler is cancelled too.
// Before gfire-sigs/gvx#430 the wait for the reply cancelled the stream; since
// then it leaves the stream open, so Import must cancel it. Otherwise the
// guest goes on unpacking an archive nobody waits for.
func TestImport_cancelsTheWorkerWhenCtxEndsBeforeTheReply(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "control.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	srv := importServer{endCallerCtx: cancel, cancelled: make(chan struct{})}
	server := control.NewServer(ln, control.ServerConfig{Capabilities: []string{control.CapFSImport}, Handler: srv})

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

	err = (&Computer{client: client}).Import(ctx, port.ImportSpec{Dir: "/data"}, strings.NewReader("an archive"))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Import under an ended ctx = %v, want its cause", err)
	}

	// The client stays connected: only a cancel of the request can end the handler.
	select {
	case <-srv.cancelled:
	case <-time.After(5 * time.Second):
		t.Error("the worker's fs.import handler still runs after Import's ctx ended")
	}
}
