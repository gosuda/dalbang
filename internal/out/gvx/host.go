//go:build linux

package gvx

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"gosuda.org/dalbang/internal/port"
)

// HostConfig describes the computers of one server.
type HostConfig struct {
	Platform Platform
	// Image is the path of the desktop OCI archive every computer boots.
	Image string
	// Dir holds the computers' volumes, checkpoints, layer cache and control
	// sockets. Only this server may use it.
	Dir string
	// MemoryBytes caps each guest.
	MemoryBytes int64
	// Log receives the output of every worker and guest init. Nil discards it.
	Log io.Writer
}

// Host runs each owner's computer in a worker of its own, with the owner's
// volumes under Dir. It implements port.ComputerHost.
type Host struct {
	base     Config // the fields every computer shares
	volumes  string
	restores string
	sockets  string

	mu sync.Mutex
	// +checklocks:mu
	running map[port.AccountID]bool
}

var _ port.ComputerHost = (*Host)(nil)

// NewHost checks cfg and prepares Dir. It must run before any of the
// server's computers starts: it deletes the restore directories and partial
// saves an earlier run left, which no computer reads any more.
func NewHost(cfg HostConfig) (*Host, error) {
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("gvx: host dir: %w", err)
	}

	image, err := filepath.Abs(cfg.Image)
	if err != nil {
		return nil, fmt.Errorf("gvx: image: %w", err)
	}

	if _, err := os.Stat(image); err != nil {
		return nil, fmt.Errorf("gvx: image: %w", err)
	}

	h := &Host{
		base: Config{
			Platform:      cfg.Platform,
			Image:         image,
			LayerCacheDir: filepath.Join(dir, "layers"),
			MemoryBytes:   cfg.MemoryBytes,
			CheckpointDir: filepath.Join(dir, "checkpoints"),
			Log:           cfg.Log,
		},
		volumes:  filepath.Join(dir, "volumes"),
		restores: filepath.Join(dir, "restore"),
		sockets:  filepath.Join(dir, "run"),
		running:  make(map[port.AccountID]bool),
	}

	if err := h.config(port.ComputerSpec{}, "").Validate(); err != nil {
		return nil, err
	}

	if err := h.prepare(dir); err != nil {
		return nil, fmt.Errorf("gvx: host dir: %w", err)
	}

	return h, nil
}

// prepare creates the host's directories, private to this user, and clears
// what an earlier run left mid-way.
func (h *Host) prepare(dir string) error {
	if err := os.RemoveAll(h.restores); err != nil {
		return err
	}

	for _, d := range []string{dir, h.base.LayerCacheDir, h.base.CheckpointDir, h.volumes, h.restores, h.sockets} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}

	if err := privateDir(h.sockets); err != nil {
		return err
	}

	partial, err := filepath.Glob(filepath.Join(h.base.CheckpointDir, savePrefix+"*"))
	if err != nil {
		return err
	}

	for _, p := range partial {
		if err := os.Remove(p); err != nil {
			return err
		}
	}

	return nil
}

// config is the Config of spec's computer. The control socket gets a fresh
// name for each start, so a worker that is still going away never shares
// one with its successor.
func (h *Host) config(spec port.ComputerSpec, restoreDir string) Config {
	owner := sha256.Sum256([]byte(spec.Owner))

	cfg := h.base
	cfg.VolumeDir = filepath.Join(h.volumes, hex.EncodeToString(owner[:16]))
	cfg.ControlSocket = filepath.Join(h.sockets, rand.Text()[:12]+".sock")
	cfg.VNCPassword = spec.ScreenPassword
	cfg.RestoreDir = restoreDir

	return cfg
}

// Boot starts spec.Owner's computer cold from its volumes.
func (h *Host) Boot(ctx context.Context, spec port.ComputerSpec) (port.Computer, error) {
	return h.start(ctx, spec, "")
}

// Restore resumes spec.Owner's computer from ref. The bundle file is gone
// before anything can fail, which uses ref up as the port requires.
func (h *Host) Restore(ctx context.Context, spec port.ComputerSpec, ref port.CheckpointRef) (port.Computer, error) {
	dir, err := h.unpack(ref)
	if err != nil {
		return nil, fmt.Errorf("gvx: restore: %w", err)
	}

	return h.start(ctx, spec, dir)
}

// unpack moves ref's bundle out of the checkpoint dir into a fresh restore
// directory and returns that directory.
func (h *Host) unpack(ref port.CheckpointRef) (string, error) {
	name, err := bundleName(ref)
	if err != nil {
		return "", err
	}

	f, err := os.OpenInRoot(h.base.CheckpointDir, name)
	if err != nil {
		return "", err
	}
	defer f.Close()

	// The open file stays readable after the unlink.
	if err := os.Remove(filepath.Join(h.base.CheckpointDir, name)); err != nil {
		return "", err
	}

	dir, err := os.MkdirTemp(h.restores, "r")
	if err != nil {
		return "", err
	}

	if err := UnpackBundle(f, dir); err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}

	return dir, nil
}

// start runs spec's computer unless the owner's computer runs already. The
// owner's slot and restoreDir are freed once the worker has exited, since
// until then it may still use the volumes and read the restore files, or
// when Start fails.
func (h *Host) start(ctx context.Context, spec port.ComputerSpec, restoreDir string) (port.Computer, error) {
	free := sync.OnceFunc(func() {
		h.mu.Lock()
		delete(h.running, spec.Owner)
		h.mu.Unlock()

		if restoreDir != "" {
			_ = os.RemoveAll(restoreDir)
		}
	})

	h.mu.Lock()
	busy := h.running[spec.Owner]
	if !busy {
		h.running[spec.Owner] = true
	}
	h.mu.Unlock()

	if busy {
		if restoreDir != "" {
			_ = os.RemoveAll(restoreDir)
		}

		return nil, fmt.Errorf("gvx: the computer of %s is running", spec.Owner)
	}

	cfg := h.config(spec, restoreDir)
	cfg.onExit = free

	c, err := Start(ctx, cfg)
	if err != nil {
		free()
		return nil, err
	}

	return c, nil
}

// DiscardCheckpoint deletes ref's bundle; one that is gone already counts as
// deleted.
func (h *Host) DiscardCheckpoint(_ context.Context, ref port.CheckpointRef) error {
	name, err := bundleName(ref)
	if err != nil {
		return err
	}

	if err := os.Remove(filepath.Join(h.base.CheckpointDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("gvx: discard checkpoint: %w", err)
	}

	return nil
}
