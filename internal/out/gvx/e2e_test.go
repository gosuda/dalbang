//go:build linux

package gvx_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

// A test binary started as "<binary> computer" is a worker that Start
// launched, as the dalbang binary would be.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == gvx.WorkerCommand {
		if err := gvx.RunWorker(os.Stdin, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "worker:", err)
			os.Exit(1)
		}

		os.Exit(0)
	}

	os.Exit(m.Run())
}

// maxColdBoot is the plan's provisional bound on a cold boot to a usable
// desktop.
const maxColdBoot = 90 * time.Second

const (
	vncPort    = 5901
	pollPeriod = 50 * time.Millisecond
	// receiptPrefix keeps these receipts apart from earlier ones: the image's
	// own entrypoint, the owned boot before its hardening, and the owned boot
	// with xfwm4 compositing.
	receiptPrefix = "round3-"
)

// wave0 is one backend's run of the Wave 0 measurements.
type wave0 struct {
	t        *testing.T
	cfg      gvx.Config
	receipts string
}

// TestWave0 measures one gvx backend with the desktop image: the desktop
// boot, the adapter's calls, Chromium over CDP, the screen path and
// hibernation. It writes its receipts to
// .cache/spikes/wave0/round3-<backend>-<name>.json.
func TestWave0(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the Wave 0 measurements")
	}

	w := newWave0(t)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()

	comp := w.boot(ctx)
	w.seam(ctx, comp)
	w.browser(ctx, comp)
	w.screen(ctx, comp)
	w.hibernate(ctx, comp)
}

func newWave0(t *testing.T) *wave0 {
	t.Helper()

	image, err := filepath.Abs(os.Getenv("DALBANG_IMAGE"))
	if err != nil || os.Getenv("DALBANG_IMAGE") == "" {
		t.Fatalf("DALBANG_IMAGE must name the desktop OCI archive (%v)", err)
	}

	cache := os.Getenv("DALBANG_LAYER_CACHE")
	if cache == "" {
		cache = t.TempDir()
	}

	tmp := t.TempDir()

	// The control socket's directory must be private; t.TempDir's is not.
	sockDir, err := os.MkdirTemp(tmp, "s")
	if err != nil {
		t.Fatal(err)
	}

	checkpoints := filepath.Join(tmp, "checkpoints")
	if err := os.Mkdir(checkpoints, 0o700); err != nil {
		t.Fatal(err)
	}

	w := &wave0{
		t: t,
		cfg: gvx.Config{
			Platform:      gvx.Platform(os.Getenv("DALBANG_PLATFORM")),
			Image:         image,
			LayerCacheDir: cache,
			VolumeDir:     filepath.Join(tmp, "volumes"),
			ControlSocket: filepath.Join(sockDir, "c.sock"),
			MemoryBytes:   6 << 30,
			VNCPassword:   rand.Text()[:8],
			CheckpointDir: checkpoints,
			Log:           &logWriter{t: t},
		},
		receipts: filepath.Join(repoRoot(t), ".cache", "spikes", "wave0"),
	}

	if err := w.cfg.Validate(); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(w.receipts, 0o750); err != nil {
		t.Fatal(err)
	}

	return w
}

func repoRoot(t *testing.T) string {
	t.Helper()

	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}

		dir = parent
	}
}

// logWriter keeps the worker's output in the test log, line by line.
type logWriter struct {
	t  *testing.T
	mu sync.Mutex
	// +checklocks:mu
	part []byte
}

func (l *logWriter) Write(p []byte) (int, error) {
	for _, line := range l.lines(p) {
		l.t.Log("worker: " + line)
	}

	return len(p), nil
}

// lines adds p to the partial line and returns the lines it completes.
func (l *logWriter) lines(p []byte) []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.part = append(l.part, p...)

	var done []string

	for {
		line, rest, ok := strings.Cut(string(l.part), "\n")
		if !ok {
			return done
		}

		done = append(done, line)
		l.part = []byte(rest)
	}
}

func (w *wave0) writeReceipt(name string, receipt any) {
	w.t.Helper()

	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		w.t.Fatal(err)
	}

	path := filepath.Join(w.receipts, receiptPrefix+string(w.cfg.Platform)+"-"+name+".json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		w.t.Fatal(err)
	}

	w.t.Logf("receipt %s:\n%s", path, data)
}

// ms is a duration in milliseconds, the unit of every receipt.
func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// awaitFrame polls the guest VNC server until a handshake with password
// yields a frame; a refused password ends the wait.
func awaitFrame(ctx context.Context, comp *gvx.Computer, password string) error {
	var (
		check = frameCheck(comp, password)
		last  error
	)

	err := pollUntil(ctx, func() bool {
		done, err := check(ctx)
		last = err

		return done
	})

	return errors.Join(err, last)
}

// firstFrame runs one handshake and waits for the first update after it,
// then hangs up, since an open tunnel blocks Checkpoint.
func firstFrame(ctx context.Context, comp *gvx.Computer, password string) error {
	var (
		frame = make(chan struct{})
		once  sync.Once
	)

	client, err := dialScreen(ctx, comp, rfb.Config{Password: password, OnEvent: func(ev rfb.Event) {
		if _, ok := ev.(rfb.Update); ok {
			once.Do(func() { close(frame) })
		}
	}}, nil)
	if err != nil {
		return err
	}
	defer client.Close()

	select {
	case <-frame:
		return nil
	case <-client.Done():
		return client.Err()
	case <-time.After(5 * time.Second):
		return errors.New("no frame within 5 s of the handshake")
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// dialScreen runs one RFB handshake, through tap unless it is nil; a server
// that stalls in it gets cut off.
func dialScreen(ctx context.Context, comp *gvx.Computer, cfg rfb.Config, tap *wireTap) (*rfb.Client, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	conn, err := comp.DialGuest(dialCtx, vncPort)
	if err != nil {
		return nil, err
	}

	stall := time.AfterFunc(5*time.Second, func() { _ = conn.Close() })
	defer stall.Stop()

	if tap == nil {
		return rfb.Connect(ctx, conn, cfg)
	}

	tap.ReadWriteCloser = conn

	return rfb.Connect(ctx, tap, cfg)
}

// run executes argv in the guest and fails the test on a non-zero status.
func (w *wave0) run(ctx context.Context, comp *gvx.Computer, user string, argv ...string) string {
	w.t.Helper()

	var out, errOut strings.Builder

	status, err := comp.Exec(ctx, port.ExecSpec{Argv: argv, User: user, Stdout: &out, Stderr: &errOut})
	if err != nil || status != 0 {
		w.t.Fatalf("exec %q as %q = %d, %v; stderr %q", argv, user, status, err, errOut.String())
	}

	return out.String()
}

// succeeds runs argv in the guest as user and reports whether it exited 0.
func succeeds(ctx context.Context, comp *gvx.Computer, user string, argv ...string) bool {
	status, err := comp.Exec(ctx, port.ExecSpec{Argv: argv, User: user})
	return err == nil && status == 0
}

// launch starts a long-running guest program as ubuntu and returns at once;
// the exec ends with the launcher, so it does not block a checkpoint.
func (w *wave0) launch(ctx context.Context, comp *gvx.Computer, cmdline string) {
	w.t.Helper()
	w.run(ctx, comp, "ubuntu", "sh", "-c", "setsid -f "+cmdline+" >/dev/null 2>&1 </dev/null")
}

// pollUntil retries check every pollPeriod until it passes or ctx ends.
func pollUntil(ctx context.Context, check func() bool) error {
	tick := time.NewTicker(pollPeriod)
	defer tick.Stop()

	for !check() {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick.C:
		}
	}

	return nil
}
