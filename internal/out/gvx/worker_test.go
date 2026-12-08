//go:build linux

package gvx_test

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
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
