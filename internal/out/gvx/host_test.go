//go:build linux || darwin

package gvx_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/port"
)

// testSocketDir is where newHost put its control sockets on this platform.
func testSocketDir(dataDir string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(os.TempDir(), "dalbang-run-"+strconv.Itoa(os.Getuid()))
	}

	return filepath.Join(dataDir, "run")
}

// newHost is a host under a fresh directory whose image is an empty file, so
// a computer it starts fails before its desktop runs. Its workers log to log.
func newHost(t *testing.T, log *slog.Logger) (*gvx.Host, string) {
	t.Helper()

	return newHostWith(t, log, port.LANAllowlist{})
}

// newHostWith is newHost for computers that may reach the ranges lan.
func newHostWith(t *testing.T, log *slog.Logger, lan port.LANAllowlist) (*gvx.Host, string) {
	t.Helper()

	// The control socket path must stay under 100 bytes; t.TempDir can be long.
	dir, err := os.MkdirTemp("/tmp", "h")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	image := filepath.Join(dir, "desktop.oci.tar")
	if err := os.WriteFile(image, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	h, err := gvx.NewHost(gvx.HostConfig{Platform: testPlatform(), Image: image, Dir: filepath.Join(dir, "c"), MemoryBytes: 1 << 30, LAN: lan, Log: log})
	if err != nil {
		t.Fatalf("NewHost() = %v", err)
	}

	return h, filepath.Join(dir, "c")
}

var errLaunch = errors.New("launch refused by the test")

// saveBundle stores a well-formed bundle where a Checkpoint of ada's
// computer would, the checkpoint dir h gives that computer.
func saveBundle(t *testing.T, h *gvx.Host) port.CheckpointRef {
	t.Helper()

	var dir string

	h.SetLaunch(func(_ context.Context, cfg gvx.Config) (*gvx.Computer, error) {
		dir = cfg.CheckpointDir
		cfg.OnExit()()

		return nil, errLaunch
	})
	defer h.SetLaunch(gvx.Start)

	if _, err := h.Boot(t.Context(), spec(t, "ada")); !errors.Is(err, errLaunch) {
		t.Fatalf("Boot() = %v, want the launch error", err)
	}

	ref, err := gvx.StoreBundle(dir, func(w io.Writer) error {
		sealed, err := sealerOf(t, "ada").Seal(w)
		if err != nil {
			return err
		}

		_, err = bundleTar(t, fullBundle()...).WriteTo(sealed)

		return errors.Join(err, sealed.Close())
	})
	if err != nil {
		t.Fatalf("StoreBundle() = %v", err)
	}

	return ref
}

// files lists every entry under dir that is not a directory.
func files(t *testing.T, dir string) []string {
	t.Helper()

	var found []string

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found = append(found, path)
		}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return found
}

// sealers holds each owner's checkpoint key for the life of the test
// binary, as storage keeps an account's key.
var sealers sync.Map

func sealerOf(t *testing.T, owner port.AccountID) gvx.Sealer {
	t.Helper()

	s, _ := sealers.LoadOrStore(owner, gvx.NewSealer(t))

	return s.(gvx.Sealer)
}

func spec(t *testing.T, owner port.AccountID) port.ComputerSpec {
	t.Helper()

	return port.ComputerSpec{Owner: owner, ScreenPassword: rand.Text()[:8], Checkpoints: sealerOf(t, owner), Policy: port.DefaultTeamPolicy}
}

// TestHost_restoreUsesUpTheCheckpoint: a restore that fails still uses its
// ref up, as the port requires, and leaves no bundle, unpacked state or
// socket behind; a second restore of the ref is refused.
func TestHost_restoreUsesUpTheCheckpoint(t *testing.T) {
	h, dir := newHost(t, nil)
	ref := saveBundle(t, h)

	if _, err := h.Restore(t.Context(), spec(t, "ada"), ref); err == nil {
		t.Fatal("Restore() from an image that does not load succeeded")
	}

	if left := files(t, dir); len(left) != 0 {
		t.Errorf("after the failed restore the host dir holds %q", left)
	}

	if _, err := h.Restore(t.Context(), spec(t, "ada"), ref); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("second Restore() = %v, want the checkpoint gone", err)
	}
}

// TestHost_restoredComputerKeepsNoPlaintextCheckpoint: once a restored
// computer has started, its unpacked checkpoint, the guest's memory in
// plaintext, is gone from the disk while the computer runs.
func TestHost_restoredComputerKeepsNoPlaintextCheckpoint(t *testing.T) {
	h, _ := newHost(t, nil)
	ref := saveBundle(t, h)

	var worker gvx.Config

	h.SetLaunch(func(_ context.Context, cfg gvx.Config) (*gvx.Computer, error) {
		worker = cfg

		return nil, nil
	})

	if _, err := h.Restore(t.Context(), spec(t, "ada"), ref); err != nil {
		t.Fatalf("Restore() = %v", err)
	}

	if _, err := os.Stat(worker.RestoreDir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("while the restored computer runs, its restore dir: %v, want it gone", err)
	}
}

// TestHost_discardCheckpoint deletes the bundle, and discarding it again
// succeeds.
func TestHost_discardCheckpoint(t *testing.T) {
	h, dir := newHost(t, nil)
	ref := saveBundle(t, h)

	for range 2 {
		if err := h.DiscardCheckpoint(t.Context(), ref); err != nil {
			t.Fatalf("DiscardCheckpoint() = %v", err)
		}
	}

	if left := files(t, dir); len(left) != 0 {
		t.Errorf("after the discard the host dir holds %q", left)
	}
}

// TestHost_refusesRefsItDidNotMake: a ref comes back from storage, so one
// shaped like a path must not reach a file outside the checkpoints.
func TestHost_refusesRefsItDidNotMake(t *testing.T) {
	h, dir := newHost(t, nil)

	victim := filepath.Join(dir, "victim.tar")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, ref := range []port.CheckpointRef{"", "../victim", "../../c/victim", port.CheckpointRef(strings.Repeat("a", 26))} {
		if err := h.DiscardCheckpoint(t.Context(), ref); err == nil {
			t.Errorf("DiscardCheckpoint(%q) succeeded", ref)
		}

		if _, err := h.Restore(t.Context(), spec(t, "ada"), ref); err == nil {
			t.Errorf("Restore(%q) succeeded", ref)
		}
	}

	if _, err := os.Stat(victim); err != nil {
		t.Errorf("the file outside the checkpoints: %v", err)
	}
}

// TestStoreBundle_failedSaveLeavesNothing: a save that fails midway leaves
// no file a later restore could take for a bundle.
func TestStoreBundle_failedSaveLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	broken := errors.New("stream broke")

	_, err := gvx.StoreBundle(dir, func(w io.Writer) error {
		_, _ = w.Write([]byte("partial"))
		return broken
	})
	if !errors.Is(err, broken) {
		t.Fatalf("StoreBundle() = %v, want the write error", err)
	}

	if left := files(t, dir); len(left) != 0 {
		t.Errorf("the failed save left %q", left)
	}
}

// TestNewHost_refuses a host its workers could not run under, before any
// computer starts.
func TestNewHost_refuses(t *testing.T) {
	dir := shortDir(t)

	image := filepath.Join(dir, "desktop.oci.tar")
	if err := os.WriteFile(image, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	valid := gvx.HostConfig{Platform: testPlatform(), Image: image, Dir: filepath.Join(dir, "c"), MemoryBytes: 1 << 30}

	type hostCase struct {
		name   string
		mutate func(*gvx.HostConfig)
	}
	cases := []hostCase{
		{"missing image", func(c *gvx.HostConfig) { c.Image = filepath.Join(dir, "missing.oci.tar") }},
		{"unknown platform", func(c *gvx.HostConfig) { c.Platform = "unknown" }},
		{"memory below the gvx minimum", func(c *gvx.HostConfig) { c.MemoryBytes = 1 << 20 }},
	}
	if runtime.GOOS == "linux" {
		cases = append(cases, hostCase{"socket path too long", func(c *gvx.HostConfig) { c.Dir = filepath.Join("/", strings.Repeat("d", 90)) }})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)

			if _, err := gvx.NewHost(cfg); err == nil {
				t.Fatal("NewHost() succeeded")
			}
		})
	}

	if _, err := os.Stat(filepath.Join("/", strings.Repeat("d", 90))); err == nil {
		t.Error("NewHost created the directory of a host it refused")
	}
}

// TestHost_restoreRefusesAnotherOwnersCheckpoint: a ref restores only the
// computer of the owner whose computer saved it. Another owner's attempt
// leaves the bundle, which its own owner can still restore.
func TestHost_restoreRefusesAnotherOwnersCheckpoint(t *testing.T) {
	h, _ := newHost(t, nil)
	ref := saveBundle(t, h)

	if _, err := h.Restore(t.Context(), spec(t, "bob"), ref); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Restore() by another owner = %v, want the checkpoint not found", err)
	}

	var unpacked []string

	h.SetLaunch(func(_ context.Context, cfg gvx.Config) (*gvx.Computer, error) {
		unpacked = files(t, cfg.RestoreDir)
		cfg.OnExit()()

		return nil, errLaunch
	})

	if _, err := h.Restore(t.Context(), spec(t, "ada"), ref); !errors.Is(err, errLaunch) {
		t.Fatalf("Restore() by the owner = %v, want the launch error", err)
	}

	if len(unpacked) != 4 {
		t.Errorf("the owner's restore unpacked %q, want the four bundle files", unpacked)
	}
}

// TestHost_oneComputerPerOwner: a start for an owner whose computer runs is
// refused before any worker starts, other owners start beside
// it, and the owner's next start is admitted once the worker has exited.
func TestHost_oneComputerPerOwner(t *testing.T) {
	h, _ := newHost(t, nil)

	launched := make(chan gvx.Config, 4)
	release := make(chan struct{})

	h.SetLaunch(func(_ context.Context, cfg gvx.Config) (*gvx.Computer, error) {
		launched <- cfg
		<-release

		return nil, nil
	})

	var starts sync.WaitGroup

	boots := make(chan error, 2)
	starts.Go(func() { _, err := h.Boot(t.Context(), spec(t, "ada")); boots <- err })

	ada := <-launched

	refused := func(when string) {
		t.Helper()

		if _, err := h.Boot(t.Context(), spec(t, "ada")); err == nil {
			t.Fatalf("Boot() of ada %s succeeded", when)
		}

		select {
		case <-launched:
			t.Fatalf("the refused Boot() of ada %s launched a worker", when)
		default:
		}
	}

	refused("while her computer starts")

	starts.Go(func() { _, err := h.Boot(t.Context(), spec(t, "bob")); boots <- err })

	<-launched
	close(release)
	starts.Wait()

	for range 2 {
		if err := <-boots; err != nil {
			t.Fatalf("Boot() = %v", err)
		}
	}

	refused("while her computer runs")

	ada.OnExit()()

	if _, err := h.Boot(t.Context(), spec(t, "ada")); err != nil {
		t.Fatalf("Boot() of ada after her worker exited = %v", err)
	}
}

// TestHost_failedLaunchKeepsWhatALiveWorkerHolds: a launch that fails while
// its worker still runs, as when the worker outlives its kill, keeps the
// owner's slot and the restore files until the worker exits.
func TestHost_failedLaunchKeepsWhatALiveWorkerHolds(t *testing.T) {
	h, _ := newHost(t, nil)
	ref := saveBundle(t, h)

	var worker gvx.Config

	h.SetLaunch(func(_ context.Context, cfg gvx.Config) (*gvx.Computer, error) {
		worker = cfg
		return nil, errLaunch
	})

	if _, err := h.Restore(t.Context(), spec(t, "ada"), ref); !errors.Is(err, errLaunch) {
		t.Fatalf("Restore() = %v, want the launch error", err)
	}

	if got := files(t, worker.RestoreDir); len(got) != 4 {
		t.Errorf("while the worker runs, the restore dir holds %q, want the four bundle files", got)
	}

	if _, err := h.Boot(t.Context(), spec(t, "ada")); err == nil {
		t.Fatal("Boot() of ada while her failed worker runs succeeded")
	}

	worker.OnExit()()

	if _, err := os.Stat(worker.RestoreDir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after the worker exited, the restore dir: %v, want it gone", err)
	}

	h.SetLaunch(func(_ context.Context, cfg gvx.Config) (*gvx.Computer, error) { return nil, nil })

	if _, err := h.Boot(t.Context(), spec(t, "ada")); err != nil {
		t.Errorf("Boot() of ada after her worker exited = %v", err)
	}
}

// TestHost_logsWorkerOutput: what a worker prints reaches the host's logger
// at debug level, with the owner of its computer, and nothing above debug.
func TestHost_logsWorkerOutput(t *testing.T) {
	var out bytes.Buffer

	h, dir := newHost(t, slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))

	// A socket dir others can use makes the worker print its refusal and
	// exit before it opens a sandbox.
	run := testSocketDir(dir)
	if err := os.Chmod(run, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(run, 0o700) })

	if _, err := h.Boot(t.Context(), spec(t, "ada")); err == nil {
		t.Fatal("Boot() with a shared socket dir succeeded")
	}

	var found bool

	for line := range strings.Lines(out.String()) {
		var rec struct{ Level, Owner, Line string }
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log record %q: %v", line, err)
		}

		if rec.Level != slog.LevelDebug.String() {
			t.Errorf("record %q is not at debug level", line)
		}

		found = found || rec.Owner == "ada" && strings.HasPrefix(rec.Line, "worker: ")
	}

	if !found {
		t.Errorf("no record of the worker's error with owner ada in %q", out.String())
	}
}

// TestHost_bootErrorSaysWhyTheWorkerFailed: a worker that fails before it
// serves control prints why and exits; the error of the start carries that
// line, since the output itself reaches only the debug log.
func TestHost_bootErrorSaysWhyTheWorkerFailed(t *testing.T) {
	h, dir := newHost(t, nil)

	run := testSocketDir(dir)
	if err := os.Chmod(run, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(run, 0o700) })

	_, err := h.Boot(t.Context(), spec(t, "ada"))
	if err == nil || !strings.Contains(err.Error(), "worker: ") || !strings.Contains(err.Error(), run) {
		t.Errorf("Boot() with a shared socket dir = %v, want the worker's refusal of %s", err, run)
	}
}

// TestLogOutput_splitsLines: each line is one record whatever the writes
// cut it into, an endless line is cut at 4 KiB, and a last line without a
// newline still comes out.
func TestLogOutput_splitsLines(t *testing.T) {
	var out bytes.Buffer

	gvx.LogOutput(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})),
		"a\nb", "c\n", strings.Repeat("x", 5000), "\ntail")

	var got []string

	for line := range strings.Lines(out.String()) {
		var rec struct{ Line string }
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}

		got = append(got, rec.Line)
	}

	want := []string{"a", "bc", strings.Repeat("x", 4096), strings.Repeat("x", 904), "tail"}
	if !slices.Equal(got, want) {
		t.Errorf("records = %q, want %q", got, want)
	}
}

// TestWorkerEnv_passesOnlyWhatTheWorkerReads: secrets in the server's
// environment, gvx-named ones included, never reach a worker.
func TestWorkerEnv_passesOnlyWhatTheWorkerReads(t *testing.T) {
	secret := rand.Text()
	environ := []string{
		"PATH=/usr/bin:/bin",
		"ANTHROPIC_API_KEY=" + secret,
		"HOME=/home/dalbang",
		"OPENAI_API_KEY=" + secret,
		"DALBANG_VAULT_KEY=" + secret,
		"GVX_CONTROL_TOKEN=" + secret,
		"DOCKER_CONFIG=/home/dalbang/.docker",
		"TMPDIR=/var/tmp",
		"PATHEXT=" + secret,
		"GVX_DEBUG_LOG=2",
		"HOME",
	}

	want := []string{"PATH=/usr/bin:/bin", "HOME=/home/dalbang", "TMPDIR=/var/tmp", "GVX_DEBUG_LOG=2"}
	if got := gvx.WorkerEnv(environ); !slices.Equal(got, want) {
		t.Errorf("WorkerEnv() = %q, want %q", got, want)
	}

	// exec.Cmd passes the whole environment for a nil Env.
	if got := gvx.WorkerEnv([]string{"OPENAI_API_KEY=" + secret}); got == nil || len(got) != 0 {
		t.Errorf("WorkerEnv() of secrets only = %#v, want an empty, non-nil list", got)
	}
}

// TestHost_restoreOpensOnlyWithTheOwnersKey: a bundle opens only with the
// key it was sealed with. A restore with another key fails, and still uses
// the ref up.
func TestHost_restoreOpensOnlyWithTheOwnersKey(t *testing.T) {
	h, dir := newHost(t, nil)
	ref := saveBundle(t, h)

	launched := false

	h.SetLaunch(func(_ context.Context, cfg gvx.Config) (*gvx.Computer, error) {
		launched = true
		cfg.OnExit()()

		return nil, errLaunch
	})

	wrongKey := spec(t, "ada")
	wrongKey.Checkpoints = gvx.NewSealer(t)

	if _, err := h.Restore(t.Context(), wrongKey, ref); err == nil || errors.Is(err, errLaunch) || launched {
		t.Fatalf("Restore() with another key = %v, launched %v; want it refused before a launch", err, launched)
	}

	if left := files(t, dir); len(left) != 0 {
		t.Errorf("after the refused restore the host dir holds %q", left)
	}
}

// TestHost_refusesAStartWithoutASealer: a computer whose checkpoints could
// only be saved in plaintext never starts.
func TestHost_refusesAStartWithoutASealer(t *testing.T) {
	h, _ := newHost(t, nil)

	h.SetLaunch(func(context.Context, gvx.Config) (*gvx.Computer, error) {
		t.Fatal("a computer without a sealer was launched")

		return nil, errLaunch
	})

	unsealed := spec(t, "ada")
	unsealed.Checkpoints = nil

	if _, err := h.Boot(t.Context(), unsealed); !errors.Is(err, gvx.ErrInvalidConfig) {
		t.Errorf("Boot() without a sealer = %v, want ErrInvalidConfig", err)
	}
}

// TestHost_destroyVolumesWaitsForTheWorker: a worker keeps its volumes open
// until it exits, so deleting them under it would leave the guest writing
// into deleted files. Once the worker is gone the volumes go for good, and
// destroying them again succeeds.
func TestHost_destroyVolumesWaitsForTheWorker(t *testing.T) {
	h, _ := newHost(t, nil)

	var (
		exit    func()
		volumes string
		network port.NetworkPolicy
	)

	h.SetLaunch(func(_ context.Context, cfg gvx.Config) (*gvx.Computer, error) {
		exit, volumes, network = cfg.OnExit(), cfg.VolumeDir, cfg.Network

		return nil, os.MkdirAll(filepath.Join(cfg.VolumeDir, "home"), 0o700)
	})

	s := spec(t, "ada")
	s.Policy.Network = port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"example.com"}}

	if _, err := h.Boot(t.Context(), s); err != nil {
		t.Fatalf("Boot() = %v", err)
	}

	if !slices.Equal(network.Rules, s.Policy.Network.Rules) || network.Mode != s.Policy.Network.Mode {
		t.Errorf("the worker got network policy %+v, want the spec's %+v", network, s.Policy.Network)
	}

	if err := h.DestroyVolumes(t.Context(), "ada"); err == nil {
		t.Fatal("DestroyVolumes() succeeded while the worker runs")
	}

	if _, err := os.Stat(volumes); err != nil {
		t.Fatalf("the volumes went while the worker runs: %v", err)
	}

	exit()

	for range 2 {
		if err := h.DestroyVolumes(t.Context(), "ada"); err != nil {
			t.Fatalf("DestroyVolumes() after the worker exited = %v", err)
		}
	}

	if _, err := os.Stat(volumes); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the volumes are still there: %v", err)
	}
}

// TestHost_refusesAStartWithoutAValidPolicy: a spec whose policy fails its
// Validate, the zero one included, must start no worker: the worker would
// have no network policy to check guest connections against.
func TestHost_refusesAStartWithoutAValidPolicy(t *testing.T) {
	h, _ := newHost(t, nil)

	s := spec(t, "ada")
	s.Policy = port.TeamPolicy{}

	if _, err := h.Boot(t.Context(), s); !errors.Is(err, gvx.ErrInvalidConfig) {
		t.Errorf("Boot() without a policy = %v, want ErrInvalidConfig", err)
	}
}

// TestHost_givesEveryComputerTheOperatorsLAN: each computer's worker config
// carries the list the host was made with, and none by default, so a
// computer of an operator who listed nothing keeps the LAN isolated.
func TestHost_givesEveryComputerTheOperatorsLAN(t *testing.T) {
	listed, err := port.ParseLANAllowlist([]string{"192.168.1.0/24"})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		lan  port.LANAllowlist
		want bool
	}{
		{"a list", listed, true},
		{"no list", port.LANAllowlist{}, false},
	} {
		h, _ := newHostWith(t, nil, tc.lan)

		var got port.LANAllowlist

		h.SetLaunch(func(_ context.Context, cfg gvx.Config) (*gvx.Computer, error) {
			got = cfg.LAN
			cfg.OnExit()()

			return nil, errLaunch
		})

		if _, err := h.Boot(t.Context(), spec(t, "ada")); !errors.Is(err, errLaunch) {
			t.Fatalf("%s: Boot() = %v, want the launch error", tc.name, err)
		}

		if listedAddr := netip.MustParseAddr("192.168.1.10"); got.Contains(listedAddr) != tc.want || got.Empty() == tc.want {
			t.Errorf("%s: the worker config holds %+v, want a list that contains 192.168.1.10: %v", tc.name, got, tc.want)
		}
	}
}
