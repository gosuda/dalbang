//go:build linux || darwin

package gvx

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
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
	// LAN is the private ranges every computer may reach; empty by
	// default, which isolates the guests from every private address.
	LAN port.LANAllowlist
	// Log receives the output of every worker and guest init at debug
	// level, each line with the owner of its computer. Nil discards it.
	Log *slog.Logger
}

// Host runs each owner's computer in a worker of its own, with the owner's
// volumes under Dir. It implements port.ComputerHost.
type Host struct {
	base        Config // the fields every computer shares
	volumes     string
	checkpoints string
	restores    string
	sockets     string
	dnsSockets  string
	log         *slog.Logger
	// launch starts a configured computer: Start, which tests replace.
	launch func(context.Context, Config) (*Computer, error)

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
			LAN:           cfg.LAN,
		},
		volumes:     filepath.Join(dir, "volumes"),
		checkpoints: filepath.Join(dir, "checkpoints"),
		restores:    filepath.Join(dir, "restore"),
		sockets:     hostSocketDir(dir),
		dnsSockets:  hostDNSSocketDir(dir),
		log:         cmp.Or(cfg.Log, slog.New(slog.DiscardHandler)),
		launch:      Start,
		running:     make(map[port.AccountID]bool),
	}

	if err := h.config(port.ComputerSpec{Policy: port.DefaultTeamPolicy}, "").Validate(); err != nil {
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

	for _, d := range []string{dir, h.base.LayerCacheDir, h.checkpoints, h.volumes, h.restores, h.sockets} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}

	if err := h.prepareSocketDirs(); err != nil {
		return err
	}

	partial, err := filepath.Glob(filepath.Join(h.checkpoints, "*", savePrefix+"*"))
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

func (h *Host) prepareSocketDirs() error {
	dirs := []string{h.sockets}
	if h.dnsSockets != "" {
		dirs = append(dirs, h.dnsSockets)
	}

	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := privateDir(dir); err != nil {
			return err
		}
	}

	return nil
}

// config is the Config of spec's computer. The control socket gets a fresh
// name for each start, so a worker that is still going away never shares
// one with its successor.
func (h *Host) config(spec port.ComputerSpec, restoreDir string) Config {
	cfg := h.base
	cfg.VolumeDir = filepath.Join(h.volumes, ownerKey(spec.Owner))
	cfg.CheckpointDir = h.checkpointDir(spec.Owner)
	cfg.ControlSocket = filepath.Join(h.sockets, rand.Text()[:12]+".sock")
	if h.dnsSockets != "" {
		cfg.DNSSocket = filepath.Join(h.dnsSockets, rand.Text()[:12]+".sock")
	}
	cfg.VNCPassword = spec.ScreenPassword
	cfg.Network = spec.Policy.Network
	cfg.RestoreDir = restoreDir
	cfg.Checkpoints = spec.Checkpoints
	cfg.Log = h.log.With("owner", spec.Owner)

	return cfg
}

// checkpointDir holds owner's bundles and no one else's, so a restore that
// looks only there cannot resume another owner's computer.
func (h *Host) checkpointDir(owner port.AccountID) string {
	return filepath.Join(h.checkpoints, ownerKey(owner))
}

// ownerKey names owner's directories without putting the account ID in a
// path.
func ownerKey(owner port.AccountID) string {
	sum := sha256.Sum256([]byte(owner))
	return hex.EncodeToString(sum[:16])
}

// Boot starts spec.Owner's computer cold from its volumes.
func (h *Host) Boot(ctx context.Context, spec port.ComputerSpec) (port.Computer, error) {
	return h.start(ctx, spec, "")
}

// Restore resumes spec.Owner's computer from ref. The bundle file is gone
// before anything can fail, which uses ref up as the port requires. A ref
// that another owner's computer saved is not found, and its bundle stays.
// The bundle opens only with the owner's key, spec.Checkpoints.
func (h *Host) Restore(ctx context.Context, spec port.ComputerSpec, ref port.CheckpointRef) (port.Computer, error) {
	dir, err := h.unpack(h.checkpointDir(spec.Owner), ref, spec.Checkpoints)
	if err != nil {
		return nil, fmt.Errorf("gvx: restore: %w", err)
	}

	return h.start(ctx, spec, dir)
}

// unpack moves ref's bundle out of checkpoints, opens it with sealer, and
// unpacks it into a fresh restore directory, which it returns. gvx restores
// only from files, so the directory holds the bundle in plaintext until the
// worker has read it; start removes it then.
func (h *Host) unpack(checkpoints string, ref port.CheckpointRef, sealer port.CheckpointSealer) (string, error) {
	name, err := bundleName(ref)
	if err != nil {
		return "", err
	}

	f, err := os.OpenInRoot(checkpoints, name)
	if err != nil {
		return "", err
	}
	defer f.Close()

	// The open file stays readable after the unlink.
	if err := os.Remove(filepath.Join(checkpoints, name)); err != nil {
		return "", err
	}

	if sealer == nil {
		return "", errors.New("no checkpoint sealer to open the bundle")
	}

	bundle, err := sealer.Open(f)
	if err != nil {
		return "", err
	}

	dir, err := os.MkdirTemp(h.restores, "r")
	if err != nil {
		return "", err
	}

	if err := UnpackBundle(bundle, dir); err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}

	return dir, nil
}

// start runs spec's computer unless the owner's computer runs already. The
// owner's slot is freed only once the worker has exited, since until then
// it may still use the volumes. restoreDir goes once a started worker has
// read it, and otherwise with the slot: a failed launch's worker that
// outlives its kill may still read it, and launch runs onExit itself when
// it started no worker.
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

	if spec.Checkpoints == nil {
		free()
		return nil, fmt.Errorf("%w: the computer of %s has no checkpoint sealer", ErrInvalidConfig, spec.Owner)
	}

	cfg := h.config(spec, restoreDir)
	cfg.onExit = free

	if err := os.MkdirAll(cfg.CheckpointDir, 0o700); err != nil {
		free()
		return nil, fmt.Errorf("gvx: checkpoint dir: %w", err)
	}

	c, err := h.launch(ctx, cfg)
	if err != nil {
		return nil, err
	}

	// Start returns a restored computer only once its worker answered a
	// control call, which it serves after gvx's Restore has read the whole
	// bundle and closed its files (pkg/gvx/restore.go at the pinned gvx).
	// So the unpacked checkpoint, the guest's memory in plaintext, goes now
	// rather than when the computer stops.
	if restoreDir != "" {
		if err := os.RemoveAll(restoreDir); err != nil {
			return nil, errors.Join(fmt.Errorf("gvx: remove the restored checkpoint: %w", err), c.Stop(ctx))
		}
	}

	return c, nil
}

// DiscardCheckpoint deletes ref's bundle, in whichever owner's directory it
// is; one that is gone already counts as deleted.
func (h *Host) DiscardCheckpoint(_ context.Context, ref port.CheckpointRef) error {
	name, err := bundleName(ref)
	if err != nil {
		return err
	}

	owners, err := os.ReadDir(h.checkpoints)
	if err != nil {
		return fmt.Errorf("gvx: discard checkpoint: %w", err)
	}

	for _, owner := range owners {
		if !owner.IsDir() {
			continue
		}

		err := os.Remove(filepath.Join(h.checkpoints, owner.Name(), name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("gvx: discard checkpoint: %w", err)
		}
	}

	return nil
}

// DestroyVolumes deletes owner's volume directory, unless owner's computer
// runs: its worker holds the volumes open until it exits. It holds owner's
// slot while it deletes, so no computer of owner starts on half-deleted
// volumes.
func (h *Host) DestroyVolumes(_ context.Context, owner port.AccountID) error {
	h.mu.Lock()
	busy := h.running[owner]
	if !busy {
		h.running[owner] = true
	}
	h.mu.Unlock()

	if busy {
		return fmt.Errorf("gvx: destroy volumes: the computer of %s is running", owner)
	}

	defer func() {
		h.mu.Lock()
		delete(h.running, owner)
		h.mu.Unlock()
	}()

	if err := os.RemoveAll(filepath.Join(h.volumes, ownerKey(owner))); err != nil {
		return fmt.Errorf("gvx: destroy volumes: %w", err)
	}

	return nil
}
