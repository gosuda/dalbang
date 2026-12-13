//go:build linux || darwin

package gvx_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/out/rfb/vncauth"
	"gosuda.org/dalbang/internal/port"
)

const (
	// vncAuthFile is where the desktop boot keeps the VNC password.
	vncAuthFile = "/root/.vnc/passwd"
	// xauthCommandFile carries the X cookie to xauth during the boot.
	xauthCommandFile = "/root/.vnc/xauth"
)

type seamReceipt struct {
	Platform  gvx.Platform    `json:"platform"`
	BootFiles []bootFileCheck `json:"boot_files"`
	// A guest sleep 60 run under a 1 s context.
	ExecTimeoutReturnedMS float64   `json:"exec_timeout_returned_ms"`
	ExecTimeoutError      string    `json:"exec_timeout_error"`
	SleepGoneAfterTimeout bool      `json:"sleep_gone_after_timeout"`
	VNCPassword           vncSecret `json:"vnc_password"`
	// The guest's listening TCP sockets: Xtigervnc on loopback only, and
	// no websockify.
	VNCListeners   []netip.AddrPort `json:"listeners_5901"`
	NoVNCListeners []netip.AddrPort `json:"listeners_6080"`
	Access         guestAccess      `json:"access"`
	Env            desktopEnv       `json:"env"`
	// An exec without a User, as the agent's commands run, creates a file
	// in /workspace on a fresh computer.
	WorkspaceWritable bool `json:"workspace_writable_by_agent"`
}

type bootFileCheck struct {
	Path        string `json:"path"`
	ModeOwner   string `json:"mode_owner"`
	SameContent bool   `json:"same_as_boot_dir"`
}

// vncSecret records what guest commands learn of the VNC password, in plain
// text or as the bytes of its file, which a public key turns back into it.
type vncSecret struct {
	FileModeOwner string `json:"file_mode_owner"`
	// An exec without a User, as the agent's commands run, that prints its
	// user, then runs env and cat on the file.
	AgentUser   string `json:"agent_exec_user"`
	AgentStatus int    `json:"agent_env_cat_status"`
	AgentLeak   bool   `json:"agent_env_cat_leaks"`
	// An exec as root that runs env: gvx merges the sandbox environment
	// into every exec.
	RootEnvLeak bool `json:"root_env_leaks"`
}

// seam exercises each call of the adapter on the booted guest.
func (w *wave0) seam(ctx context.Context, comp *gvx.Computer) {
	w.t.Helper()

	rec := &seamReceipt{Platform: w.cfg.Platform, BootFiles: w.bootFiles(ctx, comp)}

	w.execTimeout(ctx, comp, rec)
	rec.VNCPassword = w.vncSecret(ctx, comp)
	rec.VNCListeners = w.listeners(ctx, comp, vncPort)
	rec.NoVNCListeners = w.listeners(ctx, comp, 6080)
	rec.Access = w.access(ctx, comp)
	rec.Env = w.desktopEnv(ctx, comp)
	rec.WorkspaceWritable = succeeds(ctx, comp, "", "sh", "-c", `touch /workspace/probe && rm /workspace/probe`)
	w.writeReceipt("seam", rec)

	if !rec.WorkspaceWritable {
		w.t.Error("the desktop user cannot create a file in /workspace")
	}

	exposed := func(a netip.AddrPort) bool { return !a.Addr().IsLoopback() }
	if len(rec.VNCListeners) == 0 || slices.ContainsFunc(rec.VNCListeners, exposed) || len(rec.NoVNCListeners) > 0 {
		w.t.Errorf("listeners on 5901 %v, want loopback only; on 6080 %v, want none", rec.VNCListeners, rec.NoVNCListeners)
	}
}

// listeners lists the guest's listening TCP sockets on port.
func (w *wave0) listeners(ctx context.Context, comp *gvx.Computer, port uint16) []netip.AddrPort {
	w.t.Helper()

	const tcpListen = "0A"

	var found []netip.AddrPort

	for line := range strings.Lines(w.run(ctx, comp, "", "cat", "/proc/net/tcp", "/proc/net/tcp6")) {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[3] != tcpListen {
			continue
		}

		if addr, ok := procAddr(fields[1]); ok && addr.Port() == port {
			found = append(found, addr)
		}
	}

	return found
}

// procAddr decodes an address of /proc/net/tcp: the IP in hex as 32-bit
// words in little-endian order, a colon, the port in hex.
func procAddr(s string) (netip.AddrPort, bool) {
	ipHex, portHex, _ := strings.Cut(s, ":")

	raw, err := hex.DecodeString(ipHex)
	if err != nil || len(raw)%4 != 0 {
		return netip.AddrPort{}, false
	}

	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}

	for i := 0; i < len(raw); i += 4 {
		slices.Reverse(raw[i : i+4])
	}

	ip, ok := netip.AddrFromSlice(raw)

	return netip.AddrPortFrom(ip.Unmap(), uint16(port)), ok
}

func (w *wave0) bootFiles(ctx context.Context, comp *gvx.Computer) []bootFileCheck {
	w.t.Helper()

	files := map[string]string{
		"/usr/local/bin/chromium":                             "boot/chromium",
		"/etc/chromium/policies/managed/chromium-policy.json": "boot/chromium-policy.json",
		"/etc/xdg/xfce4/xfconf/xfce-perchannel-xml/xfwm4.xml": "boot/xfwm4.xml",
	}

	var checks []bootFileCheck

	for guest, local := range files {
		want, err := os.ReadFile(local)
		if err != nil {
			w.t.Fatal(err)
		}

		sum := sha256.Sum256(want)
		got := strings.Fields(w.run(ctx, comp, "", "sha256sum", guest))
		mode := strings.TrimSpace(w.run(ctx, comp, "", "stat", "-c", "%a %U:%G", guest))

		checks = append(checks, bootFileCheck{Path: guest, ModeOwner: mode, SameContent: got[0] == hex.EncodeToString(sum[:])})
	}

	for _, c := range checks {
		if !c.SameContent {
			w.t.Errorf("boot file %s differs from the boot dir", c.Path)
		}
	}

	return checks
}

func (w *wave0) execTimeout(ctx context.Context, comp *gvx.Computer, rec *seamReceipt) {
	w.t.Helper()

	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	start := time.Now()
	_, err := comp.Exec(short, port.ExecSpec{Argv: []string{"sleep", "60"}})
	rec.ExecTimeoutReturnedMS, rec.ExecTimeoutError = ms(time.Since(start)), errText(err)
	rec.SleepGoneAfterTimeout = !succeeds(ctx, comp, "", "pgrep", "-f", "-x", "sleep 60")

	if !errors.Is(err, context.DeadlineExceeded) || !rec.SleepGoneAfterTimeout {
		w.t.Errorf("Exec(sleep 60) under a 1 s context = %v; sleep gone: %v", err, rec.SleepGoneAfterTimeout)
	}
}

// vncSecret tries, as the agent's commands run, to read the VNC password.
func (w *wave0) vncSecret(ctx context.Context, comp *gvx.Computer) vncSecret {
	w.t.Helper()

	file := vncauth.PasswordFile(w.cfg.VNCPassword)
	forms := []string{w.cfg.VNCPassword, string(file[:]), hex.EncodeToString(file[:])}
	leaks := func(out string) bool {
		return slices.ContainsFunc(forms, func(form string) bool { return strings.Contains(out, form) })
	}

	var out strings.Builder

	status, err := comp.Exec(ctx, port.ExecSpec{
		Argv:   []string{"sh", "-c", `id -un; env; cat "$1"`, "sh", vncAuthFile},
		Stdout: &out,
		Stderr: &out,
	})
	if err != nil {
		w.t.Fatal(err)
	}

	var stat strings.Builder

	_, _ = comp.Exec(ctx, port.ExecSpec{Argv: []string{"stat", "-c", "%a %U:%G", vncAuthFile}, User: "root", Stdout: &stat, Stderr: &stat})

	user, _, _ := strings.Cut(out.String(), "\n")
	rec := vncSecret{
		FileModeOwner: strings.TrimSpace(stat.String()),
		AgentUser:     user,
		AgentStatus:   status,
		AgentLeak:     leaks(out.String()),
		RootEnvLeak:   leaks(w.run(ctx, comp, "root", "env")),
	}

	if rec.AgentUser != "ubuntu" || rec.AgentStatus == 0 || rec.AgentLeak || rec.RootEnvLeak {
		w.t.Errorf("a guest command learns the VNC password: %+v", rec)
	}

	return rec
}

// guestAccess records what reaches the desktop without its secrets: RFB
// clients with a wrong password or none, and X clients by user.
type guestAccess struct {
	WrongPasswordErr string `json:"rfb_wrong_password_error"`
	NoPasswordErr    string `json:"rfb_no_password_error"`
	// The desktop user holds the X cookie; nobody does not.
	XAsUbuntu bool `json:"x_display_as_ubuntu"`
	XAsNobody bool `json:"x_display_as_nobody"`
	// XAuthority lists path, mode and owner of both copies of the cookie.
	XAuthority []string `json:"xauthority_files"`
	// The file that carried the cookie to xauth is gone once xauth read it.
	XauthCommandsGone bool `json:"xauth_command_file_removed"`
}

// access checks that only the holders of the desktop's secrets reach it.
func (w *wave0) access(ctx context.Context, comp *gvx.Computer) guestAccess {
	w.t.Helper()

	wrong := firstFrame(ctx, comp, rand.Text()[:8])
	none := firstFrame(ctx, comp, "")

	var files strings.Builder

	_, _ = comp.Exec(ctx, port.ExecSpec{
		Argv:   []string{"stat", "-c", "%n %a %U:%G", "/root/.Xauthority", "/home/ubuntu/.Xauthority"},
		User:   "root",
		Stdout: &files,
	})

	acc := guestAccess{
		WrongPasswordErr:  errText(wrong),
		NoPasswordErr:     errText(none),
		XAsUbuntu:         succeeds(ctx, comp, "ubuntu", "xdpyinfo", "-display", ":1"),
		XAsNobody:         succeeds(ctx, comp, "nobody", "xdpyinfo", "-display", ":1"),
		XAuthority:        strings.Split(strings.TrimSpace(files.String()), "\n"),
		XauthCommandsGone: succeeds(ctx, comp, "root", "test", "!", "-e", xauthCommandFile),
	}

	want := []string{"/root/.Xauthority 600 root:root", "/home/ubuntu/.Xauthority 600 ubuntu:ubuntu"}
	if !errors.Is(wrong, rfb.ErrAuth) || !errors.Is(none, rfb.ErrAuth) || !acc.XAsUbuntu || acc.XAsNobody || !slices.Equal(acc.XAuthority, want) || !acc.XauthCommandsGone {
		w.t.Errorf("the desktop admits a client without its secrets, or its cookie files are off: %+v", acc)
	}

	return acc
}

// desktopEnv holds what the guest environment says of the desktop beside
// what the X server reports.
type desktopEnv struct {
	Resolution string `json:"VNC_RESOLUTION"`
	Screen     string `json:"xdpyinfo_dimensions"`
	NoVNCPort  string `json:"NOVNC_PORT"`
}

// desktopEnv checks the guest environment against the running desktop:
// the resolution it names is the screen's, and it names no noVNC port,
// since nothing serves one.
func (w *wave0) desktopEnv(ctx context.Context, comp *gvx.Computer) desktopEnv {
	w.t.Helper()

	var d desktopEnv

	for line := range strings.Lines(w.run(ctx, comp, "", "env")) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")

		switch key {
		case "VNC_RESOLUTION":
			d.Resolution = value
		case "NOVNC_PORT":
			d.NoVNCPort = value
		}
	}

	for line := range strings.Lines(w.run(ctx, comp, "", "xdpyinfo", "-display", ":1")) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "dimensions:" {
			d.Screen = f[1]
		}
	}

	if d.Resolution != d.Screen || d.NoVNCPort != "" {
		w.t.Errorf("the guest environment misstates the desktop: %+v", d)
	}

	return d
}
