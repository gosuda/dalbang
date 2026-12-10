//go:build linux

package gvx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	gvxsdk "z.gfire.dev/gvx/pkg/gvx"
	"z.gfire.dev/gvx/pkg/hostlockdown"
)

// maxConfigBytes bounds the config the worker reads before it validates it.
const maxConfigBytes = 64 << 10

// The computer's two named volumes and the home they hold.
const (
	homeVolume      = "home"
	workspaceVolume = "workspace"
	homeDir         = "/home/ubuntu"
	workspaceDir    = "/workspace"
)

// RunWorker is the "dalbang computer" subcommand: it reads a Config as JSON
// from stdin and runs that computer until the guest ends or the process gets
// SIGTERM or SIGINT. It takes over the process: gvx locks the whole process
// for good once the sandbox exists, so RunWorker opens every host handle
// first and must be the only sandbox in its process. Guest output goes to out.
func RunWorker(stdin io.Reader, out io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	cfg, err := readConfig(stdin)
	if err != nil {
		return err
	}

	for _, dir := range []string{cfg.LayerCacheDir, cfg.VolumeDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("gvx: worker: %w", err)
		}
	}

	ln, err := listenControl(ctx, cfg.ControlSocket)
	if err != nil {
		return fmt.Errorf("gvx: worker: listen on control socket: %w", err)
	}

	dns, err := hostDNSServers(os.DirFS("/"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(fmt.Errorf("gvx: worker: read the host's DNS servers: %w", err), ln.Close())
	}

	sb, err := openSandbox(ctx, sandboxConfig(cfg, dns, ln, out), cfg.RestoreDir)
	if err != nil {
		return err
	}

	serveErr := serve(ctx, sb)

	// Close flushes the volumes, so it runs on every path out.
	if err := sb.Close(); err != nil {
		return errors.Join(serveErr, fmt.Errorf("gvx: worker: close sandbox: %w", err))
	}

	return serveErr
}

// listenControl binds the control socket where only this user can reach it:
// the socket is mode 0600 in a directory that must already be private.
func listenControl(ctx context.Context, path string) (net.Listener, error) {
	if err := privateDir(filepath.Dir(path)); err != nil {
		return nil, err
	}

	if err := removeStaleSocket(ctx, path); err != nil {
		return nil, err
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}

	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(err, ln.Close())
	}

	return ln, nil
}

// removeStaleSocket deletes the socket a killed worker left behind, and
// refuses one that a live worker still serves.
func removeStaleSocket(ctx context.Context, path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	if fi.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%s exists and is not a socket", path)
	}

	probeCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()

	var d net.Dialer

	conn, err := d.DialContext(probeCtx, "unix", path)
	if err != nil {
		return os.Remove(path)
	}
	defer conn.Close()

	return fmt.Errorf("%s is served by a live worker", path)
}

func privateDir(path string) error {
	dir, err := os.Lstat(path)
	if err != nil {
		return err
	}

	st, ok := dir.Sys().(*syscall.Stat_t)
	if !dir.IsDir() || dir.Mode().Perm()&0o077 != 0 || !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s must be a directory that only uid %d can use", path, os.Getuid())
	}

	return nil
}

func readConfig(r io.Reader) (Config, error) {
	dec := json.NewDecoder(io.LimitReader(r, maxConfigBytes))
	dec.DisallowUnknownFields()

	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("gvx: worker: decode config: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// openSandbox boots the sandbox, or restores it from restoreDir; gvx
// applies the host lockdown inside New and Restore, after it has opened the
// image, volumes and listener. A checkpoint records neither the UDP egress
// filter nor the stream interceptor, so Restore gets the same config as
// New.
func openSandbox(ctx context.Context, sbCfg gvxsdk.Config, restoreDir string) (*gvxsdk.Sandbox, error) {
	if restoreDir != "" {
		sb, err := gvxsdk.Restore(ctx, sbCfg, gvxsdk.RestoreOptions{Dir: restoreDir})
		if err != nil {
			return nil, fmt.Errorf("gvx: worker: restore from %s: %w", restoreDir, err)
		}

		return sb, nil
	}

	sb, err := gvxsdk.New(ctx, sbCfg)
	if err != nil {
		return nil, fmt.Errorf("gvx: worker: boot: %w", err)
	}

	return sb, nil
}

// sandboxConfig is the gvx config of cfg's computer, serving control on ln
// and resolving through the host's DNS servers dns. Every guest TCP
// connection goes through the egress interceptor, which asks cfg.Network
// and cfg.LAN; gvx refuses a NAT policy beside an interceptor
// (pkg/gvx/config.go), so Admits refuses the non-public ranges LAN
// isolation lets through.
//
// gvx has one switch for the LAN, IsolateLAN, and no way to exempt a range
// from it: with it on, resolveOutboundTarget refuses the gateway and every
// private, link-local and multicast address before the dial, so the
// interceptor never sees a listed address. A computer of a server with an
// operator list therefore runs with it off, and the interceptor is then the
// only check of the private ranges: Admits refuses every private address
// the list does not hold, the loopback the gateway maps to included.
// gfire-sigs/gvx#489 adds IsolateLANAllow; once dalbang's gvx pin carries
// it, isolation stays on and takes the list instead.
func sandboxConfig(cfg Config, dns []netip.AddrPort, ln net.Listener, out io.Writer) gvxsdk.Config {
	servers := make([]string, len(dns))
	for i, s := range dns {
		servers[i] = s.String()
	}

	check := egress{policy: cfg.Network, lan: cfg.LAN, lookup: resolver{servers: dns, dial: hostlockdown.DialContext}.lookup}

	return gvxsdk.Config{
		Platform:          gvxsdk.PlatformType(cfg.Platform),
		NetworkMode:       gvxsdk.NetModeNAT,
		IsolateLAN:        cfg.LAN.Empty(),
		HostDNSServers:    servers,
		UDPEgressFilter:   refuseUDPEgress,
		StreamInterceptor: check.intercept,
		OCIImage:          cfg.Image,
		OCICacheDir:       cfg.LayerCacheDir,
		VolumeDir:         cfg.VolumeDir,
		Mounts: []gvxsdk.Mount{
			{Kind: gvxsdk.MountVolume, VolumeName: homeVolume, GuestPath: homeDir},
			{Kind: gvxsdk.MountVolume, VolumeName: workspaceVolume, GuestPath: workspaceDir},
		},
		Resources: gvxsdk.Resources{MemoryBytes: cfg.MemoryBytes},
		Envv:      desktopEnv(),
		// PID 1 only reaps the processes Start launches, so the image's
		// entrypoint never runs.
		Argv:   []string{"/usr/bin/tini", "--", "sleep", "infinity"},
		Stdout: out,
		Stderr: out,
		// No token: on a Unix socket gvx admits only peers of the same uid.
		ControlListener: ln,
	}
}

// refuseUDPEgress drops every guest UDP flow that would leave the sandbox,
// whatever its address. The guest needs none: gvx answers DNS queries to its
// resolver at 10.0.2.3:53 without asking the filter, Chromium runs with QUIC
// off, and WebRTC does not work under gVisor. The egress interceptor checks
// guest TCP.
func refuseUDPEgress(netip.AddrPort) bool { return false }

// serve runs the guest and the control server until the guest ends. A guest
// killed by ctx is not an error; any other non-zero status is, and a Stop
// through the control socket shows up as one (Computer.Stop expects that).
func serve(ctx context.Context, sb *gvxsdk.Sandbox) error {
	serveCtx, stopServing := context.WithCancel(ctx)
	defer stopServing()

	var (
		server   sync.WaitGroup
		serveErr error
	)

	server.Go(func() { serveErr = sb.ServeControl(serveCtx) })

	status, runErr := sb.Run(ctx)

	// Let the client read the reply to a stop or checkpoint call before the
	// socket goes away.
	drainCtx, cancelDrain := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	shutdownErr := sb.ShutdownControl(drainCtx)

	cancelDrain()
	stopServing()

	server.Wait()

	if errors.Is(serveErr, context.Canceled) || errors.Is(serveErr, gvxsdk.ErrSandboxClosing) {
		serveErr = nil
	}

	err := errors.Join(runErr, shutdownErr, serveErr)
	if err != nil {
		return fmt.Errorf("gvx: worker: %w", err)
	}

	if status != 0 && ctx.Err() == nil {
		return fmt.Errorf("gvx: worker: guest exited with status %d", status)
	}

	return nil
}
