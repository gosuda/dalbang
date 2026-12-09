//go:build linux

package gvx_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/out/rfb"
)

// The plan's bounds on hibernation.
const (
	maxCheckpoint  = 30 * time.Second
	maxRestore     = 20 * time.Second
	maxBundleToRSS = 1.5
)

type hibernateReceipt struct {
	Platform        gvx.Platform `json:"platform"`
	ChromiumRunning bool         `json:"chromium_running_before"`

	RSSBeforeBytes int64   `json:"rss_before_bytes"`
	PSSBeforeBytes int64   `json:"pss_before_bytes"`
	CheckpointMS   float64 `json:"checkpoint_ms"`
	BundleBytes    int64   `json:"bundle_bytes"`
	BundleToRSS    float64 `json:"bundle_to_rss"`
	BundleToPSS    float64 `json:"bundle_to_pss"`
	StopMS         float64 `json:"stop_after_checkpoint_ms"`
	UnpackMS       float64 `json:"unpack_ms"`

	RestoreStartMS float64 `json:"restore_start_returned_ms"`
	// RestoreFrameMS runs from the restoring Start to the first frame of an
	// RFB client that authenticated with the restore's password, a new one.
	RestoreFrameMS float64 `json:"restore_to_rfb_frame_ms"`
	// OldPasswordErr is what a handshake with the cold boot's password gets
	// after the restore.
	OldPasswordErr          string      `json:"old_password_after_restore_error"`
	AccessAfterRestore      guestAccess `json:"access_after_restore"`
	EnvAfterRestore         desktopEnv  `json:"env_after_restore"`
	MarkerAfterRestore      bool        `json:"marker_after_restore"`
	ChromiumAfter           bool        `json:"chromium_running_after_restore"`
	CDPAfterRestore         string      `json:"cdp_browser_after_restore"`
	CompositingAfterRestore bool        `json:"compositing_manager_after_restore"`

	ColdBootMS     float64 `json:"cold_boot_same_volumes_start_ms"`
	MarkerColdBoot bool    `json:"marker_after_cold_boot"`
	// CompositingColdBoot is checked on a home volume that the first boot
	// seeded from skel, whose xfwm4 settings turn compositing on.
	CompositingColdBoot bool `json:"compositing_manager_after_cold_boot"`

	MaxCheckpointMS float64 `json:"threshold_checkpoint_ms"`
	// The restore bound covers the unpack as well as the restore itself.
	MaxRestoreMS   float64 `json:"threshold_unpack_plus_restore_ms"`
	MaxBundleToRSS float64 `json:"threshold_bundle_to_rss"`
}

const markerPath = "/home/ubuntu/dalbang-marker"

// hibernate checkpoints the running desktop, restores it in a new worker,
// and then cold-boots the same volumes without the checkpoint.
func (w *wave0) hibernate(ctx context.Context, comp *gvx.Computer) {
	w.t.Helper()

	rec := &hibernateReceipt{
		Platform:        w.cfg.Platform,
		ChromiumRunning: succeeds(ctx, comp, "", "pgrep", "-x", "chromium"),
		MaxCheckpointMS: ms(maxCheckpoint),
		MaxRestoreMS:    ms(maxRestore),
		MaxBundleToRSS:  maxBundleToRSS,
	}
	defer w.writeReceipt("hibernate", rec)

	marker := rand.Text()
	w.run(ctx, comp, "ubuntu", "sh", "-c", `printf %s "$1" >`+markerPath, "sh", marker)

	bundle := w.checkpoint(ctx, comp, rec)

	restored := w.restore(ctx, bundle, rec)
	rec.AccessAfterRestore = w.access(ctx, restored)
	rec.EnvAfterRestore = w.desktopEnv(ctx, restored)
	rec.MarkerAfterRestore = strings.TrimSpace(w.run(ctx, restored, "", "cat", markerPath)) == marker
	rec.ChromiumAfter = succeeds(ctx, restored, "", "pgrep", "-x", "chromium")
	rec.CompositingAfterRestore = w.compositing(ctx, restored, "after the restore")

	if version, err := cdpVersion(ctx, restored); err == nil {
		rec.CDPAfterRestore = version.Browser
	} else {
		rec.CDPAfterRestore = "error: " + err.Error()
	}

	if err := restored.Stop(ctx); err != nil {
		w.t.Errorf("Stop the restored computer: %v", err)
	}

	w.coldBoot(ctx, marker, rec)

	if !rec.MarkerAfterRestore || !rec.MarkerColdBoot {
		w.t.Errorf("marker lost: after restore %v, after cold boot %v", rec.MarkerAfterRestore, rec.MarkerColdBoot)
	}

	if rec.CheckpointMS > rec.MaxCheckpointMS || rec.UnpackMS+rec.RestoreFrameMS > rec.MaxRestoreMS || rec.BundleToRSS > rec.MaxBundleToRSS {
		w.t.Errorf("hibernation over its bounds: %+v", rec)
	}
}

// coldBoot boots the same volumes without the checkpoint and checks that the
// marker survived.
func (w *wave0) coldBoot(ctx context.Context, marker string, rec *hibernateReceipt) {
	w.t.Helper()

	start := time.Now()

	cold, err := gvx.Start(ctx, w.cfg)
	if err != nil {
		w.t.Fatalf("cold boot on the same volumes: %v", err)
	}

	rec.ColdBootMS = ms(time.Since(start))
	w.t.Cleanup(func() { _ = cold.Stop(context.WithoutCancel(ctx)) })
	rec.MarkerColdBoot = strings.TrimSpace(w.run(ctx, cold, "", "cat", markerPath)) == marker
	rec.CompositingColdBoot = w.compositing(ctx, cold, "on the cold boot on the same volumes")

	if err := cold.Stop(ctx); err != nil {
		w.t.Errorf("Stop the cold-booted computer: %v", err)
	}
}

// checkpoint saves the bundle into the checkpoint dir, stops the worker and
// unpacks the bundle into a restore directory, which it returns. The steps
// before it closed every tunnel: gvx cannot checkpoint with one open.
func (w *wave0) checkpoint(ctx context.Context, comp *gvx.Computer, rec *hibernateReceipt) string {
	w.t.Helper()

	mem, err := comp.Memory()
	if err != nil {
		w.t.Fatalf("Memory: %v", err)
	}

	rec.RSSBeforeBytes, rec.PSSBeforeBytes = mem.RSS, mem.PSS

	start := time.Now()
	_, err = comp.Checkpoint(ctx)
	rec.CheckpointMS = ms(time.Since(start))

	if err != nil {
		w.t.Fatalf("Checkpoint: %v", err)
	}

	// The ref is opaque, so the bundle is found as the one file of the dir.
	saved, err := filepath.Glob(filepath.Join(w.cfg.CheckpointDir, "*"))
	if err != nil || len(saved) != 1 {
		w.t.Fatalf("checkpoint dir holds %q (%v), want one bundle", saved, err)
	}

	path := saved[0]

	info, err := os.Stat(path)
	if err != nil {
		w.t.Fatal(err)
	}

	rec.BundleBytes = info.Size()
	rec.BundleToRSS = float64(rec.BundleBytes) / float64(mem.RSS)
	rec.BundleToPSS = float64(rec.BundleBytes) / float64(mem.PSS)

	start = time.Now()
	if err := comp.Stop(ctx); err != nil {
		w.t.Fatalf("Stop after Checkpoint: %v", err)
	}

	rec.StopMS = ms(time.Since(start))

	return w.unpack(path, filepath.Join(w.t.TempDir(), "restore"), rec)
}

func (w *wave0) unpack(bundle, dir string, rec *hibernateReceipt) string {
	w.t.Helper()

	if err := os.Mkdir(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}

	f, err := os.Open(bundle)
	if err != nil {
		w.t.Fatal(err)
	}
	defer f.Close()

	start := time.Now()

	opened, err := w.cfg.Checkpoints.Open(f)
	if err != nil {
		w.t.Fatalf("open the sealed bundle: %v", err)
	}

	if err := gvx.UnpackBundle(opened, dir); err != nil {
		w.t.Fatalf("UnpackBundle: %v", err)
	}

	rec.UnpackMS = ms(time.Since(start))

	return dir
}

// restore starts a worker from the bundle with a new VNC password and times
// it to the first frame of an RFB client that authenticates with that
// password; the cold boot's password must then fail.
func (w *wave0) restore(ctx context.Context, dir string, rec *hibernateReceipt) *gvx.Computer {
	w.t.Helper()

	cfg := w.cfg
	cfg.RestoreDir = dir
	cfg.VNCPassword = rand.Text()[:8]
	start := time.Now()

	comp, err := gvx.Start(ctx, cfg)
	if err != nil {
		w.t.Fatalf("Start from the checkpoint: %v", err)
	}

	rec.RestoreStartMS = ms(time.Since(start))
	w.t.Cleanup(func() { _ = comp.Stop(context.WithoutCancel(ctx)) })

	frameCtx, cancel := context.WithTimeout(ctx, maxRestore)
	defer cancel()

	if err := awaitFrame(frameCtx, comp, cfg.VNCPassword); err != nil {
		w.t.Errorf("no RFB frame from the restored desktop with the restore's password: %v", err)
	} else {
		rec.RestoreFrameMS = ms(time.Since(start))
	}

	old := firstFrame(ctx, comp, w.cfg.VNCPassword)
	rec.OldPasswordErr = errText(old)

	if !errors.Is(old, rfb.ErrAuth) {
		w.t.Errorf("the cold boot's password after a restore with a new one: %v, want ErrAuth", old)
	}

	return comp
}
