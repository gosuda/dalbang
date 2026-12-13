//go:build linux || darwin

// Package gvx runs one dalbang computer, a Linux desktop, inside a gvx
// sandbox. The sandbox locks its whole host process for good, so each
// computer lives in its own worker subprocess (RunWorker), and the unlocked
// server drives it over the gvx control protocol (Start and Computer).
package gvx

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"

	gvxsdk "z.gfire.dev/gvx/pkg/gvx"

	"gosuda.org/dalbang/internal/port"
)

// ErrInvalidConfig marks a Config that Validate rejects.
var ErrInvalidConfig = errors.New("gvx: invalid computer config")

// Platform is the gvx execution backend of a computer.
type Platform string

// The backends gvx offers on the host operating systems dalbang supports.
const (
	PlatformKVM     Platform = "kvm"
	PlatformSystrap Platform = "systrap"
	PlatformHVF     Platform = "hvf"
)

func validPlatform(p Platform) bool {
	if runtime.GOOS == "darwin" {
		return runtime.GOARCH == "arm64" && p == PlatformHVF
	}

	return p == PlatformKVM || p == PlatformSystrap
}

func validPlatformNames() string {
	if runtime.GOOS == "darwin" {
		if runtime.GOARCH != "arm64" {
			return "none; gvx's hvf backend needs Apple silicon"
		}

		return `"hvf"`
	}

	return `"kvm" or "systrap"`
}

// maxSocketPath is the limit gvx's control.Listen puts on a Unix socket path,
// a little under the 108-byte sun_path of Linux.
const maxSocketPath = 100

// Config describes one computer. Start sends it to the worker as JSON on
// stdin, all but the VNC password, which only Start uses.
type Config struct {
	Platform Platform `json:"platform"`
	// Image is the path of the desktop OCI archive.
	Image string `json:"image"`
	// LayerCacheDir holds the EROFS layers gvx compiles from the image. Share
	// it between computers: the first boot of an image fills it.
	LayerCacheDir string `json:"layer_cache_dir"`
	// VolumeDir holds this computer's named volumes, the ones mounted at
	// /home/ubuntu and /workspace. Only one worker may use it at a time.
	VolumeDir string `json:"volume_dir"`
	// ControlSocket is the Unix socket the worker serves control on. Its
	// directory must be private to the user (mode 0700).
	ControlSocket string `json:"control_socket"`
	// DNSSocket, when set, is the Unix socket the unlocked server serves the
	// operating system's DNS resolver on. The worker connects before lockdown.
	DNSSocket string `json:"dns_socket,omitempty"`
	// MemoryBytes caps the guest; the sandbox kills a guest that passes it.
	MemoryBytes int64 `json:"memory_bytes"`
	// Network is the policy every new guest TCP connection is checked
	// against, for the life of the worker.
	Network port.NetworkPolicy `json:"network"`
	// LAN is the operator's list of private ranges the guest may reach,
	// where Network admits them. Every worker of a server gets the same.
	LAN port.LANAllowlist `json:"lan_allowlist"`
	// VNCPassword is the password of the guest VNC server on port 5901,
	// which reaches the guest only as a root-owned password file. A restore
	// writes it too, so a restored computer takes the password of its Config.
	VNCPassword string `json:"-"`
	// RestoreDir, when set, is a directory with an unpacked checkpoint bundle
	// (see UnpackBundle); the computer resumes from it instead of booting.
	// The rest of the Config must match the computer that was checkpointed.
	RestoreDir string `json:"restore_dir,omitempty"`
	// CheckpointDir is where Checkpoint saves the bundle, as a file named by
	// the CheckpointRef it returns. Only Start uses it: the worker streams
	// the bundle and never writes it.
	CheckpointDir string `json:"-"`
	// Checkpoints seals each bundle Checkpoint saves, with the key of the
	// computer's owner. Start refuses a Config without it, so no bundle is
	// written in plaintext.
	Checkpoints port.CheckpointSealer `json:"-"`
	// onExit, when set, runs once: after the worker Start launched has
	// exited, or before Start returns when it launched none.
	onExit func()
	// Log receives the output of the worker and of the guest's init, a
	// record at debug level for each line. Nil discards it.
	Log *slog.Logger `json:"-"`
}

// Validate reports the first field the worker could not run with.
func (c Config) Validate() error {
	if !validPlatform(c.Platform) {
		return fmt.Errorf("%w: platform %q, want %s", ErrInvalidConfig, c.Platform, validPlatformNames())
	}

	if err := c.checkPaths(); err != nil {
		return err
	}

	if len(c.ControlSocket) > maxSocketPath {
		return fmt.Errorf("%w: control socket path has %d bytes, limit %d", ErrInvalidConfig, len(c.ControlSocket), maxSocketPath)
	}

	if len(c.DNSSocket) > maxSocketPath {
		return fmt.Errorf("%w: DNS socket path has %d bytes, limit %d", ErrInvalidConfig, len(c.DNSSocket), maxSocketPath)
	}

	if c.MemoryBytes < gvxsdk.MinMemoryLimit {
		return fmt.Errorf("%w: memory limit %d bytes, want at least %d", ErrInvalidConfig, c.MemoryBytes, gvxsdk.MinMemoryLimit)
	}

	if err := c.Network.Validate(); err != nil {
		return fmt.Errorf("%w: network policy: %w", ErrInvalidConfig, err)
	}

	return nil
}

// checkPaths reports the first of c's paths that is not clean and
// absolute.
func (c Config) checkPaths() error {
	paths := []struct{ name, path string }{
		{"image", c.Image},
		{"layer cache dir", c.LayerCacheDir},
		{"volume dir", c.VolumeDir},
		{"control socket", c.ControlSocket},
	}
	if c.RestoreDir != "" {
		paths = append(paths, struct{ name, path string }{"restore dir", c.RestoreDir})
	}
	if c.DNSSocket != "" {
		paths = append(paths, struct{ name, path string }{"DNS socket", c.DNSSocket})
	}

	for _, p := range paths {
		if !filepath.IsAbs(p.path) || filepath.Clean(p.path) != p.path {
			return fmt.Errorf("%w: %s %q is not a clean absolute path", ErrInvalidConfig, p.name, p.path)
		}
	}

	return nil
}

// validVNCPassword keeps the password to the eight bytes VNC authentication
// keys DES with, above the six-byte floor of TigerVNC's vncpasswd, in
// printable ASCII without spaces.
func validVNCPassword(pw string) error {
	if len(pw) < 6 || len(pw) > 8 {
		return fmt.Errorf("%w: VNC password has %d bytes, want 6 to 8", ErrInvalidConfig, len(pw))
	}

	for _, b := range []byte(pw) {
		if b <= ' ' || b > '~' {
			return fmt.Errorf("%w: VNC password holds byte %#x, want printable ASCII without spaces", ErrInvalidConfig, b)
		}
	}

	return nil
}
