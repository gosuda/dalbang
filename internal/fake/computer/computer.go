// Package computer is an in-process port.ComputerHost for tests. Its
// computers serve internal/fake/rfbserver on port.GuestScreenPort, run Exec
// through a script the test gives, and fail or stall on command, so a test
// can drive a computer through every state of its life, failures included.
// Like a real guest, a computer keeps in its memory the environment of each
// command it ran, and a checkpoint saves that memory sealed with the
// owner's key, so a test can look for what a stored checkpoint gives away.
package computer

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"maps"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/fake/rfbserver"
	"gosuda.org/dalbang/internal/port"
)

// Op is a step of a host or a computer that a test can make fail or stall.
type Op string

const (
	OpBoot       Op = "boot"
	OpRestore    Op = "restore"
	OpCheckpoint Op = "checkpoint"
	OpStop       Op = "stop"
	OpDiscard    Op = "discard"
	OpDestroy    Op = "destroy"
)

// Exec answers a guest command in place of a shell.
type Exec func(ctx context.Context, spec port.ExecSpec) (int, error)

// Host is a port.ComputerHost whose computers run in the process. Like the
// real host it refuses a second computer beside an owner's running one, and
// it counts each refusal, since the app must never ask for one.
type Host struct {
	desktop *image.RGBA
	exec    Exec

	mu sync.Mutex
	// +checklocks:mu
	running map[port.AccountID]*Computer
	// +checklocks:mu
	checkpoints map[port.CheckpointRef]saved
	// volumes holds the owners whose volumes exist: a start makes them, and
	// DestroyVolumes deletes them.
	// +checklocks:mu
	volumes map[port.AccountID]bool
	// +checklocks:mu
	saves int
	// +checklocks:mu
	refused int
	// +checklocks:mu
	failures map[Op][]error
	// +checklocks:mu
	delays map[Op][]time.Duration
}

var _ port.ComputerHost = (*Host)(nil)

// NewHost returns a Host whose computers start showing desktop and answer
// Exec with exec; a nil exec fails every command.
func NewHost(desktop *image.RGBA, exec Exec) *Host {
	return &Host{
		desktop:     desktop,
		exec:        exec,
		running:     map[port.AccountID]*Computer{},
		checkpoints: map[port.CheckpointRef]saved{},
		volumes:     map[port.AccountID]bool{},
		failures:    map[Op][]error{},
		delays:      map[Op][]time.Duration{},
	}
}

// FailNext makes the next call of op fail with err. Calls queue: each
// failure is used once, in the order given.
func (h *Host) FailNext(op Op, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.failures[op] = append(h.failures[op], err)
}

// DelayNext makes the next call of op wait d before it does anything, as a
// slow host would. Calls queue as for FailNext.
func (h *Host) DelayNext(op Op, d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.delays[op] = append(h.delays[op], d)
}

// Running returns owner's running computer.
func (h *Host) Running(owner port.AccountID) (*Computer, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	c, ok := h.running[owner]

	return c, ok
}

// Refused counts the starts the host refused because the owner's computer
// was running: each one is a second computer the app asked for.
func (h *Host) Refused() int {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.refused
}

// saved is a checkpoint as the host stores it: its owner and its memory,
// sealed.
type saved struct {
	owner  port.AccountID
	sealed []byte
}

// Stored returns the bytes the host keeps of checkpoint ref, as a disk
// would hold them.
func (h *Host) Stored(ref port.CheckpointRef) ([]byte, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	s, ok := h.checkpoints[ref]

	return bytes.Clone(s.sealed), ok
}

// Checkpoints returns the saved states the host holds, in order.
func (h *Host) Checkpoints() []port.CheckpointRef {
	h.mu.Lock()
	defer h.mu.Unlock()

	return slices.Sorted(maps.Keys(h.checkpoints))
}

// step waits out op's next delay, then returns its next failure, if any.
func (h *Host) step(ctx context.Context, op Op) error {
	h.mu.Lock()
	var d time.Duration
	if q := h.delays[op]; len(q) > 0 {
		d, h.delays[op] = q[0], q[1:]
	}
	h.mu.Unlock()

	if d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if q := h.failures[op]; len(q) > 0 {
		var err error
		err, h.failures[op] = q[0], q[1:]

		return fmt.Errorf("fake %s: %w", op, err)
	}

	return nil
}

func (h *Host) Boot(ctx context.Context, spec port.ComputerSpec) (port.Computer, error) {
	if err := errors.Join(checkSpec(spec), h.step(ctx, OpBoot)); err != nil {
		return nil, err
	}

	return h.start(spec, "", nil)
}

// Restore uses ref up before it can fail, as the port says it does. The
// memory it restores opens only with the owner's key.
func (h *Host) Restore(ctx context.Context, spec port.ComputerSpec, ref port.CheckpointRef) (port.Computer, error) {
	h.mu.Lock()
	s, ok := h.checkpoints[ref]
	delete(h.checkpoints, ref)
	h.mu.Unlock()

	if err := errors.Join(checkSpec(spec), h.step(ctx, OpRestore)); err != nil {
		return nil, err
	}

	if !ok || s.owner != spec.Owner {
		return nil, fmt.Errorf("fake restore: no checkpoint %s of %s", ref, spec.Owner)
	}

	opened, err := spec.Checkpoints.Open(bytes.NewReader(s.sealed))
	if err != nil {
		return nil, fmt.Errorf("fake restore: open checkpoint %s: %w", ref, err)
	}

	memory, err := io.ReadAll(opened)
	if err != nil {
		return nil, fmt.Errorf("fake restore: open checkpoint %s: %w", ref, err)
	}

	return h.start(spec, ref, memory)
}

func (h *Host) start(spec port.ComputerSpec, from port.CheckpointRef, memory []byte) (*Computer, error) {
	life, end := context.WithCancel(context.Background())
	c := &Computer{host: h, spec: spec, from: from, desktop: h.desktop, life: life, endLife: end, done: make(chan struct{})}
	c.memory.Write(memory)

	h.mu.Lock()
	defer h.mu.Unlock()

	if _, busy := h.running[spec.Owner]; busy {
		h.refused++
		end()

		return nil, fmt.Errorf("fake start: the computer of %s is running", spec.Owner)
	}

	h.running[spec.Owner] = c
	h.volumes[spec.Owner] = true

	return c, nil
}

// DestroyVolumes deletes owner's volumes, and refuses while owner's
// computer runs, as the port says.
func (h *Host) DestroyVolumes(ctx context.Context, owner port.AccountID) error {
	if err := h.step(ctx, OpDestroy); err != nil {
		return err
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if _, busy := h.running[owner]; busy {
		return fmt.Errorf("fake destroy volumes: the computer of %s is running", owner)
	}

	delete(h.volumes, owner)

	return nil
}

// HasVolumes reports whether owner's volumes exist.
func (h *Host) HasVolumes(owner port.AccountID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.volumes[owner]
}

func (h *Host) DiscardCheckpoint(ctx context.Context, ref port.CheckpointRef) error {
	if err := h.step(ctx, OpDiscard); err != nil {
		return err
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	delete(h.checkpoints, ref)

	return nil
}

func (h *Host) save(owner port.AccountID, sealed []byte) port.CheckpointRef {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.saves++
	ref := port.CheckpointRef(fmt.Sprintf("checkpoint-%d", h.saves))
	h.checkpoints[ref] = saved{owner: owner, sealed: sealed}

	return ref
}

func (h *Host) forget(c *Computer) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.running[c.spec.Owner] == c {
		delete(h.running, c.spec.Owner)
	}
}

// checkSpec holds the app to the spec the port describes: a screen
// password, a sealer for the checkpoints and a valid policy.
func checkSpec(spec port.ComputerSpec) error {
	if spec.Checkpoints == nil {
		return errors.New("fake start: no checkpoint sealer")
	}

	if err := spec.Policy.Validate(); err != nil {
		return fmt.Errorf("fake start: policy: %w", err)
	}

	return checkPassword(spec.ScreenPassword)
}

// checkPassword holds the app to the screen password the port describes.
func checkPassword(p string) error {
	if len(p) < 6 || len(p) > 8 || strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return fmt.Errorf("fake start: screen password of %d bytes is not 6 to 8 bytes of printable ASCII without spaces", len(p))
	}

	return nil
}

// Computer is one running fake computer.
type Computer struct {
	host    *Host
	spec    port.ComputerSpec
	from    port.CheckpointRef
	life    context.Context
	endLife context.CancelFunc
	done    chan struct{}
	serving sync.WaitGroup

	mu sync.Mutex
	// +checklocks:mu
	desktop *image.RGBA
	// +checklocks:mu
	screens []*rfbserver.Server
	// +checklocks:mu
	execs int
	// memory is what the guest holds: the environment of every command it
	// ran, as a process's memory would.
	// +checklocks:mu
	memory bytes.Buffer
	// +checklocks:mu
	files []File
	// +checklocks:mu
	ended bool
	// +checklocks:mu
	err error
}

var _ port.Computer = (*Computer)(nil)

// Spec is what the computer was started with.
func (c *Computer) Spec() port.ComputerSpec { return c.spec }

// RestoredFrom is the checkpoint the computer was restored from, empty for
// a cold boot.
func (c *Computer) RestoredFrom() port.CheckpointRef { return c.from }

// Crash ends the computer by itself with cause, as a crash or the memory
// cap would.
func (c *Computer) Crash(cause error) {
	c.end(cause)
}

// SetDesktop makes img what the computer shows, on every screen connection
// open now and every later one.
func (c *Computer) SetDesktop(img *image.RGBA) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.desktop = img

	var errs []error
	for _, s := range c.screens {
		errs = append(errs, s.SetImage(img))
	}

	return errors.Join(errs...)
}

// Inputs returns every input message the computer's screen connections
// received, in the order of the connections and, within one, of arrival.
// Each is the whole RFB message, type byte first.
func (c *Computer) Inputs() [][]byte {
	c.mu.Lock()
	screens := slices.Clone(c.screens)
	c.mu.Unlock()

	var all [][]byte
	for _, s := range screens {
		msgs, _ := s.Inputs(context.Background(), 0)
		all = append(all, msgs...)
	}

	return all
}

// DialGuest serves a new rfbserver on GuestScreenPort, locked with the
// screen password the computer started with, and refuses every other port.
func (c *Computer) DialGuest(_ context.Context, guestPort uint16) (io.ReadWriteCloser, error) {
	if guestPort != port.GuestScreenPort {
		return nil, fmt.Errorf("fake dial: nothing listens on guest port %d", guestPort)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.ended {
		return nil, errors.New("fake dial: the computer has ended")
	}

	server := rfbserver.New(rfbserver.Config{Image: c.desktop, Password: c.spec.ScreenPassword})
	guestEnd, hostEnd := net.Pipe()

	c.serving.Go(func() { _ = server.Serve(c.life, guestEnd) })

	c.screens = append(c.screens, server)

	return hostEnd, nil
}

// Exec runs the host's script, counted as running until it returns.
func (c *Computer) Exec(ctx context.Context, spec port.ExecSpec) (int, error) {
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()

		return 0, errors.New("fake exec: the computer has ended")
	}
	c.execs++

	env, err := spec.Environ()
	if err == nil {
		c.memory.WriteString(strings.Join(env, "\n"))
	}
	c.mu.Unlock()

	if err != nil {
		return 0, fmt.Errorf("fake exec: %w", err)
	}

	defer func() {
		c.mu.Lock()
		c.execs--
		c.mu.Unlock()
	}()

	if c.host.exec == nil {
		return 0, fmt.Errorf("fake exec: no script runs %q", spec.Argv)
	}

	return c.host.exec(ctx, spec)
}

// File is a regular file Import unpacked: its name in the archive, the
// folder the archive was unpacked into, and the user it went to.
type File struct {
	Dir, Name, User string
	Data            []byte
}

// Import reads the archive to its end and keeps its regular files for Files.
func (c *Computer) Import(_ context.Context, spec port.ImportSpec, archive io.Reader) error {
	r := tar.NewReader(archive)
	for {
		hdr, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("fake import: %w", err)
		}
		if !filepath.IsLocal(hdr.Name) {
			return fmt.Errorf("fake import: %q leads out of %s", hdr.Name, spec.Dir)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}

		data, err := io.ReadAll(r)
		if err != nil {
			return fmt.Errorf("fake import %s: %w", hdr.Name, err)
		}

		c.mu.Lock()
		c.files = append(c.files, File{Dir: spec.Dir, Name: hdr.Name, User: spec.User, Data: data})
		c.mu.Unlock()
	}

	_, err := io.Copy(io.Discard, archive)

	return err
}

// Files returns the regular files Import unpacked, in order.
func (c *Computer) Files() []File {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.files)
}

// Checkpoint refuses while a command runs, as the real host's save fails
// then. A save ends every guest connection, as the real host's does.
func (c *Computer) Checkpoint(ctx context.Context) (port.CheckpointRef, error) {
	if err := c.host.step(ctx, OpCheckpoint); err != nil {
		return "", err
	}

	c.mu.Lock()
	execs, ended := c.execs, c.ended
	saving := !ended && execs == 0
	c.ended = c.ended || saving
	memory := bytes.Clone(c.memory.Bytes())
	c.mu.Unlock()

	switch {
	case ended:
		return "", errors.New("fake checkpoint: the computer has ended")
	case !saving:
		return "", fmt.Errorf("fake checkpoint: %d commands running", execs)
	}

	sealed, err := seal(c.spec.Checkpoints, memory)
	if err != nil {
		c.finish()

		return "", fmt.Errorf("fake checkpoint: seal: %w", err)
	}

	ref := c.host.save(c.spec.Owner, sealed)
	c.finish()

	return ref, nil
}

// seal seals memory with s, as the real host writes a bundle.
func seal(s port.CheckpointSealer, memory []byte) (sealed []byte, err error) {
	var b bytes.Buffer

	w, err := s.Seal(&b)
	if err != nil {
		return nil, err
	}

	defer func() {
		if err = errors.Join(err, w.Close()); err == nil {
			sealed = b.Bytes()
		}
	}()

	_, err = w.Write(memory)

	return nil, err
}

// Stop ends the computer. One told to fail still ends it, as the kill after
// the grace period would, and returns the failure.
func (c *Computer) Stop(ctx context.Context) error {
	err := c.host.step(ctx, OpStop)
	c.end(nil)

	return err
}

func (*Computer) Memory() (port.MemoryUsage, error) { return port.MemoryUsage{}, nil }

func (c *Computer) Done() <-chan struct{} { return c.done }

func (c *Computer) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.err
}

func (c *Computer) end(cause error) {
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()

		return
	}
	c.ended, c.err = true, cause
	c.mu.Unlock()

	c.finish()
}

// finish lets go of an ended computer: its screen servers stop, the host
// forgets it, and Done closes. Only the call that marked it ended runs it.
func (c *Computer) finish() {
	c.endLife()
	c.serving.Wait()
	c.host.forget(c)
	close(c.done)
}
