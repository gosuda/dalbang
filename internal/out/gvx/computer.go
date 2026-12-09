//go:build linux

package gvx

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"z.gfire.dev/gvx/pkg/gvx/control"

	"gosuda.org/dalbang/internal/port"
)

// WorkerCommand is the subcommand of the running binary that Start launches,
// and that must call RunWorker.
const WorkerCommand = "computer"

const (
	// selfExe names the running binary even if its file was replaced since.
	selfExe = "/proc/self/exe"
	// stopGrace is how long the guest's init has to exit after SIGTERM
	// before gvx kills it.
	stopGrace = 10 * time.Second
	// killWait bounds the wait for a worker or guest command that was sent
	// SIGKILL.
	killWait = 5 * time.Second
	// redial is the pause between attempts to reach a booting worker.
	redial = 50 * time.Millisecond
	// outputDrain bounds the wait for the worker's output once it has
	// exited, since a descendant may hold the pipe open; the owner's next
	// computer waits on that exit.
	outputDrain = time.Second
)

// Computer is a running worker and its control connection.
type Computer struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc // kills the worker if it still runs
	client *control.Client
	socket string

	reaper   sync.WaitGroup
	exited   chan struct{}
	waitErr  error      // the worker's exit, set before exited closes
	output   *outputLog // read only once exited closes
	released sync.Once

	// stopping is set once Stop is called and saving while a Checkpoint
	// runs or after it succeeded, so the worker's exit after either is not a
	// failure of the computer. A failed save clears saving: the computer then
	// runs on, and a later end of its own is a failure again.
	stopping    atomic.Bool
	saving      atomic.Bool
	checkpoints string
	sealer      port.CheckpointSealer
}

var _ port.Computer = (*Computer)(nil)

// errEndedByItself is Err of a computer whose worker exited cleanly without
// being asked to, as when the guest's init exits.
var errEndedByItself = errors.New("gvx: the computer ended by itself")

// Start launches the worker for cfg and connects to it. A cold boot also
// writes the boot files into the guest and starts its desktop; a restored
// guest has both already and only gets cfg's VNC password. ctx bounds only
// the start: the computer runs until Stop.
func Start(ctx context.Context, cfg Config) (*Computer, error) {
	c, err := startWorker(ctx, cfg)
	if err != nil {
		if cfg.onExit != nil {
			cfg.onExit()
		}

		return nil, err
	}

	if err := c.connect(ctx); err != nil {
		return nil, errors.Join(err, c.kill(ctx))
	}

	if cfg.RestoreDir != "" {
		if err := c.writeVNCPassword(ctx, cfg.VNCPassword); err != nil {
			return nil, errors.Join(fmt.Errorf("gvx: start: set the VNC password: %w", err), c.kill(ctx))
		}

		return c, nil
	}

	if err := c.bootDesktop(ctx, cfg.VNCPassword); err != nil {
		return nil, errors.Join(fmt.Errorf("gvx: start: boot the desktop: %w", err), c.kill(ctx))
	}

	return c, nil
}

// startWorker launches the worker for cfg and its reaper, which runs
// cfg.onExit once the worker has exited. It launches none when it fails.
func startWorker(ctx context.Context, cfg Config) (*Computer, error) {
	if err := validateStart(cfg); err != nil {
		return nil, err
	}

	payload, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("gvx: start: encode config: %w", err)
	}

	life, cancel := context.WithCancel(context.WithoutCancel(ctx))

	output := &outputLog{log: cmp.Or(cfg.Log, slog.New(slog.DiscardHandler))}
	cmd := workerCmd(life, payload, output)

	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("gvx: start worker: %w", err)
	}

	c := &Computer{cmd: cmd, cancel: cancel, socket: cfg.ControlSocket, exited: make(chan struct{}), output: output, checkpoints: cfg.CheckpointDir, sealer: cfg.Checkpoints}
	c.reaper.Go(func() {
		c.waitErr = cmd.Wait()
		output.flush(life)

		// Before Done, so a caller that sees the computer end can start the
		// owner's next one at once.
		if cfg.onExit != nil {
			cfg.onExit()
		}

		close(c.exited)
	})

	return c, nil
}

// workerCmd is the worker process for the config in payload, whose output
// goes to output. It ends with life.
func workerCmd(life context.Context, payload []byte, output *outputLog) *exec.Cmd {
	cmd := exec.CommandContext(life, selfExe, WorkerCommand)
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Env = workerEnv(os.Environ())
	// The same writer for both, so exec copies them in one goroutine.
	cmd.Stdout = output
	cmd.Stderr = output
	// A worker must not outlive the server that drives it. The signal follows
	// the forking OS thread, which Go keeps for the life of the process
	// unless a goroutine exits while locked to it; nothing here does that.
	// Its own process group keeps a terminal's Ctrl-C away from the worker,
	// which stops on SIGINT, while the server checkpoints it on the way out.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setpgid: true}
	cmd.WaitDelay = outputDrain

	return cmd
}

// validateStart checks the fields of cfg that only Start uses on top of
// those the worker checks.
func validateStart(cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}

	if err := validVNCPassword(cfg.VNCPassword); err != nil {
		return err
	}

	if !filepath.IsAbs(cfg.CheckpointDir) || filepath.Clean(cfg.CheckpointDir) != cfg.CheckpointDir {
		return fmt.Errorf("%w: checkpoint dir %q is not a clean absolute path", ErrInvalidConfig, cfg.CheckpointDir)
	}

	if cfg.Checkpoints == nil {
		return fmt.Errorf("%w: no checkpoint sealer", ErrInvalidConfig)
	}

	return nil
}

// connect dials the control socket until the worker serves it. The worker
// binds the socket before gvx loads the image, so early dials can fail or
// time out in the handshake; only the worker's exit or ctx ends the wait.
func (c *Computer) connect(ctx context.Context) error {
	pause := time.NewTimer(redial)
	defer pause.Stop()

	for {
		client, err := control.Dial(ctx, control.DialOptions{Endpoint: c.socket, ClientName: "dalbang"})
		if err == nil {
			c.client = client
			return nil
		}

		pause.Reset(redial)

		select {
		case <-c.exited:
			// A worker that fails prints why as its last line before it
			// exits. Until it serves control, its guest has run no more than
			// its init's boot or a restore that did not complete.
			return fmt.Errorf("gvx: worker exited before serving control: %w, %s", c.waitErr, c.output.lastWords())
		case <-ctx.Done():
			return fmt.Errorf("gvx: connect to worker: %w (last dial: %w)", context.Cause(ctx), err)
		case <-pause.C:
		}
	}
}

// PID is the worker's process ID.
func (c *Computer) PID() int { return c.cmd.Process.Pid }

// Memory measures the worker's process tree: the worker and every
// descendant, each address space counted once.
func (c *Computer) Memory() (port.MemoryUsage, error) {
	return treeMemory(os.DirFS("/proc"), c.PID(), kcmpSameVM)
}

// Stop ends the guest with SIGTERM, then SIGKILL after a grace period, and
// waits for the worker. When ctx ends first, it kills the worker. A worker
// that already exited, as after a Checkpoint, just gets cleaned up.
func (c *Computer) Stop(ctx context.Context) error {
	c.stopping.Store(true)

	var stopErr error

	select {
	case <-c.exited:
	default:
		timeout := stopGrace.Milliseconds()
		stopErr = c.client.Call(ctx, control.MethodStop, control.StopRequest{TimeoutMS: &timeout}, nil)
	}

	select {
	case <-c.exited:
		// The worker is gone, so a stop reply torn off by its exit is moot.
		c.release()
		return nil
	case <-ctx.Done():
		err := errors.Join(stopErr, context.Cause(ctx), c.kill(ctx))
		return fmt.Errorf("gvx: stop: %w", err)
	}
}

// Done is closed once the worker has exited.
func (c *Computer) Done() <-chan struct{} { return c.exited }

// Err is nil while the worker runs and after an exit that Stop or Checkpoint
// asked for; otherwise it is why the worker exited.
func (c *Computer) Err() error {
	select {
	case <-c.exited:
	default:
		return nil
	}

	switch {
	case c.stopping.Load(), c.saving.Load():
		return nil
	case c.waitErr != nil:
		return fmt.Errorf("gvx: the computer's worker ended: %w", c.waitErr)
	default:
		return errEndedByItself
	}
}

// kill ends the worker with SIGKILL and waits a short while for it, even when
// ctx has ended, since the kill is the end of the computer.
func (c *Computer) kill(ctx context.Context) error {
	c.cancel()

	wait, cancel := context.WithTimeout(context.WithoutCancel(ctx), killWait)
	defer cancel()

	var err error

	select {
	case <-c.exited:
	case <-wait.Done():
		err = fmt.Errorf("gvx: worker %d still runs %v after SIGKILL", c.PID(), killWait)
	}

	c.release()

	return err
}

// release runs once, so a second Stop cannot unlink the socket of a newer
// worker that reuses the path.
func (c *Computer) release() {
	c.released.Do(func() {
		c.cancel()

		if c.client != nil {
			_ = c.client.Close()
		}

		// The worker cannot unlink its socket once it is locked down.
		_ = os.Remove(c.socket)
	})
}

// DialGuest opens a TCP connection to port on the guest's loopback. ctx
// bounds the dial; the connection lasts until Close or Stop.
func (c *Computer) DialGuest(ctx context.Context, port uint16) (io.ReadWriteCloser, error) {
	connCtx := context.WithoutCancel(ctx)

	stream, err := c.client.OpenStream(connCtx, control.MethodNetDial, control.NetDialRequest{
		Proto:            "tcp",
		GuestIP:          "127.0.0.1",
		GuestPort:        port,
		LoopbackFallback: true,
	})
	if err != nil {
		return nil, fmt.Errorf("gvx: dial guest port %d: %w", port, err)
	}

	var resp control.NetDialResponse
	if err := stream.WaitResponse(ctx, &resp); err != nil {
		stream.Cancel(nil)
		return nil, fmt.Errorf("gvx: dial guest port %d: %w", port, err)
	}

	return &guestConn{
		stream: stream,
		r:      stream.ChannelReader(connCtx, control.ChannelGeneric),
		w:      stream.ChannelWriter(connCtx, control.ChannelGeneric, false),
	}, nil
}

type guestConn struct {
	stream *control.Stream
	r      io.Reader
	w      io.WriteCloser
	once   sync.Once
}

func (g *guestConn) Read(p []byte) (int, error)  { return g.r.Read(p) }
func (g *guestConn) Write(p []byte) (int, error) { return g.w.Write(p) }

// Close half-closes the guest side, then cancels the stream, which wakes a
// Read blocked on it and makes the worker drop the tunnel. A plain
// Stream.Close would leave the tunnel open in the worker until the guest
// peer hangs up, and gvx cannot checkpoint while one is open.
func (g *guestConn) Close() error {
	var err error

	g.once.Do(func() {
		err = g.w.Close()
		g.stream.Cancel(nil)
	})

	return err
}

// Exec runs spec in the guest and returns its exit status. When ctx ends
// first, Exec sends the command SIGKILL and returns the cause of ctx.
func (c *Computer) Exec(ctx context.Context, spec port.ExecSpec) (int, error) {
	// The stream must outlive ctx to deliver the kill and the exit after it.
	streamCtx := context.WithoutCancel(ctx)

	env, err := spec.Environ()
	if err != nil {
		return -1, fmt.Errorf("gvx: exec %q: %w", spec.Argv, err)
	}

	stream, err := c.client.OpenStream(streamCtx, control.MethodExecStart, control.ExecStartRequest{
		Argv:    spec.Argv,
		Env:     env,
		WorkDir: spec.WorkDir,
		User:    cmp.Or(spec.User, desktopUser),
		Stdin:   spec.Stdin != nil,
	})
	if err != nil {
		return -1, fmt.Errorf("gvx: exec %q: %w", spec.Argv, err)
	}
	defer stream.Close()

	status, err := awaitExec(ctx, streamCtx, stream, spec)
	if err != nil {
		return -1, fmt.Errorf("gvx: exec %q: %w", spec.Argv, err)
	}

	return status, nil
}

// awaitExec waits for the start of the command requested on stream, copies
// its output and, once it has started, spec.Stdin to it, and waits for its
// exit. When ctx ends, the kill must go out on a live stream: gvx lets a
// command whose stream is gone run on, and reads the kill once the command
// has started. The start is therefore awaited on
// streamCtx, which outlives ctx, so that no wait on ctx can end the stream
// first. gfire-sigs/gvx#430 makes WaitResponse leave the stream open when its
// ctx ends; once a gvx release with it is pinned, await the start on ctx.
func awaitExec(ctx, streamCtx context.Context, stream *control.Stream, spec port.ExecSpec) (int, error) {
	var tasks sync.WaitGroup

	tasks.Go(func() { copyChannel(streamCtx, stream, control.ChannelStdout, spec.Stdout) })
	tasks.Go(func() { copyChannel(streamCtx, stream, control.ChannelStderr, spec.Stderr) })

	exited := make(chan execExit, 1)
	started := make(chan struct{})

	tasks.Go(func() { exited <- startThenExit(streamCtx, stream, started) })

	// Once the command has exited, what it left unread of its input stays
	// in spec.Stdin: the feed stops waiting for the guest to take more.
	feedCtx, stopFeed := context.WithCancel(streamCtx)

	defer tasks.Wait()
	defer stopFeed()

	if spec.Stdin != nil {
		// A feed blocked in a Read of Stdin ends only when Stdin closes.
		defer spec.Stdin.Close()
		tasks.Go(func() { feedStdin(feedCtx, stream, started, spec.Stdin) })
	}

	select {
	case res := <-exited:
		return res.status, res.err
	case <-ctx.Done():
	}

	_ = stream.SendEvent(streamCtx, "exec.signal", control.ExecSignalEvent{Signal: "SIGKILL"})

	// Dropping the stream does not end the command, so wait for its exit;
	// give up on a guest too stuck to report one.
	wait, cancel := context.WithTimeout(streamCtx, killWait)
	defer cancel()

	select {
	case <-exited:
	case <-wait.Done():
		stream.Cancel(nil)
	}

	return -1, context.Cause(ctx)
}

func copyChannel(ctx context.Context, stream *control.Stream, ch control.Channel, w io.Writer) {
	if w == nil {
		w = io.Discard
	}

	_, _ = io.Copy(w, stream.ChannelReader(ctx, ch))
}

type execExit struct {
	status int
	err    error
}

// startThenExit waits for the command's start, closes started, then waits
// for its exit.
func startThenExit(ctx context.Context, stream *control.Stream, started chan<- struct{}) execExit {
	if err := stream.WaitResponse(ctx, nil); err != nil {
		return execExit{err: err}
	}

	close(started)

	return recvExit(ctx, stream)
}

// feedStdin copies in to the command's standard input once it has started,
// then closes the input, which the command reads as its end.
func feedStdin(ctx context.Context, stream *control.Stream, started <-chan struct{}, in io.Reader) {
	select {
	case <-started:
	case <-ctx.Done():
		return
	}

	w := stream.ChannelWriter(ctx, control.ChannelStdin, false)
	_, _ = io.Copy(w, in)
	_ = w.Close()
}

func recvExit(ctx context.Context, stream *control.Stream) execExit {
	for {
		ev, err := stream.RecvEvent(ctx)
		if err != nil {
			return execExit{err: err}
		}

		if ev.Type != "exec.exit" {
			continue
		}

		var exit control.ExecExitEvent
		if err := json.Unmarshal(ev.Data, &exit); err != nil {
			return execExit{err: fmt.Errorf("decode exec.exit: %w", err)}
		}

		return execExit{status: exit.ExitCode}
	}
}

// Import unpacks the tar archive read from r into spec.Dir, owned by
// spec.User. r must end: Import waits for it.
func (c *Computer) Import(ctx context.Context, spec port.ImportSpec, r io.Reader) error {
	stream, err := c.client.OpenStream(ctx, control.MethodFSImport, control.FSImportRequest{
		DestPath: spec.Dir,
		User:     cmp.Or(spec.User, desktopUser),
	})
	if err != nil {
		return fmt.Errorf("gvx: import into %s: %w", spec.Dir, err)
	}
	defer stream.Close()

	var (
		sender  sync.WaitGroup
		sendErr error
	)

	sender.Go(func() {
		w := stream.ChannelWriter(ctx, control.ChannelGeneric, false)
		_, copyErr := io.Copy(w, r)
		sendErr = errors.Join(copyErr, w.Close())
	})

	var resp control.FSImportResponse

	respErr := stream.WaitResponse(ctx, &resp)
	if respErr != nil {
		// The worker unpacks until told to stop, and only Cancel is certain to
		// tell it; WaitResponse and Close may not. Cancel also frees a sender
		// that a refused import left waiting for credit.
		stream.Cancel(nil)
	}

	sender.Wait()

	if err := errors.Join(respErr, sendErr); err != nil {
		return fmt.Errorf("gvx: import into %s: %w", spec.Dir, err)
	}

	return nil
}

// Checkpoint saves the guest's state as a bundle in the checkpoint dir and
// stops the guest, whose worker then exits; call Stop to clean up. A failed
// save leaves no bundle behind. It fails while an Exec runs. Close every
// DialGuest connection first: with one open, gvx v0.35.10002026113000 fails
// the save ("type waiter.ChannelNotifier is not registered") and stops the
// guest.
func (c *Computer) Checkpoint(ctx context.Context) (port.CheckpointRef, error) {
	c.saving.Store(true)

	ref, err := storeBundle(c.checkpoints, func(w io.Writer) error {
		sealed, err := c.sealer.Seal(w)
		if err != nil {
			return err
		}

		return errors.Join(c.streamCheckpoint(ctx, sealed), sealed.Close())
	})
	if err != nil {
		c.saving.Store(false)
		return "", fmt.Errorf("gvx: checkpoint: %w", err)
	}

	return ref, nil
}

// streamCheckpoint copies the checkpoint stream, a tar bundle, to w, which
// seals it: the guest's memory is in it, and with it whatever its commands
// held, command variables included.
func (c *Computer) streamCheckpoint(ctx context.Context, w io.Writer) error {
	stream, err := c.client.OpenStream(ctx, control.MethodCheckpointStream, control.CheckpointStreamRequest{})
	if err != nil {
		return err
	}
	defer stream.Close()

	var resp control.CheckpointStreamResponse
	if err := stream.WaitResponse(ctx, &resp); err != nil {
		// The worker streams until told to stop, and only Cancel is certain to
		// tell it; WaitResponse and Close may not.
		stream.Cancel(err)
		return err
	}

	_, err = io.Copy(w, stream.ChannelReader(ctx, control.ChannelGeneric))

	return err
}
