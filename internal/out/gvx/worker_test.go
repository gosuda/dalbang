//go:build linux

package gvx_test

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
	"z.gfire.dev/gvx/pkg/netbackend"
)

// workerConfig is a valid config whose files live under a fresh directory.
// Every case below must fail before RunWorker opens a sandbox: gvx would lock
// the test process down.
func workerConfig(t *testing.T) gvx.Config {
	t.Helper()

	dir := t.TempDir()

	sockDir := filepath.Join(dir, "s")
	if err := os.Mkdir(sockDir, 0o700); err != nil {
		t.Fatal(err)
	}

	return gvx.Config{
		Platform:      gvx.PlatformKVM,
		Image:         filepath.Join(dir, "missing.oci.tar"),
		LayerCacheDir: filepath.Join(dir, "layers"),
		VolumeDir:     filepath.Join(dir, "volumes"),
		ControlSocket: filepath.Join(sockDir, "c.sock"),
		MemoryBytes:   1 << 30,
	}
}

func runWorker(t *testing.T, payload string) error {
	t.Helper()

	return gvx.RunWorker(strings.NewReader(payload), &strings.Builder{})
}

func encode(t *testing.T, cfg gvx.Config) string {
	t.Helper()

	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func TestRunWorker_refusesAnUnknownField(t *testing.T) {
	payload := strings.Replace(encode(t, workerConfig(t)), "{", `{"vnc_password_file":"/etc/shadow",`, 1)

	if err := runWorker(t, payload); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("RunWorker() = %v, want an unknown-field error", err)
	}
}

func TestRunWorker_refusesAnInvalidConfig(t *testing.T) {
	cfg := workerConfig(t)
	cfg.Platform = "hvf"

	if err := runWorker(t, encode(t, cfg)); !errors.Is(err, gvx.ErrInvalidConfig) {
		t.Fatalf("RunWorker() = %v, want ErrInvalidConfig", err)
	}
}

func TestRunWorker_refusesASharedSocketDir(t *testing.T) {
	cfg := workerConfig(t)
	if err := os.Chmod(filepath.Dir(cfg.ControlSocket), 0o755); err != nil {
		t.Fatal(err)
	}

	err := runWorker(t, encode(t, cfg))
	if err == nil || !strings.Contains(err.Error(), "only uid") {
		t.Fatalf("RunWorker() = %v, want the private-directory error", err)
	}

	if _, statErr := os.Lstat(cfg.ControlSocket); statErr == nil {
		t.Fatal("RunWorker bound the socket in a directory others can use")
	}
}

func TestRunWorker_keepsAFileAtTheSocketPath(t *testing.T) {
	cfg := workerConfig(t)
	if err := os.WriteFile(cfg.ControlSocket, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := runWorker(t, encode(t, cfg)); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("RunWorker() = %v, want the not-a-socket error", err)
	}

	if got, _ := os.ReadFile(cfg.ControlSocket); string(got) != "data" {
		t.Fatalf("the file at the socket path became %q", got)
	}
}

func TestRunWorker_refusesASocketALiveWorkerServes(t *testing.T) {
	cfg := workerConfig(t)

	ln, err := net.Listen("unix", cfg.ControlSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	if err := runWorker(t, encode(t, cfg)); err == nil || !strings.Contains(err.Error(), "live worker") {
		t.Fatalf("RunWorker() = %v, want the live-worker error", err)
	}

	if _, err := os.Lstat(cfg.ControlSocket); err != nil {
		t.Fatalf("the live socket was removed: %v", err)
	}
}

// TestSandboxConfig_dropsEveryGuestUDPFlow: gvx asks the filter about every
// guest UDP flow that would leave the sandbox, after its LAN isolation has
// refused private and local addresses; the filter must drop the public ones
// too, so no guest process can send UDP past the host. DNS queries to gvx's
// resolver never reach the filter.
func TestSandboxConfig_dropsEveryGuestUDPFlow(t *testing.T) {
	filter := gvx.SandboxConfig(workerConfig(t), nil, io.Discard).UDPEgressFilter
	if filter == nil {
		t.Fatal("the sandbox config sets no UDP egress filter, so gvx relays guest UDP to any public address")
	}

	for _, dst := range []string{
		"1.1.1.1:53",                // a public resolver, past gvx's own
		"8.8.8.8:443",               // QUIC
		"203.0.113.7:123",           // NTP
		"[2606:4700:4700::1111]:53", // IPv6
		"192.0.2.1:51820",           // a tunnel
	} {
		if filter(netip.MustParseAddrPort(dst)) {
			t.Errorf("the UDP egress filter admits %s", dst)
		}
	}
}

// TestSandboxConfig_refusesGuestTCPPastLANIsolation: gvx's LAN isolation
// admits every address that netip does not call private, link-local or
// multicast, so a guest could reach tailnets, cloud metadata and private
// IPv4 hosts behind NAT64 or 6to4. The sandbox policy must refuse those, and
// still admit public hosts, gvx's resolver and the RFB tunnel into the guest.
func TestSandboxConfig_refusesGuestTCPPastLANIsolation(t *testing.T) {
	cfg := gvx.SandboxConfig(workerConfig(t), nil, io.Discard).NetworkPolicy
	if cfg == nil {
		t.Fatal("the sandbox config sets no NAT policy, so guest TCP reaches every address LAN isolation admits")
	}

	compiled, err := netbackend.CompileNATPolicy(cfg)
	if err != nil {
		t.Fatalf("CompileNATPolicy: %v", err)
	}

	policy := netbackend.NewNATPolicy(compiled, netip.AddrPort{})
	guest := netip.MustParseAddr("10.0.2.15")

	egress := func(proto uint8, dst string) netbackend.NATPolicyFlow {
		ap := netip.MustParseAddrPort(dst)

		return netbackend.NATPolicyFlow{Direction: netbackend.NATPolicyEgress, Protocol: proto, Guest: guest, Remote: ap.Addr(), Port: ap.Port(), PortKnown: true}
	}

	const tcp, udp = 6, 17

	for _, dst := range []string{
		"100.101.2.3:22",          // a tailnet host
		"100.100.100.200:80",      // Alibaba Cloud metadata
		"198.18.0.1:80",           // a fake-IP proxy address
		"[64:ff9b::a00:1]:80",     // 10.0.0.1 through NAT64
		"[64:ff9b:1::a00:1]:80",   // 10.0.0.1 through local-use NAT64
		"[2002:a00:1::1]:80",      // 10.0.0.1 through 6to4
		"[2002:6464:64c8::1]:443", // 100.100.100.200 through 6to4
	} {
		if policy.Allows(egress(tcp, dst)) {
			t.Errorf("the policy admits guest TCP to %s", dst)
		}
	}

	for _, flow := range []netbackend.NATPolicyFlow{
		egress(tcp, "93.184.215.14:443"),
		egress(tcp, "[2606:4700::6810:84e5]:443"),
		egress(udp, "10.0.2.3:53"),
		{Direction: netbackend.NATPolicyIngress, Protocol: tcp, Guest: netip.MustParseAddr("127.0.0.1"), Remote: netip.MustParseAddr("127.0.0.1"), Port: 5901, PortKnown: true},
	} {
		if !policy.Allows(flow) {
			t.Errorf("the policy refuses %+v", flow)
		}
	}
}
