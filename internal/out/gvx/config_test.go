//go:build linux || darwin

package gvx_test

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/port"
)

func validConfig() gvx.Config {
	return gvx.Config{
		Platform:      testPlatform(),
		Image:         "/srv/dalbang/desktop.oci.tar",
		LayerCacheDir: "/srv/dalbang/layers",
		VolumeDir:     "/srv/dalbang/computers/c1",
		ControlSocket: "/run/dalbang/c1.sock",
		MemoryBytes:   4 << 30,
		VNCPassword:   rand.Text()[:8],
		Network:       port.DefaultTeamPolicy.Network,
	}
}

func TestConfigValidate_acceptsValid(t *testing.T) {
	cfg := validConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}

	if runtime.GOOS == "linux" {
		cfg.Platform = gvx.PlatformSystrap
	}
	cfg.RestoreDir = "/srv/dalbang/bundles/c1"
	cfg.DNSSocket = "/run/dalbang/dns.sock"

	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() with a restore dir = %v, want nil", err)
	}
}

func TestConfigValidate_rejects(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*gvx.Config)
	}{
		{"unknown platform", func(c *gvx.Config) { c.Platform = "unknown" }},
		{"empty platform", func(c *gvx.Config) { c.Platform = "" }},
		{"relative image", func(c *gvx.Config) { c.Image = "desktop.oci.tar" }},
		{"unclean volume dir", func(c *gvx.Config) { c.VolumeDir = "/srv/dalbang/../etc" }},
		{"empty layer cache", func(c *gvx.Config) { c.LayerCacheDir = "" }},
		{"relative restore dir", func(c *gvx.Config) { c.RestoreDir = "bundles/c1" }},
		{"socket path too long", func(c *gvx.Config) { c.ControlSocket = "/run/" + strings.Repeat("s", 96) }},
		{"relative DNS socket", func(c *gvx.Config) { c.DNSSocket = "run/dns.sock" }},
		{"DNS socket path too long", func(c *gvx.Config) { c.DNSSocket = "/run/" + strings.Repeat("d", 96) }},
		{"no memory limit", func(c *gvx.Config) { c.MemoryBytes = 0 }},
		{"memory below gvx minimum", func(c *gvx.Config) { c.MemoryBytes = 1 << 20 }},
		{"no network policy", func(c *gvx.Config) { c.Network = port.NetworkPolicy{} }},
		{"invalid network rule", func(c *gvx.Config) {
			c.Network = port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"10.0.0.1/8"}}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			tt.mutate(&cfg)

			if err := cfg.Validate(); !errors.Is(err, gvx.ErrInvalidConfig) {
				t.Fatalf("Validate() = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

// Start checks the password before it launches anything, so these return
// without a worker.
func TestStart_refusesAnInvalidVNCPassword(t *testing.T) {
	for name, pw := range map[string]string{
		"too short":         "abc12",
		"past eight bytes":  "abcdefgh9",
		"with a NUL":        "abc\x00defg",
		"with a space":      "abc defg",
		"beyond ASCII":      "abcdéf",
		"with a line break": "abc\ndefg",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := workerConfig(t)
			cfg.VNCPassword = pw

			exits := 0
			cfg.SetOnExit(func() { exits++ })

			if _, err := gvx.Start(t.Context(), cfg); !errors.Is(err, gvx.ErrInvalidConfig) {
				t.Fatalf("Start() = %v, want ErrInvalidConfig", err)
			}

			// Without a worker to wait for, the owner's slot frees at once.
			if exits != 1 {
				t.Errorf("onExit ran %d times, want once", exits)
			}
		})
	}
}

// The worker never needs the VNC password, so the config it reads on stdin
// must not carry it.
func TestConfig_keepsTheVNCPasswordOutOfTheWorkerConfig(t *testing.T) {
	cfg := validConfig()

	payload, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(payload), cfg.VNCPassword) {
		t.Fatalf("the worker config %s holds the VNC password", payload)
	}
}
