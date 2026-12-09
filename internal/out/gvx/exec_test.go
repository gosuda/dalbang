//go:build linux

package gvx

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"sync"
	"testing"

	"z.gfire.dev/gvx/pkg/gvx/control"

	"gosuda.org/dalbang/internal/port"
)

// execServer is a worker's control server whose exec.start reads the
// client's first event before it answers, and reports that event's signal,
// or "" when the stream ended without one.
type execServer struct {
	signals chan string
}

func (s execServer) HandleStream(ctx context.Context, stream *control.Stream, req control.RequestEnvelope, _ []int) error {
	if req.Method != control.MethodExecStart {
		return control.NewErrorf(control.CodeUnsupported, "method %q", req.Method)
	}

	ev, err := stream.RecvEvent(ctx)
	if err != nil || ev.Type != "exec.signal" {
		s.signals <- ""

		return err
	}

	var sig control.ExecSignalEvent
	if err := json.Unmarshal(ev.Data, &sig); err != nil {
		return err
	}

	s.signals <- sig.Signal

	if err := stream.SendResponse(control.ExecStartResponse{PID: 7}); err != nil {
		return err
	}

	// As gvx does once the command has exited.
	if err := errors.Join(stream.CloseChannel(control.ChannelStdout), stream.CloseChannel(control.ChannelStderr)); err != nil {
		return err
	}

	return stream.SendFinalEvent(ctx, "exec.exit", control.ExecExitEvent{ExitCode: 137})
}

func (execServer) HandleLegacyCheckpoint(context.Context, control.LegacyCheckpointRequest) error {
	return errors.New("no checkpoints here")
}

// execOn returns a Computer whose control client talks to handler.
func execOn(t *testing.T, handler control.Handler) *Computer {
	t.Helper()

	sock := filepath.Join(t.TempDir(), "control.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	server := control.NewServer(ln, control.ServerConfig{Capabilities: []string{control.CapExec}, Handler: handler})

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

	return &Computer{client: client}
}

// TestExec_killsACommandThatHasNotStartedYet: when ctx ends before the
// worker answers the start, the command still gets SIGKILL on the live
// stream, and Exec returns the cause of ctx once the command has exited.
// A dropped stream would leave the command running in gvx.
func TestExec_killsACommandThatHasNotStartedYet(t *testing.T) {
	srv := execServer{signals: make(chan string, 1)}
	c := execOn(t, srv)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := c.Exec(ctx, port.ExecSpec{Argv: []string{"sleep", "1000"}})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Exec under an ended context = %v, want its cause", err)
	}

	if got := <-srv.signals; got != "SIGKILL" {
		t.Errorf("the worker got signal %q before the start, want SIGKILL", got)
	}
}
