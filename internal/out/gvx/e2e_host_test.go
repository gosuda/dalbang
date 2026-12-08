//go:build linux

package gvx_test

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/port"
)

// TestHost_hibernateAndWake drives the host as the app does: a cold boot
// that serves its screen with the start's password and refuses a second
// computer for the owner, a checkpoint, and a restore with a new password
// that uses the ref up. Each end the test asks for leaves Err nil.
func TestHost_hibernateAndWake(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the host against a real guest")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()

	h := e2eHost(t)
	first := port.ComputerSpec{Owner: "e2e", ScreenPassword: rand.Text()[:8], Checkpoints: gvx.NewSealer(t)}

	comp, err := h.Boot(ctx, first)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = comp.Stop(context.WithoutCancel(ctx)) })

	if err := awaitFrame(ctx, comp.(*gvx.Computer), first.ScreenPassword); err != nil {
		t.Fatalf("no frame from the booted desktop: %v", err)
	}

	if second, err := h.Boot(ctx, first); err == nil {
		_ = second.Stop(ctx)
		t.Fatal("a second Boot for the owner succeeded beside the running computer")
	}

	ref, err := comp.Checkpoint(ctx)
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}

	endsCleanly(ctx, t, comp)

	wake := port.ComputerSpec{Owner: first.Owner, ScreenPassword: rand.Text()[:8], Checkpoints: first.Checkpoints}

	restored, err := h.Restore(ctx, wake, ref)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	t.Cleanup(func() { _ = restored.Stop(context.WithoutCancel(ctx)) })

	if err := awaitFrame(ctx, restored.(*gvx.Computer), wake.ScreenPassword); err != nil {
		t.Fatalf("no frame from the restored desktop with the new password: %v", err)
	}

	endsCleanly(ctx, t, restored)

	if _, err := h.Restore(ctx, wake, ref); err == nil {
		t.Error("a second Restore of the same ref succeeded")
	}
}

// e2eHost is a host for the image in DALBANG_IMAGE whose layer cache is
// DALBANG_LAYER_CACHE when that is set, so a warm cache is reused.
func e2eHost(t *testing.T) *gvx.Host {
	t.Helper()

	// The control socket path must stay under 100 bytes; t.TempDir can be long.
	dir, err := os.MkdirTemp("", "host")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	if cache := os.Getenv("DALBANG_LAYER_CACHE"); cache != "" {
		if err := os.Symlink(cache, filepath.Join(dir, "layers")); err != nil {
			t.Fatal(err)
		}
	}

	h, err := gvx.NewHost(gvx.HostConfig{
		Platform:    gvx.Platform(os.Getenv("DALBANG_PLATFORM")),
		Image:       os.Getenv("DALBANG_IMAGE"),
		Dir:         dir,
		MemoryBytes: 6 << 30,
		Log:         testLog(t),
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	return h
}

// endsCleanly stops comp and checks that the end it asked for is no failure.
func endsCleanly(ctx context.Context, t *testing.T, comp port.Computer) {
	t.Helper()

	if err := comp.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	select {
	case <-comp.Done():
	case <-ctx.Done():
		t.Fatal("the computer did not end after Stop")
	}

	if err := comp.Err(); err != nil {
		t.Errorf("Err after a requested end = %v, want nil", err)
	}
}
