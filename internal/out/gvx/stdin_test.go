//go:build linux || darwin

package gvx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"z.gfire.dev/gvx/pkg/gvx/control"

	"gosuda.org/dalbang/internal/port"
)

// stdinServer is a worker's control server whose exec.start reports whether
// the request asked for stdin, answers, copies the command's standard input
// to its output when echo is set, and exits 0.
type stdinServer struct {
	echo  bool
	stdin chan bool
}

func (s stdinServer) HandleStream(ctx context.Context, stream *control.Stream, req control.RequestEnvelope, _ []int) error {
	var start control.ExecStartRequest
	if err := json.Unmarshal(req.Params, &start); err != nil {
		return err
	}

	s.stdin <- start.Stdin

	if err := stream.SendResponse(control.ExecStartResponse{PID: 7}); err != nil {
		return err
	}

	if s.echo {
		if _, err := io.Copy(stream.ChannelWriter(ctx, control.ChannelStdout, false), stream.ChannelReader(ctx, control.ChannelStdin)); err != nil {
			return err
		}
	}

	if err := errors.Join(stream.CloseChannel(control.ChannelStdout), stream.CloseChannel(control.ChannelStderr)); err != nil {
		return err
	}

	return stream.SendFinalEvent(ctx, "exec.exit", control.ExecExitEvent{ExitCode: 0})
}

func (stdinServer) HandleLegacyCheckpoint(context.Context, control.LegacyCheckpointRequest) error {
	return errors.New("no checkpoints here")
}

// TestExec_feedsStdinToTheCommand: Exec asks for stdin when the spec has
// one, and the command reads all of it, then its end.
func TestExec_feedsStdinToTheCommand(t *testing.T) {
	srv := stdinServer{echo: true, stdin: make(chan bool, 1)}
	c := execOn(t, srv)

	in := bytes.Repeat([]byte("dalbang "), 100_000)

	var out bytes.Buffer

	status, err := c.Exec(t.Context(), port.ExecSpec{Argv: []string{"cat"}, Stdin: io.NopCloser(bytes.NewReader(in)), Stdout: &out})
	if err != nil || status != 0 || !bytes.Equal(out.Bytes(), in) {
		t.Errorf("Exec of cat = %d, %v with %d bytes out; want 0 and the %d bytes fed in", status, err, out.Len(), len(in))
	}

	if !<-srv.stdin {
		t.Error("the exec request did not ask for stdin")
	}
}

// TestExec_returnsWhenTheCommandLeavesStdinUnread: a command that exits
// without reading its input ends Exec, though the input is more than the
// worker would take unread.
func TestExec_returnsWhenTheCommandLeavesStdinUnread(t *testing.T) {
	srv := stdinServer{stdin: make(chan bool, 1)}
	c := execOn(t, srv)

	status, err := c.Exec(t.Context(), port.ExecSpec{Argv: []string{"true"}, Stdin: io.NopCloser(bytes.NewReader(make([]byte, 64<<20)))})
	if err != nil || status != 0 {
		t.Errorf("Exec of true = %d, %v; want 0", status, err)
	}
}

// stalledInput is a standard input whose Read waits until it is closed, as
// the body of an upload whose client stopped sending does.
type stalledInput struct {
	closed chan struct{}
	once   sync.Once
}

func (s *stalledInput) Read([]byte) (int, error) {
	<-s.closed

	return 0, errStalledInputClosed
}

func (s *stalledInput) Close() error {
	s.once.Do(func() { close(s.closed) })

	return nil
}

var errStalledInputClosed = errors.New("the input was closed")

// TestExec_closesStdinOnceTheCommandExits: a command that exits while the
// feed waits on a Read of its input ends Exec, which closes the input to
// end that Read rather than wait for data that may never come.
func TestExec_closesStdinOnceTheCommandExits(t *testing.T) {
	srv := stdinServer{stdin: make(chan bool, 1)}
	c := execOn(t, srv)
	in := &stalledInput{closed: make(chan struct{})}

	type result struct {
		status int
		err    error
	}

	var exec sync.WaitGroup

	done := make(chan result, 1)

	exec.Go(func() {
		status, err := c.Exec(t.Context(), port.ExecSpec{Argv: []string{"true"}, Stdin: in})
		done <- result{status, err}
	})
	defer exec.Wait()

	select {
	case res := <-done:
		if res.err != nil || res.status != 0 {
			t.Errorf("Exec of true = %d, %v; want 0", res.status, res.err)
		}
	case <-time.After(10 * time.Second):
		_ = in.Close()
		t.Error("Exec waited on a stalled input 10 s after the command exited")
	}
}
