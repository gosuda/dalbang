//go:build linux || darwin

package gvx_test

import (
	"context"
	"crypto/rand"
	"os"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/port"
)

// capacitySettle is how long the computers run untouched before they are
// measured, so the boot's and Chromium's start-up allocations have settled.
const capacitySettle = 30 * time.Second

// TestCapacity_memoryPerComputer measures what each of several computers on
// one host takes from it, the figure docs/self-host.md publishes: n
// computers (DALBANG_CAPACITY_N, 4 when unset) boot at once, each opens
// Chromium on about:blank with its DevTools answering, and after
// capacitySettle each one's Computer.Memory is read. PSS counts a page that
// computers share, such as the image's EROFS layers in the page cache, once
// across them; RSS counts it in each.
func TestCapacity_memoryPerComputer(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to measure computers on a real host")
	}

	n := capacityCount(t)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()

	h := e2eHost(t)
	comps := make([]*gvx.Computer, n)

	var boots errgroup.Group
	boots.SetLimit(n)

	for i := range n {
		boots.Go(func() error {
			comps[i] = bootWithBrowser(ctx, t, h, i)

			return nil
		})
	}

	_ = boots.Wait()

	if t.Failed() {
		return
	}

	time.Sleep(capacitySettle)

	var total port.MemoryUsage

	for i, comp := range comps {
		mem, err := comp.Memory()
		if err != nil {
			t.Fatalf("Memory of computer %d: %v", i, err)
		}

		t.Logf("computer %d of %d on %s: RSS %d MiB, PSS %d MiB", i+1, n, os.Getenv("DALBANG_PLATFORM"), mem.RSS>>20, mem.PSS>>20)

		total.RSS += mem.RSS
		total.PSS += mem.PSS
	}

	t.Logf("%d computers on %s: RSS %d MiB in all, %d MiB each on average; PSS %d MiB in all, %d MiB each on average",
		n, os.Getenv("DALBANG_PLATFORM"), total.RSS>>20, total.RSS>>20/int64(n), total.PSS>>20, total.PSS>>20/int64(n))

	for _, comp := range comps {
		endsCleanly(ctx, t, comp)
	}
}

// capacityCount is how many computers the capacity test boots:
// DALBANG_CAPACITY_N, or 4.
func capacityCount(t *testing.T) int {
	t.Helper()

	s := os.Getenv("DALBANG_CAPACITY_N")
	if s == "" {
		return 4
	}

	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		t.Fatalf("DALBANG_CAPACITY_N=%q is not a positive count", s)
	}

	return n
}

// bootWithBrowser boots computer i of the capacity test and opens Chromium
// on its desktop, as a bot's first browser call does.
func bootWithBrowser(ctx context.Context, t *testing.T, h *gvx.Host, i int) *gvx.Computer {
	t.Helper()

	spec := port.ComputerSpec{
		Owner:          port.AccountID("capacity-" + strconv.Itoa(i)),
		ScreenPassword: rand.Text()[:8],
		Checkpoints:    gvx.NewSealer(t),
		Policy:         port.DefaultTeamPolicy,
	}

	booted, err := h.Boot(ctx, spec)
	if err != nil {
		t.Errorf("Boot %d: %v", i, err)

		return nil
	}

	comp := booted.(*gvx.Computer)
	t.Cleanup(func() { _ = comp.Stop(context.WithoutCancel(ctx)) })

	if err := awaitFrame(ctx, comp, spec.ScreenPassword); err != nil {
		t.Errorf("no frame from computer %d: %v", i, err)

		return nil
	}

	open := "setsid -f sh -c 'DISPLAY=:1 " + port.GuestBrowserCommand + " about:blank >/dev/null 2>&1' </dev/null >/dev/null 2>&1"
	if status, err := comp.Exec(ctx, port.ExecSpec{Argv: []string{"sh", "-c", open}}); err != nil || status != 0 {
		t.Errorf("open Chromium on computer %d = %d, %v", i, status, err)

		return nil
	}

	if err := pollUntil(ctx, func() bool { _, err := cdpVersion(ctx, comp); return err == nil }); err != nil {
		t.Errorf("Chromium on computer %d never answered DevTools: %v", i, err)

		return nil
	}

	return comp
}
