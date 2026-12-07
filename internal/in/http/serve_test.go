package http_test

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	nethttp "net/http"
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

// startServe runs Serve until stop is called or the test ends. stop returns
// the error of Serve.
func startServe(t *testing.T, cfg http.Config, app *fakeApp, logs *logRecorder) (stop func() error) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)

	var wg sync.WaitGroup

	wg.Go(func() {
		logger := slog.New(logs)
		result <- http.Serve(ctx, cfg, http.New(app, testVersion, logger), logger)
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

func TestServe_refusesNonLoopback(t *testing.T) {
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

				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()

				logger := slog.New(slog.DiscardHandler)
				err := http.Serve(ctx, http.Config{Mode: mode, Addr: addr}, http.New(newFakeApp(), testVersion, logger), logger)

				if !errors.Is(err, http.ErrNotLoopback) {
					t.Errorf("Serve on %s = %v, want ErrNotLoopback", addr, err)
				}
			})
		}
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

func TestServe_acmeNeedsHostsAndCache(t *testing.T) {
	t.Parallel()

	cases := map[string]http.Config{
		"no hosts":           {ACMECacheDir: t.TempDir()},
		"no cache directory": {ACMEHosts: []string{"dalbang.example"}},
	}

	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg.Mode, cfg.Addr, cfg.ACMEHTTPAddr = http.ModeACME, "127.0.0.1:0", "127.0.0.1:0"

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			logger := slog.New(slog.DiscardHandler)
			if err := http.Serve(ctx, cfg, http.New(newFakeApp(), testVersion, logger), logger); err == nil || ctx.Err() != nil {
				t.Errorf("Serve = %v after %v, want a refusal before listening", err, ctx.Err())
			}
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
