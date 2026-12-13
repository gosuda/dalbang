//go:build linux || darwin

package gvx_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/port"
)

// workerConfig is a valid config whose files live under a fresh directory.
// Every case below must fail before RunWorker opens a sandbox: gvx would lock
// the test process down.
func workerConfig(t *testing.T) gvx.Config {
	t.Helper()

	dir := shortDir(t)

	sockDir := filepath.Join(dir, "s")
	if err := os.Mkdir(sockDir, 0o700); err != nil {
		t.Fatal(err)
	}

	return gvx.Config{
		Platform:      testPlatform(),
		Image:         filepath.Join(dir, "missing.oci.tar"),
		LayerCacheDir: filepath.Join(dir, "layers"),
		VolumeDir:     filepath.Join(dir, "volumes"),
		ControlSocket: filepath.Join(sockDir, "c.sock"),
		MemoryBytes:   1 << 30,
		Network:       port.DefaultTeamPolicy.Network,
	}
}

func noLookup(context.Context, string) ([]netip.Addr, error) {
	return nil, errors.New("the test did not expect a DNS lookup")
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

// TestRunWorker_refusesALANRangeTheServerWouldRefuse: the worker reads its
// LAN list through the same checks as the server's config, so no range of
// loopback, link-local, public or the guest's own network gets past a
// config another process wrote; its payload fails before any sandbox opens.
func TestRunWorker_refusesALANRangeTheServerWouldRefuse(t *testing.T) {
	for _, rng := range []string{"8.8.8.0/24", "127.0.0.0/8", "169.254.0.0/16", "10.0.2.0/24"} {
		var fields map[string]any
		if err := json.Unmarshal([]byte(encode(t, workerConfig(t))), &fields); err != nil {
			t.Fatal(err)
		}

		fields["lan_allowlist"] = []string{rng}

		payload, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}

		if err := runWorker(t, string(payload)); err == nil || !strings.Contains(err.Error(), "lan_allowlist") {
			t.Errorf("RunWorker() with the range %s = %v, want a refusal of lan_allowlist", rng, err)
		}
	}
}

func TestRunWorker_refusesAnInvalidConfig(t *testing.T) {
	cfg := workerConfig(t)
	cfg.Platform = "unknown"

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
	filter := gvx.SandboxConfig(workerConfig(t), gvx.HostDNS{Lookup: noLookup}, nil, io.Discard).UDPEgressFilter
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

// TestSandboxConfig_routesGuestTCPThroughTheEgressCheck: gvx relays guest
// TCP straight to its address without a stream interceptor, and lets no NAT
// policy stand beside one, so the config must carry the interceptor and no
// policy. Queries the hook does not answer must go to the same flat servers
// a direct lookup would use; A and AAAA queries use hostDNS's lookup path.
func TestSandboxConfig_routesGuestTCPThroughTheEgressCheck(t *testing.T) {
	dns := []netip.AddrPort{netip.MustParseAddrPort("127.0.0.53:53"), netip.MustParseAddrPort("192.0.2.53:53")}

	cfg := gvx.SandboxConfig(workerConfig(t), gvx.HostDNS{Servers: dns, Lookup: noLookup}, nil, io.Discard)
	if cfg.StreamInterceptor == nil {
		t.Error("the sandbox config sets no stream interceptor, so guest TCP reaches every address LAN isolation admits")
	}

	if cfg.NetworkPolicy != nil {
		t.Error("the sandbox config sets a NAT policy beside the interceptor, which gvx refuses")
	}

	if !cfg.IsolateLAN {
		t.Error("the sandbox config turns LAN isolation off, so the host would dial private addresses that no list holds")
	}

	if want := []string{"127.0.0.53:53", "192.0.2.53:53"}; !slices.Equal(cfg.HostDNSServers, want) {
		t.Errorf("HostDNSServers = %q, want %q", cfg.HostDNSServers, want)
	}
}
