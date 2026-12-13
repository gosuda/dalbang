//go:build linux || darwin

package gvx

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"z.gfire.dev/gvx/pkg/gvx/control"

	"gosuda.org/dalbang/internal/port"
)

// importServer is a worker's control server. Its fs.import refuses the
// request at once without reading the archive when refuse is set. Otherwise
// it ends the caller's ctx once it holds the request, answers nothing, and
// closes cancelled when its own ctx ends.
type importServer struct {
	refuse       bool
	endCallerCtx context.CancelFunc
	cancelled    chan struct{}
}

func (s importServer) HandleStream(ctx context.Context, _ *control.Stream, req control.RequestEnvelope, _ []int) error {
	if req.Method != control.MethodFSImport {
		return control.NewErrorf(control.CodeUnsupported, "method %q", req.Method)
	}

	if s.refuse {
		return control.NewErrorf(control.CodeInvalidArgument, "no imports here")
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
// The wait for the reply leaves the stream open when ctx ends, so an Import
// that left the stream open would leave the guest unpacking an archive
// nobody waits for.
func TestImport_cancelsTheWorkerWhenCtxEndsBeforeTheReply(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	srv := importServer{endCallerCtx: cancel, cancelled: make(chan struct{})}
	client := serveControl(t, control.CapFSImport, srv)

	err := (&Computer{client: client}).Import(ctx, port.ImportSpec{Dir: "/data"}, strings.NewReader("an archive"))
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

// TestImport_returnsTheRefusalOfAnArchiveLargerThanTheSendWindow: a worker
// that refuses an import reads none of the archive, so the sender of an
// archive larger than the stream's 1 MiB send window waits for credit that
// never comes. Import must free it and return the refusal while ctx lives.
func TestImport_returnsTheRefusalOfAnArchiveLargerThanTheSendWindow(t *testing.T) {
	client := serveControl(t, control.CapFSImport, importServer{refuse: true})

	var (
		importing sync.WaitGroup
		done      = make(chan error, 1)
	)

	importing.Go(func() {
		done <- (&Computer{client: client}).Import(t.Context(), port.ImportSpec{Dir: "/data"}, bytes.NewReader(make([]byte, 4<<20)))
	})
	defer importing.Wait()

	select {
	case err := <-done:
		var refusal *control.ProtoError
		if !errors.As(err, &refusal) || refusal.Code != control.CodeInvalidArgument {
			t.Errorf("Import refused by the worker = %v, want the refusal", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Import still waits 5 s after the worker refused it")
	}
}
