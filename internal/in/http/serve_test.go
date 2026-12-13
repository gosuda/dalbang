package http_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	nethttp "net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/in/http"
)

// logRecorder is a slog.Handler that keeps every record, so a test can wait
// for the one it expects.
type logRecorder struct {
	mu sync.Mutex
	// +checklocks:mu
	records []slog.Record
	changed chan struct{}
}

func newLogRecorder() *logRecorder {
	return &logRecorder{changed: make(chan struct{}, 1)}
}

func (*logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (l *logRecorder) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	l.records = append(l.records, r.Clone())
	l.mu.Unlock()

	select {
	case l.changed <- struct{}{}:
	default:
	}

	return nil
}

func (l *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return l }

func (l *logRecorder) WithGroup(string) slog.Handler { return l }

// waitFor waits up to 10 s for a record that match accepts.
func (l *logRecorder) waitFor(t *testing.T, what string, match func(slog.Record) bool) {
	t.Helper()

	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()

	for {
		l.mu.Lock()
		found := slices.ContainsFunc(l.records, match)
		l.mu.Unlock()

		if found {
			return
		}

		select {
		case <-l.changed:
		case <-timeout.C:
			t.Fatalf("no log record of %s", what)
		}
	}
}

// listenAddr waits for Serve to log that server is listening and returns its
// address.
func (l *logRecorder) listenAddr(t *testing.T, server string) string {
	t.Helper()

	var addr string

	l.waitFor(t, server+" listening", func(r slog.Record) bool {
		if r.Message != "listening" {
			return false
		}

		var name string

		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "server":
				name = a.Value.String()
			case "addr":
				addr = a.Value.String()
			}

			return true
		})

		return name == server
	})

	return addr
}

// startServe binds cfg and runs Serve until stop is called or the test
// ends. stop returns the error of Serve.
func startServe(t *testing.T, cfg http.Config, app *fakeApp, logs *logRecorder) (stop func() error) {
	t.Helper()

	ls, err := http.Listen(t.Context(), cfg)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	logger := slog.New(logs)

	handler, err := http.New(app, cfg, testBuild, logger)
	if err != nil {
		_ = ls.Close()
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)

	var wg sync.WaitGroup

	wg.Go(func() {
		result <- http.Serve(ctx, ls, handler, logger)
	})

	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})

	return func() error {
		cancel()
		wg.Wait()

		return <-result
	}
}

// TestListen_refusesNonLoopback: plain HTTP must never accept connections
// from other hosts, and the refusal names the field and prints an IPv4
// address the way an operator writes it.
func TestListen_refusesNonLoopback(t *testing.T) {
	t.Parallel()

	addrs := []string{
		"0.0.0.0:0",
		":0",
		"[::]:0",
		"203.0.113.7:0",
		"[2001:db8::7]:0",
	}

	for _, mode := range []http.Mode{http.ModeLoopback, http.ModeProxy} {
		for _, addr := range addrs {
			t.Run(string(mode)+" "+addr, func(t *testing.T) {
				t.Parallel()

				_, err := http.Listen(t.Context(), http.Config{Mode: mode, Addr: addr})
				wantFieldError(t, err, "addr")

				if !errors.Is(err, http.ErrNotLoopback) || strings.Contains(err.Error(), "::ffff:") {
					t.Errorf("Listen on %s = %v, want ErrNotLoopback with IPv4 unmapped", addr, err)
				}
			})
		}
	}
}

// TestListen_hostNames: a host name binds only when every address it
// resolves to is a loopback address, and Listen binds the address it
// checked instead of resolving the name a second time.
func TestListen_hostNames(t *testing.T) {
	t.Parallel()

	const name = "api.dalbang.invalid"

	loopback, public := netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::ffff:203.0.113.7")
	cases := []struct {
		name     string
		resolved []netip.Addr
		wantErr  bool
	}{
		{"loopback only", []netip.Addr{loopback}, false},
		{"loopback first, then another host", []netip.Addr{loopback, public}, true},
		{"another host", []netip.Addr{public}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			lookup := func(_ context.Context, _, host string) ([]netip.Addr, error) {
				if host != name {
					return nil, fmt.Errorf("lookup %s: no such host", host)
				}

				return tc.resolved, nil
			}

			ls, err := http.ListenResolving(t.Context(), http.Config{Addr: name + ":0"}, lookup)
			if tc.wantErr {
				wantFieldError(t, err, "addr")

				if !errors.Is(err, http.ErrNotLoopback) || !strings.Contains(err.Error(), "resolves to 203.0.113.7:") {
					t.Errorf("Listen = %v, want ErrNotLoopback naming 203.0.113.7 unmapped", err)
				}

				return
			}

			if err != nil {
				t.Fatalf("Listen: %v", err)
			}
			defer func() { _ = ls.Close() }()

			if got := netip.MustParseAddrPort(ls.APIAddr().String()).Addr(); got != loopback {
				t.Errorf("Listen bound %s, want the checked address %s", got, loopback)
			}
		})
	}
}

// TestListen_hostWithoutAddresses: a resolver may answer with no addresses
// and no error, and Listen must refuse that name, not bind or panic.
func TestListen_hostWithoutAddresses(t *testing.T) {
	t.Parallel()

	lookup := func(context.Context, string, string) ([]netip.Addr, error) { return nil, nil }

	ls, err := http.ListenResolving(t.Context(), http.Config{Addr: "api.dalbang.invalid:0"}, lookup)
	if err == nil {
		_ = ls.Close()
	}

	wantFieldError(t, err, "addr")
}

// TestListen_localhost: the name an operator most likely writes binds a
// loopback address through the system resolver.
func TestListen_localhost(t *testing.T) {
	t.Parallel()

	ls, err := http.Listen(t.Context(), http.Config{Addr: "localhost:0"})
	if err != nil {
		t.Fatalf("Listen on localhost:0: %v", err)
	}
	defer func() { _ = ls.Close() }()

	if got := netip.MustParseAddrPort(ls.APIAddr().String()).Addr(); !got.IsLoopback() {
		t.Errorf("Listen on localhost:0 bound %s, want a loopback address", got)
	}
}

// TestListen_addressTaken: an address that cannot be bound is blamed on the
// field that holds it, and a failed acme start releases the address it did
// bind.
func TestListen_addressTaken(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig

	taken, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()

	free, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	freeAddr := free.Addr().String()
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}

	_, err = http.Listen(t.Context(), http.Config{Addr: taken.Addr().String()})
	wantFieldError(t, err, "addr")

	_, err = http.Listen(t.Context(), http.Config{
		Mode: http.ModeACME, Addr: freeAddr, ACMEHTTPAddr: taken.Addr().String(),
		ACMEHosts: []string{"dalbang.example"}, ACMECacheDir: t.TempDir(),
	})
	wantFieldError(t, err, "acme_http_addr")

	again, err := lc.Listen(t.Context(), "tcp", freeAddr)
	if err != nil {
		t.Fatalf("the API address of the failed acme start is still bound: %v", err)
	}

	_ = again.Close()
}

// wantFieldError fails the test unless err is a *http.FieldError for field.
func wantFieldError(t *testing.T, err error, field string) {
	t.Helper()

	if fe, ok := errors.AsType[*http.FieldError](err); !ok || fe.Field != field {
		t.Errorf("error %v, want a FieldError for %s", err, field)
	}
}

func TestServe_loopback(t *testing.T) {
	t.Parallel()

	for _, addr := range []string{"127.0.0.1:0", "[::ffff:127.0.0.1]:0"} {
		t.Run(addr, func(t *testing.T) {
			t.Parallel()

			logs := newLogRecorder()
			stop := startServe(t, http.Config{Addr: addr}, newFakeApp(), logs)

			client := &nethttp.Client{Transport: &nethttp.Transport{DisableKeepAlives: true}}

			resp := get(t, client, "http://"+logs.listenAddr(t, "api")+"/healthz")
			if resp.StatusCode != 200 {
				t.Errorf("GET /healthz = %d, want 200", resp.StatusCode)
			}

			if err := stop(); err != nil {
				t.Errorf("Serve after its context ended = %v, want nil", err)
			}
		})
	}
}

func get(t *testing.T, client *nethttp.Client, url string) *nethttp.Response {
	t.Helper()

	r, err := nethttp.NewRequestWithContext(t.Context(), "GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(r)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	return resp
}

// TestServe_proxyUnixSocket also shows the graceful shutdown: a request in
// flight when the context ends still gets its answer.
func TestServe_proxyUnixSocket(t *testing.T) {
	t.Parallel()

	socket := filepath.Join(t.TempDir(), "api.sock")
	app := newFakeApp()
	app.readyEntered, app.readyRelease = make(chan struct{}), make(chan struct{})

	logs := newLogRecorder()
	stop := startServe(t, http.Config{Mode: http.ModeProxy, Addr: socket}, app, logs)
	logs.listenAddr(t, "api")

	client := &nethttp.Client{Transport: &nethttp.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer

			return d.DialContext(ctx, "unix", socket)
		},
	}}

	status := make(chan int, 1)

	var wg sync.WaitGroup

	wg.Go(func() {
		r, err := nethttp.NewRequestWithContext(context.WithoutCancel(t.Context()), "GET", "http://proxy/readyz", nil)
		if err != nil {
			status <- 0

			return
		}

		resp, err := client.Do(r)
		if err != nil {
			status <- 0

			return
		}

		status <- resp.StatusCode
		_ = resp.Body.Close()
	})

	select {
	case <-app.readyEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("GET /readyz never reached the app")
	}

	stopped := make(chan error, 1)

	wg.Go(func() { stopped <- stop() })

	select {
	case err := <-stopped:
		t.Fatalf("Serve returned %v while a request was in flight", err)
	case <-time.After(200 * time.Millisecond):
	}

	close(app.readyRelease)
	wg.Wait()

	if got := <-status; got != 200 {
		t.Errorf("the request in flight at shutdown got %d, want 200", got)
	}

	if err := <-stopped; err != nil {
		t.Errorf("Serve after its context ended = %v, want nil", err)
	}

	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket after shutdown: %v, want it removed", err)
	}

	logs.waitFor(t, "the proxy notice", func(r slog.Record) bool {
		return strings.Contains(r.Message, "TLS is the reverse proxy's job")
	})
}

// TestListen_proxySocketFile: a socket file left by a server that died
// without closing its listener is replaced. A socket a server still listens on, and a file that
// is no socket, stay untouched and fail the bind.
func TestListen_proxySocketFile(t *testing.T) {
	t.Parallel()

	listen := func(socket string) (*http.Listeners, error) {
		return http.Listen(t.Context(), http.Config{Mode: http.ModeProxy, Addr: socket})
	}

	t.Run("left by a crash", func(t *testing.T) {
		t.Parallel()

		socket := unixSocketPath(t)
		crashed := listenUnix(t, socket)
		crashed.SetUnlinkOnClose(false)
		_ = crashed.Close()

		ls, err := listen(socket)
		if err != nil {
			t.Fatalf("Listen over a stale socket: %v", err)
		}

		_ = ls.Close()
	})

	t.Run("in use", func(t *testing.T) {
		t.Parallel()

		socket := unixSocketPath(t)
		live := listenUnix(t, socket)
		defer func() { _ = live.Close() }()

		_, err := listen(socket)
		wantFieldError(t, err, "addr")

		var d net.Dialer

		conn, err := d.DialContext(t.Context(), "unix", socket)
		if err != nil {
			t.Fatalf("the live socket no longer answers: %v", err)
		}

		_ = conn.Close()
	})

	t.Run("not a socket", func(t *testing.T) {
		t.Parallel()

		path := unixSocketPath(t)
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, err := listen(path)
		wantFieldError(t, err, "addr")

		if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
			t.Errorf("the file holds %q (%v), want it untouched", data, err)
		}
	})
}

// unixSocketPath is short enough for a Unix socket on every host: t.TempDir
// puts the test's whole name under macOS's already long temporary directory,
// which can pass the 104-byte sun_path limit.
func unixSocketPath(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "d")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	return filepath.Join(dir, "api.sock")
}

func listenUnix(t *testing.T, path string) *net.UnixListener {
	t.Helper()

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}

	unix, ok := ln.(*net.UnixListener)
	if !ok {
		t.Fatalf("listener %T is not a *net.UnixListener", ln)
	}

	return unix
}

func TestListen_acmeNeedsHostsAndCache(t *testing.T) {
	t.Parallel()

	cases := map[string]http.Config{
		"acme_hosts":     {ACMECacheDir: t.TempDir()},
		"acme_cache_dir": {ACMEHosts: []string{"dalbang.example"}},
	}

	for field, cfg := range cases {
		t.Run(field, func(t *testing.T) {
			t.Parallel()

			cfg.Mode, cfg.Addr, cfg.ACMEHTTPAddr = http.ModeACME, "127.0.0.1:0", "127.0.0.1:0"

			_, err := http.Listen(t.Context(), cfg)
			wantFieldError(t, err, field)
		})
	}
}

// TestServe_acmeHostPolicy never offers an allowed name over TLS, since that
// would ask Let's Encrypt for a certificate.
func TestServe_acmeHostPolicy(t *testing.T) {
	t.Parallel()

	logs := newLogRecorder()
	stop := startServe(t, http.Config{
		Mode:         http.ModeACME,
		Addr:         "127.0.0.1:0",
		ACMEHTTPAddr: "127.0.0.1:0",
		ACMEHosts:    []string{"dalbang.example"},
		ACMECacheDir: t.TempDir(),
	}, newFakeApp(), logs)

	challenges := "http://" + logs.listenAddr(t, "acme-http")
	noRedirects := &nethttp.Client{
		Transport: &nethttp.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*nethttp.Request, []*nethttp.Request) error {
			return nethttp.ErrUseLastResponse
		},
	}

	cases := []struct {
		name, host, path string
		wantStatus       int
		wantLocation     string
	}{
		{"challenge for another host", "other.example", "/.well-known/acme-challenge/token", 403, ""},
		{"challenge for an allowed host", "dalbang.example", "/.well-known/acme-challenge/token", 404, ""},
		{"anything else", "dalbang.example", "/v1/me?x=1", 302, "https://dalbang.example/v1/me?x=1"},
	}

	for _, tc := range cases {
		r, err := nethttp.NewRequestWithContext(t.Context(), "GET", challenges+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}

		r.Host = tc.host

		resp, err := noRedirects.Do(r)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}

		_ = resp.Body.Close()

		if resp.StatusCode != tc.wantStatus || resp.Header.Get("Location") != tc.wantLocation {
			t.Errorf("%s: %d to %q, want %d to %q", tc.name, resp.StatusCode, resp.Header.Get("Location"), tc.wantStatus, tc.wantLocation)
		}
	}

	dialer := &tls.Dialer{Config: &tls.Config{ServerName: "other.example", MinVersion: tls.VersionTLS12}}
	if conn, err := dialer.DialContext(t.Context(), "tcp", logs.listenAddr(t, "api")); err == nil {
		_ = conn.Close()

		t.Error("TLS handshake for a host outside the allowlist succeeded")
	}

	logs.waitFor(t, "the refused TLS handshake", func(r slog.Record) bool {
		return strings.Contains(r.Message, `host "other.example" not configured`)
	})

	if err := stop(); err != nil {
		t.Errorf("Serve after its context ended = %v, want nil", err)
	}
}
