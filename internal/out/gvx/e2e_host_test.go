//go:build linux

package gvx_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/cdp"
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

// TestHost_restoredBrowserKeepsItsTabs: a computer comes back from its
// checkpoint as the processes it was, so its browser has the tabs it had,
// under the IDs it gave them. The app keeps its hold on a tab by that ID
// through a hibernation (port.ComputerRecord.HeldTabs); a tab that came back
// under another ID would read as a closed one, and its hold would end.
func TestHost_restoredBrowserKeepsItsTabs(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the host against a real guest")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()

	h := e2eHost(t)
	first := port.ComputerSpec{Owner: "e2e-tabs", ScreenPassword: rand.Text()[:8], Checkpoints: gvx.NewSealer(t)}

	comp := bootDesktop(ctx, t, h, first)
	launchQuietBrowser(ctx, t, comp)

	before := browserTabs(ctx, t, comp, true)
	awaitNoNATConnection(ctx, t, comp)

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
		t.Fatalf("no frame from the restored desktop: %v", err)
	}

	after := browserTabs(ctx, t, restored.(*gvx.Computer), false)
	t.Logf("tabs before the checkpoint %+v, after the restore %+v", before, after)

	if !slices.Equal(after.open, before.open) || after.front != before.front {
		t.Errorf("the restored browser has tabs %+v, want the saved %+v under the same IDs", after, before)
	}
}

// bootDesktop boots spec's computer cold and waits for its screen. The
// computer stops when the test ends.
func bootDesktop(ctx context.Context, t *testing.T, h *gvx.Host, spec port.ComputerSpec) *gvx.Computer {
	t.Helper()

	comp, err := h.Boot(ctx, spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}

	t.Cleanup(func() { _ = comp.Stop(context.WithoutCancel(ctx)) })

	if err := awaitFrame(ctx, comp.(*gvx.Computer), spec.ScreenPassword); err != nil {
		t.Fatalf("no frame from the booted desktop: %v", err)
	}

	return comp.(*gvx.Computer)
}

// launchQuietBrowser starts the guest's browser as the app does, but with no
// network, so it holds no connection through the NAT, which a checkpoint
// cannot save (awaitNoNATConnection). The restore under test does not depend
// on what the browser loads.
func launchQuietBrowser(ctx context.Context, t *testing.T, comp *gvx.Computer) {
	t.Helper()

	launch := port.ExecSpec{Argv: []string{
		"sh", "-c", `setsid -f "$@" </dev/null >/dev/null 2>&1`, "sh", port.GuestBrowserCommand,
		"--proxy-server=127.0.0.1:1", "--disable-background-networking",
	}}
	if status, err := comp.Exec(ctx, launch); err != nil || status != 0 {
		t.Fatalf("launch the browser: status %d, %v", status, err)
	}
}

// awaitNoNATConnection waits until the guest has held no established TCP
// connection beyond its loopback for two seconds. gvx cannot save one in a
// checkpoint (type "stack.NATRelayOwner" is not registered), and Chromium's
// own background traffic opens one now and then, which fails the checkpoint
// at random.
func awaitNoNATConnection(ctx context.Context, t *testing.T, comp *gvx.Computer) {
	t.Helper()

	var quietSince time.Time

	err := pollUntil(ctx, func() bool {
		var table strings.Builder

		status, err := comp.Exec(ctx, port.ExecSpec{Argv: []string{"cat", "/proc/net/tcp", "/proc/net/tcp6"}, Stdout: &table})
		if err != nil || status != 0 || establishedBeyondLoopback(table.String()) {
			quietSince = time.Time{}

			return false
		}

		if quietSince.IsZero() {
			quietSince = time.Now()
		}

		return time.Since(quietSince) >= 2*time.Second
	})
	if err != nil {
		t.Fatalf("the guest kept a connection through its NAT open: %v", err)
	}
}

// establishedBeyondLoopback reports whether table, /proc/net/tcp or tcp6 of
// the guest, lists an established connection to an address but loopback.
func establishedBeyondLoopback(table string) bool {
	for line := range strings.SplitSeq(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[3] != "01" { // 01 is ESTABLISHED
			continue
		}

		if remote, _, _ := strings.Cut(fields[2], ":"); remote != "0100007F" && remote != "00000000000000000000000001000000" {
			return true
		}
	}

	return false
}

// tabsOfBrowser is the tabs a browser had open, by ID, and the one in front.
type tabsOfBrowser struct {
	open  []port.TabID
	front port.TabID
}

// browserTabs waits for the guest's browser to serve, opens a second tab
// when more asks for one, and returns its tabs. It closes its connection
// before it returns, since an open one blocks a checkpoint.
func browserTabs(ctx context.Context, t *testing.T, comp *gvx.Computer, more bool) tabsOfBrowser {
	t.Helper()

	var b port.Browser

	err := pollUntil(ctx, func() bool {
		var err error

		b, err = cdp.Dialer{}.DialBrowser(ctx, comp)

		return err == nil
	})
	if err != nil {
		t.Fatalf("the browser never served its DevTools: %v", err)
	}

	defer func() { _ = b.Close() }()

	if more {
		tr := guestTransport(comp)
		tr.DisableKeepAlives = true

		req, err := http.NewRequestWithContext(ctx, http.MethodPut, fmt.Sprintf("http://127.0.0.1:%d/json/new?about:blank", cdpPort), http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("open a second tab: %v %v", resp, err)
		}

		_ = resp.Body.Close()
	}

	var tabs tabsOfBrowser

	err = pollUntil(ctx, func() bool {
		open, err := b.Tabs(ctx)
		if err != nil || (more && len(open) < 2) {
			return false
		}

		front, err := b.ActiveTab(ctx)
		if err != nil {
			return false
		}

		slices.Sort(open)
		tabs = tabsOfBrowser{open: open, front: front.ID}

		return true
	})
	if err != nil {
		t.Fatalf("the browser never listed its tabs: %v", err)
	}

	return tabs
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
