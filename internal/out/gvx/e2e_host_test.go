//go:build linux

package gvx_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/cdp"
	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

// TestHost_hibernateAndWake drives the host as the app does: a cold boot
// that serves its screen with the start's password and refuses a second
// computer for the owner, a checkpoint with that screen connection still
// open, which ends it, and a restore with a new password that uses the ref
// up. Each end the test asks for leaves Err nil. Guest UDP reaches gvx's
// resolver and nothing past it, on the cold boot and after the restore.
func TestHost_hibernateAndWake(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the host against a real guest")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()

	h := e2eHost(t)
	first := port.ComputerSpec{Owner: "e2e", ScreenPassword: rand.Text()[:8], Checkpoints: gvx.NewSealer(t), Policy: port.DefaultTeamPolicy}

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

	udpStaysInside(ctx, t, comp, "on the cold boot")
	tcpLeavesOnce(ctx, t, comp)

	ref := checkpointWithScreenOpen(ctx, t, comp, first.ScreenPassword)

	endsCleanly(ctx, t, comp)

	wake := port.ComputerSpec{Owner: first.Owner, ScreenPassword: rand.Text()[:8], Checkpoints: first.Checkpoints, Policy: first.Policy}

	restored, err := h.Restore(ctx, wake, ref)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	t.Cleanup(func() { _ = restored.Stop(context.WithoutCancel(ctx)) })

	if err := awaitFrame(ctx, restored.(*gvx.Computer), wake.ScreenPassword); err != nil {
		t.Fatalf("no frame from the restored desktop with the new password: %v", err)
	}

	udpStaysInside(ctx, t, restored, "after the restore")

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
	first := port.ComputerSpec{Owner: "e2e-tabs", ScreenPassword: rand.Text()[:8], Checkpoints: gvx.NewSealer(t), Policy: port.DefaultTeamPolicy}

	comp := bootDesktop(ctx, t, h, first)
	launchQuietBrowser(ctx, t, comp)

	before := browserTabs(ctx, t, comp, true)
	awaitNoNATConnection(ctx, t, comp)

	ref, err := comp.Checkpoint(ctx)
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}

	endsCleanly(ctx, t, comp)

	wake := port.ComputerSpec{Owner: first.Owner, ScreenPassword: rand.Text()[:8], Checkpoints: first.Checkpoints, Policy: first.Policy}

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
// on what the browser loads. This works around gfire-sigs/gvx#487, which
// gfire-sigs/gvx#488 fixed in 86ac3bae. go.mod still pins gvx 04efe8fd, which
// lacks the fix, so delete it once a gvx release with the fix is pinned.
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
// at random. This is the other half of the workaround for gfire-sigs/gvx#487,
// which gfire-sigs/gvx#488 fixed in 86ac3bae: delete it, and
// launchQuietBrowser's, once a gvx release with the fix is pinned.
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

// checkpointWithScreenOpen saves comp while an RFB client is connected to its
// screen, and checks that the save ended that connection.
func checkpointWithScreenOpen(ctx context.Context, t *testing.T, comp port.Computer, password string) port.CheckpointRef {
	t.Helper()

	screen, err := dialScreen(ctx, comp.(*gvx.Computer), rfb.Config{Password: password}, nil)
	if err != nil {
		t.Fatalf("open the screen: %v", err)
	}
	t.Cleanup(func() { _ = screen.Close() })

	ref, err := comp.Checkpoint(ctx)
	if err != nil {
		t.Fatalf("Checkpoint with the screen open: %v", err)
	}

	select {
	case <-screen.Done():
	case <-time.After(5 * time.Second):
		t.Error("the screen connection still runs 5 s after the checkpoint")
	}

	return ref
}

// tcpLeavesOnce makes one outbound TCP connection from the guest and reads
// it to the end, so the server closes it first, as many page loads in
// Chromium do. The checkpoint after it must save the NAT state that such a
// connection leaves behind.
func tcpLeavesOnce(ctx context.Context, t *testing.T, comp port.Computer) {
	t.Helper()

	const fetch = `exec 3<>/dev/tcp/example.com/80 && printf 'HEAD / HTTP/1.0\r\nHost: example.com\r\n\r\n' >&3 && timeout 10 cat <&3 | head -c 8`

	var out, errOut strings.Builder

	status, err := comp.Exec(ctx, port.ExecSpec{Argv: []string{"bash", "-c", fetch}, Stdout: &out, Stderr: &errOut})
	if err != nil || status != 0 || !strings.HasPrefix(out.String(), "HTTP/1.") {
		t.Fatalf("outbound TCP from the guest = %d, %v, %q; stderr %q", status, err, out.String(), errOut.String())
	}
}

// dnsQuery asks for the A record of example.com, recursion desired.
var dnsQuery = []byte("\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x01\x00\x01")

// udpProbe sends the printf format $2 as one datagram to port 53 of $1 from
// the guest and prints, in hex, the header of a reply that arrives within
// 3 s.
const udpProbe = `exec 3<>"/dev/udp/$1/53" && printf "$2" >&3 && timeout 3 head -c 12 <&3 | od -An -tx1`

// udpStaysInside checks that a guest process gets an answer with records
// over UDP from gvx's resolver, so lookups work, and none from a public
// resolver that answers the host, so the query did not leave the sandbox.
func udpStaysInside(ctx context.Context, t *testing.T, comp port.Computer, when string) {
	t.Helper()

	if _, err := hostDNSHeader(ctx, "1.1.1.1:53"); err != nil {
		t.Fatalf("the host gets no answer from 1.1.1.1 over UDP, so the guest's silence would prove nothing: %v", err)
	}

	var format strings.Builder
	for _, b := range dnsQuery {
		fmt.Fprintf(&format, "\\x%02x", b)
	}

	reply := func(resolver string) []byte {
		var out, errOut strings.Builder

		status, err := comp.Exec(ctx, port.ExecSpec{Argv: []string{"bash", "-c", udpProbe, "bash", resolver, format.String()}, Stdout: &out, Stderr: &errOut})
		if err != nil || status != 0 {
			t.Fatalf("UDP probe of %s %s = %d, %v; stderr %q", resolver, when, status, err, errOut.String())
		}

		header, err := hex.DecodeString(strings.Join(strings.Fields(out.String()), ""))
		if err != nil {
			t.Fatalf("UDP probe of %s %s printed %q: %v", resolver, when, out.String(), err)
		}

		return header
	}

	if header := reply("10.0.2.3"); len(header) != 12 || header[3]&0x0f != 0 || header[6]|header[7] == 0 {
		t.Errorf("gvx's resolver answered with header % x %s, want 12 bytes, no error and at least one record", header, when)
	}

	if header := reply("1.1.1.1"); len(header) != 0 {
		t.Errorf("a query to 1.1.1.1 over UDP got the reply header % x %s, want none", header, when)
	}
}

// hostDNSHeader sends dnsQuery from the host to server over UDP and returns
// the header of the reply.
func hostDNSHeader(ctx context.Context, server string) ([]byte, error) {
	var d net.Dialer

	conn, err := d.DialContext(ctx, "udp", server)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return nil, err
	}

	if _, err := conn.Write(dnsQuery); err != nil {
		return nil, err
	}

	reply := make([]byte, 512)

	n, err := conn.Read(reply)
	if err != nil {
		return nil, err
	}

	if n < 12 {
		return nil, fmt.Errorf("a reply of %d bytes", n)
	}

	return reply[:12], nil
}

// e2eHost is a host for the image in DALBANG_IMAGE whose layer cache is
// DALBANG_LAYER_CACHE when that is set, so a warm cache is reused.
func e2eHost(t *testing.T) *gvx.Host {
	t.Helper()

	return e2eHostWith(t, port.LANAllowlist{})
}

// e2eHostWith is e2eHost for computers that may reach the ranges lan.
func e2eHostWith(t *testing.T, lan port.LANAllowlist) *gvx.Host {
	t.Helper()

	return e2eHostIn(t, e2eDir(t), lan)
}

// e2eDir is a fresh directory for a host, with the shared layer cache of
// DALBANG_LAYER_CACHE when that is set.
func e2eDir(t *testing.T) string {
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

	return dir
}

// e2eHostIn is a host over dir for computers that may reach the ranges lan:
// a second one over the same dir is the server started again, perhaps with
// another list.
func e2eHostIn(t *testing.T, dir string, lan port.LANAllowlist) *gvx.Host {
	t.Helper()

	h, err := gvx.NewHost(gvx.HostConfig{
		Platform:    gvx.Platform(os.Getenv("DALBANG_PLATFORM")),
		Image:       os.Getenv("DALBANG_IMAGE"),
		Dir:         dir,
		MemoryBytes: 6 << 30,
		LAN:         lan,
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
