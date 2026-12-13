//go:build linux || darwin

package gvx

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"z.gfire.dev/gvx/pkg/gvx/control"
)

// dialServer is a worker's control server whose net.dial answers at once,
// keeps the tunnel open with nothing to read, and closes dropped when its
// own ctx ends.
type dialServer struct {
	dropped chan struct{}
}

func (s dialServer) HandleStream(ctx context.Context, stream *control.Stream, req control.RequestEnvelope, _ []int) error {
	if req.Method != control.MethodNetDial {
		return control.NewErrorf(control.CodeUnsupported, "method %q", req.Method)
	}

	if err := stream.SendResponse(control.NetDialResponse{}); err != nil {
		return err
	}

	<-ctx.Done()
	close(s.dropped)

	return ctx.Err()
}

func (dialServer) HandleLegacyCheckpoint(context.Context, control.LegacyCheckpointRequest) error {
	return errors.New("no checkpoints here")
}

// TestDialGuest_closeWakesTheReaderAndDropsTheTunnel: closing a guest
// connection whose guest peer is still open ends a Read blocked on it, and
// the worker's net.dial handler, which holds the guest end, is cancelled.
// Otherwise the tunnel stays open in the worker until the guest hangs up.
func TestDialGuest_closeWakesTheReaderAndDropsTheTunnel(t *testing.T) {
	srv := dialServer{dropped: make(chan struct{})}
	client := serveControl(t, control.CapNetDial, srv)

	conn, err := (&Computer{client: client}).DialGuest(t.Context(), 5901)
	if err != nil {
		t.Fatal(err)
	}

	var (
		reading sync.WaitGroup
		read    = make(chan error, 1)
	)

	reading.Go(func() {
		_, err := conn.Read(make([]byte, 1))
		read <- err
	})
	defer reading.Wait()

	if err := conn.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}

	select {
	case err := <-read:
		if err == nil {
			t.Error("a Read blocked across Close returned no error")
		}
	case <-time.After(5 * time.Second):
		t.Error("a Read blocked across Close still waits 5 s later")
	}

	select {
	case <-srv.dropped:
	case <-time.After(5 * time.Second):
		t.Error("the worker's net.dial handler still holds the tunnel 5 s after Close")
	}
}
