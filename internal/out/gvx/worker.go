//go:build linux || darwin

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

	watchParentDeath()

	cfg, err := readConfig(stdin)
	if err != nil {
		return err
	}

	if err := prepareWorkerDirs(cfg); err != nil {
		return err
	}

	ln, err := listenControl(ctx, cfg.ControlSocket)
	if err != nil {
		return fmt.Errorf("gvx: worker: listen on control socket: %w", err)
	}

	hostDNS, closeBroker, err := openWorkerDNS(ctx, cfg, ln)
	if err != nil {
		return err
	}
	if closeBroker != nil {
		defer closeBroker()
	}

	sb, err := openSandbox(ctx, sandboxConfig(cfg, hostDNS, ln, out), cfg.RestoreDir)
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

func prepareWorkerDirs(cfg Config) error {
	for _, dir := range []string{cfg.LayerCacheDir, cfg.VolumeDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("gvx: worker: %w", err)
		}
	}

	return nil
}

func openWorkerDNS(ctx context.Context, cfg Config, ln net.Listener) (HostDNS, func(), error) {
	servers, err := hostDNSServers(os.DirFS("/"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return HostDNS{}, nil, errors.Join(fmt.Errorf("gvx: worker: read the host's DNS servers: %w", err), ln.Close())
	}

	hostDNS, closeBroker, err := workerDNS(ctx, cfg, servers)
	if err != nil {
		return HostDNS{}, nil, errors.Join(err, ln.Close())
	}

	return hostDNS, closeBroker, nil
}

// workerDNS resolves through the host DNS broker when the server gave the
// worker one, and directly through the host's flat server list otherwise.
func workerDNS(ctx context.Context, cfg Config, servers []netip.AddrPort) (HostDNS, func(), error) {
	hostDNS := HostDNS{Servers: servers, Lookup: resolver{servers: servers, dial: hostlockdown.DialContext}.lookup}
	if cfg.DNSSocket == "" {
		return hostDNS, nil, nil
	}

	broker, err := dialDNSBroker(ctx, cfg.DNSSocket)
	if err != nil {
		return HostDNS{}, nil, fmt.Errorf("gvx: worker: connect to the host DNS resolver: %w", err)
	}
	hostDNS.Lookup = broker.lookup

	return hostDNS, broker.close, nil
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
// and resolving through hostDNS. Three checks stand
// between a guest and the network, in the order a connection meets them.
// gvx's LAN isolation refuses the host gateway and every private,
// link-local and multicast address, except the private ranges of the
// operator's list; the TCP egress filter then refuses, before gvx dials,
// every address that cfg.LAN does not reach, which takes in the ranges that
// reach no public host, and resets the connection so the guest fails at
// once, not after its own timeout; and each connection that gvx has dialed
// goes through the egress interceptor, which asks cfg.Network and cfg.LAN.
// Every guest DNS query goes through lookupHost, which asks cfg.Network too.
// gvx refuses a NAT policy beside the interceptor or the lookup hook
// (pkg/gvx/config.go), so the decision stays in NetworkPolicy.Admits.
func sandboxConfig(cfg Config, hostDNS HostDNS, ln net.Listener, out io.Writer) gvxsdk.Config {
	servers := make([]string, len(hostDNS.Servers))
	for i, s := range hostDNS.Servers {
		servers[i] = s.String()
	}

	check := egress{policy: cfg.Network, lan: cfg.LAN, lookup: hostDNS.Lookup}

	return gvxsdk.Config{
		Platform:          gvxsdk.PlatformType(cfg.Platform),
		NetworkMode:       gvxsdk.NetModeNAT,
		IsolateLAN:        true,
		IsolateLANAllow:   cfg.LAN.Prefixes(),
		HostDNSServers:    servers,
		TCPEgressFilter:   check.reaches,
		TCPEgressReset:    true,
		UDPEgressFilter:   refuseUDPEgress,
		LookupHost:        check.lookupHost,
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
// off, and gvx's NAT maps UDP per destination (gfire-sigs/gvx#493), so a
// direct WebRTC call between two such NATs fails. The egress interceptor
// checks guest TCP.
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
