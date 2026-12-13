//go:build linux || darwin

package gvx_test

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sync/errgroup"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

type bootReceipt struct {
	Platform        gvx.Platform `json:"platform"`
	LayerCacheWarm  bool         `json:"layer_cache_warm"`
	StartReturnedMS float64      `json:"start_returned_ms"`
	Signs           []bootSign   `json:"signs"`
	// XvncAlive reports whether Xtigervnc still runs once every wait is over.
	XvncAlive bool `json:"xtigervnc_alive_after_wait"`
	// Compositing reports a compositing manager on the desktop, which delays
	// Xvnc's updates.
	Compositing   bool    `json:"compositing_manager"`
	UsableMS      float64 `json:"usable_desktop_ms"`
	MaxColdBootMS float64 `json:"threshold_cold_boot_ms"`
	// DesktopUsable means every sign showed within the threshold and the VNC
	// server survived the waits.
	DesktopUsable bool `json:"desktop_usable"`
}

// bootSign is one sign of a usable desktop and when it first showed, counted
// from the call to Start.
type bootSign struct {
	Name  string  `json:"name"`
	MS    float64 `json:"ms"`
	Error string  `json:"error,omitempty"`
}

// signCheck looks for a sign once. It reports done when the sign showed, or
// when it never can, and then err says why.
type signCheck func(ctx context.Context) (done bool, err error)

// signProbe looks once for some signs of a usable desktop. look returns the
// signs that showed, each with nil, or with the error that ends its wait
// because it never can show.
type signProbe struct {
	signs []string
	look  func(ctx context.Context) map[string]error
}

// boot starts a cold computer and times it to each sign of a usable desktop,
// all waited for up to the cold-boot threshold.
func (w *wave0) boot(ctx context.Context) *gvx.Computer {
	w.t.Helper()

	entries, err := os.ReadDir(w.cfg.LayerCacheDir)
	if err != nil {
		w.t.Fatal(err)
	}

	rec := &bootReceipt{Platform: w.cfg.Platform, LayerCacheWarm: len(entries) > 0, MaxColdBootMS: ms(maxColdBoot)}
	start := time.Now()

	comp, err := gvx.Start(ctx, w.cfg)
	if err != nil {
		w.t.Fatalf("Start: %v", err)
	}

	rec.StartReturnedMS = ms(time.Since(start))
	w.t.Cleanup(func() { _ = comp.Stop(context.WithoutCancel(ctx)) })

	bootCtx, cancel := context.WithDeadline(ctx, start.Add(maxColdBoot))
	defer cancel()

	rec.Signs = awaitSigns(bootCtx, start,
		frameProbe(comp, w.cfg.VNCPassword),
		processProbe(comp, map[string]string{
			"xfce4-session": `^ubuntu xfce4-session `,
			"xfwm4":         `^ubuntu xfwm4 `,
			"xfce4-panel":   `^ubuntu xfce4-panel `,
			"xfdesktop":     `^ubuntu xfdesktop `,
			"system_dbus":   `^messagebus dbus-daemon .*--system`,
			"session_dbus":  `^ubuntu dbus-daemon .*--session`,
		}),
	)

	rec.XvncAlive = succeeds(ctx, comp, "", "pgrep", "-x", "Xtigervnc")
	rec.DesktopUsable = rec.XvncAlive

	for _, s := range rec.Signs {
		rec.DesktopUsable = rec.DesktopUsable && s.Error == ""
		rec.UsableMS = max(rec.UsableMS, s.MS)
	}

	rec.Compositing = w.compositing(ctx, comp, "on the first cold boot")
	w.writeReceipt("boot", rec)

	if !rec.DesktopUsable {
		w.t.Errorf("the desktop did not come up within %v: %+v", maxColdBoot, rec)
	}

	return comp
}

// cmOwner prints the window that owns the EWMH compositing manager selection
// of the desktop's screen, or 0 when no compositing manager runs.
const cmOwner = `import ctypes, sys
x = ctypes.CDLL("libX11.so.6")
x.XOpenDisplay.argtypes = [ctypes.c_char_p]
x.XOpenDisplay.restype = ctypes.c_void_p
x.XInternAtom.argtypes = [ctypes.c_void_p, ctypes.c_char_p, ctypes.c_int]
x.XInternAtom.restype = ctypes.c_ulong
x.XGetSelectionOwner.argtypes = [ctypes.c_void_p, ctypes.c_ulong]
x.XGetSelectionOwner.restype = ctypes.c_ulong
d = x.XOpenDisplay(b":1")
if not d:
    sys.exit("cannot open display :1")
print(x.XGetSelectionOwner(d, x.XInternAtom(d, b"_NET_WM_CM_S0", 0)))
`

// compositing reports whether a compositing manager runs on the desktop, and
// fails the test, naming the boot by when, if one does. It first waits for
// the window manager to name itself on the root window: xfwm4 4.18 does that
// only after it has taken the compositing manager selection or decided not
// to, so an early look cannot miss the compositor. Output other than a bare 0
// counts as a compositor.
func (w *wave0) compositing(ctx context.Context, comp *gvx.Computer, when string) bool {
	w.t.Helper()

	waitCtx, cancel := context.WithTimeout(ctx, maxColdBoot)
	defer cancel()

	err := pollUntil(waitCtx, func() bool {
		var out strings.Builder

		status, err := comp.Exec(waitCtx, port.ExecSpec{Argv: []string{"xprop", "-display", ":1", "-root", "_NET_SUPPORTING_WM_CHECK"}, User: "ubuntu", Stdout: &out})

		return err == nil && status == 0 && strings.Contains(out.String(), "window id")
	})
	if err != nil {
		w.t.Fatalf("no window manager on :1 within %v: %v", maxColdBoot, err)
	}

	owner := strings.TrimSpace(w.run(ctx, comp, "ubuntu", "python3", "-c", cmOwner))
	if owner != "0" {
		w.t.Errorf("a compositing manager runs %s: window %q owns _NET_WM_CM_S0", when, owner)
	}

	return owner != "0"
}

// awaitSigns runs each probe on its own, once per poll period, until all its
// signs showed or ctx ends, and times each sign from start; a slow probe does
// not delay the others.
func awaitSigns(ctx context.Context, start time.Time, probes ...signProbe) []bootSign {
	var (
		polls errgroup.Group
		mu    sync.Mutex
		signs []bootSign
	)

	stamp := func(name string, err error) {
		mu.Lock()
		defer mu.Unlock()

		signs = append(signs, bootSign{Name: name, MS: ms(time.Since(start)), Error: errText(err)})
	}

	polls.SetLimit(len(probes))

	for _, probe := range probes {
		polls.Go(func() error {
			pending := slices.Clone(probe.signs)

			err := pollUntil(ctx, func() bool {
				shown := probe.look(ctx)
				pending = slices.DeleteFunc(pending, func(name string) bool {
					err, ok := shown[name]
					if ok {
						stamp(name, err)
					}

					return ok
				})

				return len(pending) == 0
			})

			for _, name := range pending {
				stamp(name, err)
			}

			return nil
		})
	}

	// Every poll returns nil: a sign that never showed carries its error.
	_ = polls.Wait()

	slices.SortFunc(signs, func(a, b bootSign) int { return cmp.Compare(a.MS, b.MS) })

	return signs
}

// TestAwaitSigns_stampsEachSignWithin50ms: a sign is timed to within 50 ms of
// showing, however long the other probes take.
func TestAwaitSigns_stampsEachSignWithin50ms(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		shows := start.Add(1030 * time.Millisecond)

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		signs := awaitSigns(ctx, start,
			signProbe{signs: []string{"quick"}, look: func(context.Context) map[string]error {
				if time.Now().Before(shows) {
					return nil
				}

				return map[string]error{"quick": nil}
			}},
			signProbe{signs: []string{"slow"}, look: func(context.Context) map[string]error {
				time.Sleep(300 * time.Millisecond)

				if time.Since(start) < 2*time.Second {
					return nil
				}

				return map[string]error{"slow": nil}
			}},
		)

		for _, s := range signs {
			if s.Name == "quick" && (s.MS < 1030 || s.MS > 1080) {
				t.Errorf("the sign that showed at 1030 ms was stamped at %v ms", s.MS)
			}
		}
	})
}

// frameCheck is done when a handshake with password yields a frame, when the
// server refuses the password, or when it offers no authentication.
func frameCheck(comp *gvx.Computer, password string) signCheck {
	return func(ctx context.Context) (bool, error) {
		err := firstFrame(ctx, comp, password)

		var unguarded *rfb.UnsupportedSecurityError

		return err == nil || errors.Is(err, rfb.ErrAuth) || errors.As(err, &unguarded), err
	}
}

// frameProbe shows rfb_frame once frameCheck is done.
func frameProbe(comp *gvx.Computer, password string) signProbe {
	check := frameCheck(comp, password)

	return signProbe{signs: []string{"rfb_frame"}, look: func(ctx context.Context) map[string]error {
		if done, err := check(ctx); done {
			return map[string]error{"rfb_frame": err}
		}

		return nil
	}}
}

// processProbe shows each sign whose pattern matches a guest process, read as
// "user name command-line" from one ps run per look: polling then starts one
// guest process per period, not one per sign, which on systrap slowed the
// boot it measured.
func processProbe(comp *gvx.Computer, patterns map[string]string) signProbe {
	matchers := make(map[string]*regexp.Regexp, len(patterns))
	for name, pattern := range patterns {
		matchers[name] = regexp.MustCompile(pattern)
	}

	return signProbe{signs: slices.Collect(maps.Keys(matchers)), look: func(ctx context.Context) map[string]error {
		var out strings.Builder

		status, err := comp.Exec(ctx, port.ExecSpec{Argv: []string{"ps", "-e", "-o", "user:32=,comm:32=,args="}, Stdout: &out})
		if err != nil || status != 0 {
			return nil
		}

		shown := map[string]error{}

		for line := range strings.Lines(out.String()) {
			process := strings.Join(strings.Fields(line), " ")

			for name, re := range matchers {
				if re.MatchString(process) {
					shown[name] = nil
				}
			}
		}

		return shown
	}}
}

func errText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}
