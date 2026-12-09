//go:build linux

package gvx

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"fmt"
	"path"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/out/rfb/vncauth"
	"gosuda.org/dalbang/internal/port"
)

// The guest gets these after every cold boot, so the image needs no rebuild
// when the Chromium flags, its policy or the window manager's settings change.
//
//go:embed boot/chromium boot/chromium-policy.json boot/xfwm4.xml
var bootFS embed.FS

const (
	desktopUser = "ubuntu"
	// rootUser runs the boot steps that need root, and nothing else.
	rootUser = "root"
	display  = ":1"
	rfbPort  = "5901"
	geometry = "1280x800"
	dpi      = "96"
	// vncAuthFile holds the VNC password and is root's alone: commands run
	// as ubuntu hold no capabilities, and gvx ignores set-user-ID bits. It
	// stays for the life of the guest, because Xtigervnc reads it again on
	// every authentication.
	vncAuthFile = "/root/.vnc/passwd"
	// xAuthority holds the cookie that X clients of the display must present;
	// Xtigervnc reads it with -auth, and the desktop user gets a copy.
	xAuthority = "/root/.Xauthority"
	// xauthCommands carries the cookie to xauth in a root-only file, since an
	// argument or environment variable would show it to every guest process.
	xauthCommands = "/root/.vnc/xauth"
	// displayWait bounds the wait for Xtigervnc to answer on its display. It
	// starts in well under a second; TigerVNC's own wrapper gives it 30 s.
	displayWait = 30 * time.Second
	displayPoll = 50 * time.Millisecond
)

// desktopEnv overrides what the image's environment says about the desktop
// with the desktop bootDesktop starts. The image's entrypoint, which this
// boot replaces, serves noVNC on NOVNC_PORT; gvx can override an image
// variable but not remove it, so NOVNC_PORT is left empty.
func desktopEnv() []string {
	return []string{"DISPLAY=" + display, "VNC_PORT=" + rfbPort, "VNC_RESOLUTION=" + geometry, "VNC_DPI=" + dpi, "NOVNC_PORT="}
}

// bootDesktop starts the desktop of a cold guest in place of the image's
// entrypoint, whose TigerVNC wrapper kills Xtigervnc under gvx
// v0.35.10002026113000 because a port probe passes there that should fail.
// gfire-sigs/gvx#412 makes that probe fail; once a gvx release with it is
// pinned, delete this boot and start the image's entrypoint instead.
// Xtigervnc runs as root so that its password file and X cookie can stay
// root's; the XFCE session runs as ubuntu, started by the image's xstartup,
// and reaches the display with ubuntu's copy of the cookie.
func (c *Computer) bootDesktop(ctx context.Context, vncPassword string) error {
	if err := c.writeBootFiles(ctx, vncPassword); err != nil {
		return fmt.Errorf("write boot files: %w", err)
	}

	steps := [][]string{
		// The home volume starts empty; the image's entrypoint seeds it so.
		{"sh", "-c", `test -d "$1/.config/xfce4" || { cp -a /etc/skel/. "$1/" && chown -R "$2:$2" "$1"; }`, "sh", homeDir, desktopUser},
		// The workspace volume's root is root's when gvx makes it; the
		// desktop user, whose files the file tools write there, owns it.
		{"chown", desktopUser + ":" + desktopUser, workspaceDir},
		// The home volume is the agent's: rm clears whatever it left at the
		// path, a link without following it, before install writes the copy.
		{"sh", "-c", `xauth -q -f "$1" source "$2" && rm "$2" && rm -rf "$4/.Xauthority" && install -m 600 -o "$3" -g "$3" "$1" "$4/.Xauthority"`, "sh", xAuthority, xauthCommands, desktopUser, homeDir},
		{"/etc/init.d/dbus", "start"},
		detached(
			"Xtigervnc", display, "-localhost=1", "-rfbport", rfbPort,
			"-geometry", geometry, "-depth", "24", "-dpi", dpi,
			"-SecurityTypes", "VncAuth", "-PasswordFile", vncAuthFile,
			"-auth", xAuthority,
			// Every RFB peer is 127.0.0.1, so a blacklist would let any
			// guest process lock the driver out.
			"-UseBlacklist=0",
		),
	}

	for _, argv := range steps {
		if err := c.run(ctx, port.ExecSpec{Argv: argv, User: rootUser}); err != nil {
			return err
		}
	}

	if err := c.awaitDisplay(ctx); err != nil {
		return err
	}

	// The image ships xstartup without the execute bit; its entrypoint
	// installs an executable copy into the home volume.
	return c.run(ctx, port.ExecSpec{
		Argv: detached("bash", "/usr/local/share/xstartup"),
		User: desktopUser,
		Env:  []string{"DISPLAY=" + display, "XDG_SESSION_TYPE=x11", "XDG_SESSION_CLASS=user"},
	})
}

// detached runs argv in a session of its own with its stdio on /dev/null,
// through a launcher that exits at once: an exec that still runs blocks
// Checkpoint.
func detached(argv ...string) []string {
	return append([]string{"sh", "-c", `setsid -f "$@" </dev/null >/dev/null 2>&1`, "sh"}, argv...)
}

// run executes spec and fails unless it exits 0, quoting its stderr.
func (c *Computer) run(ctx context.Context, spec port.ExecSpec) error {
	var stderr strings.Builder

	spec.Stderr = &stderr

	status, err := c.Exec(ctx, spec)
	if err != nil {
		return err
	}

	if status != 0 {
		return fmt.Errorf("%q exited with status %d: %s", spec.Argv, status, strings.TrimSpace(stderr.String()))
	}

	return nil
}

// awaitDisplay polls the display as the desktop user until it answers, as
// the image's entrypoint does before the session may start.
func (c *Computer) awaitDisplay(ctx context.Context) error {
	waitCtx, cancel := context.WithTimeout(ctx, displayWait)
	defer cancel()

	probe := port.ExecSpec{Argv: []string{"xdpyinfo", "-display", display}, User: desktopUser}

	tick := time.NewTicker(displayPoll)
	defer tick.Stop()

	for {
		err := c.run(waitCtx, probe)
		if err == nil {
			return nil
		}

		select {
		case <-waitCtx.Done():
			return fmt.Errorf("display %s never answered: %w", display, err)
		case <-tick.C:
		}
	}
}

// bootEntry is a file of the boot archive, or a directory when its path ends
// in a slash. Import writes it as root.
type bootEntry struct {
	path string
	mode int64
	body []byte
}

func (c *Computer) writeBootFiles(ctx context.Context, vncPassword string) error {
	chromium, err := bootFS.ReadFile("boot/chromium")
	if err != nil {
		return err
	}

	policy, err := bootFS.ReadFile("boot/chromium-policy.json")
	if err != nil {
		return err
	}

	wm, err := bootFS.ReadFile("boot/xfwm4.xml")
	if err != nil {
		return err
	}

	var cookie [16]byte

	// rand.Read does not fail: it crashes the program if the system has no randomness.
	_, _ = rand.Read(cookie[:])

	archive, err := packBoot([]bootEntry{
		{path: port.GuestBrowserCommand, mode: 0o755, body: chromium},
		// Chromium reads managed policy only from this directory, which the
		// image does not create.
		{path: "/etc/chromium/", mode: 0o755},
		{path: "/etc/chromium/policies/", mode: 0o755},
		{path: "/etc/chromium/policies/managed/", mode: 0o755},
		{path: "/etc/chromium/policies/managed/chromium-policy.json", mode: 0o644, body: policy},
		// xfwm4's compositor holds Xvnc's framebuffer updates back, past the
		// 200 ms input bound on some keystrokes. The home volume's xfwm4
		// settings come from the image's skel and turn it on, and they win
		// over a system value unless that value is locked: unlocked="root"
		// locks it for the desktop user, on a fresh home and on one that was
		// seeded before.
		{path: "/etc/xdg/xfce4/xfconf/xfce-perchannel-xml/xfwm4.xml", mode: 0o644, body: wm},
		{path: path.Dir(vncAuthFile) + "/", mode: 0o700},
		vncPasswordFile(vncPassword),
		{path: xauthCommands, mode: 0o600, body: fmt.Appendf(nil, "add %s . %x\n", display, cookie[:])},
	})
	if err != nil {
		return err
	}

	return c.Import(ctx, port.ImportSpec{Dir: "/", User: rootUser}, archive)
}

// writeVNCPassword replaces the VNC password of a running desktop: Xtigervnc
// reads its password file again on every authentication.
func (c *Computer) writeVNCPassword(ctx context.Context, password string) error {
	archive, err := packBoot([]bootEntry{vncPasswordFile(password)})
	if err != nil {
		return err
	}

	return c.Import(ctx, port.ImportSpec{Dir: "/", User: rootUser}, archive)
}

func vncPasswordFile(password string) bootEntry {
	passwd := vncauth.PasswordFile(password)

	return bootEntry{path: vncAuthFile, mode: 0o600, body: passwd[:]}
}

func packBoot(entries []bootEntry) (*bytes.Buffer, error) {
	var buf bytes.Buffer

	tw := tar.NewWriter(&buf)

	for _, e := range entries {
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: strings.TrimPrefix(e.path, "/"), Mode: e.mode, Size: int64(len(e.body))}
		if strings.HasSuffix(e.path, "/") {
			hdr.Typeflag = tar.TypeDir
		}

		if err := tw.WriteHeader(hdr); err != nil {
			return nil, fmt.Errorf("pack %s: %w", e.path, err)
		}

		if _, err := tw.Write(e.body); err != nil {
			return nil, fmt.Errorf("pack %s: %w", e.path, err)
		}
	}

	if err := tw.Close(); err != nil {
		return nil, fmt.Errorf("pack boot files: %w", err)
	}

	return &buf, nil
}
