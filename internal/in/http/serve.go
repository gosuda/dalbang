package http

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	nethttp "net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

// Mode is where TLS happens.
type Mode string

const (
	// ModeLoopback serves plain HTTP on loopback only. It is the mode of a
	// first run, before TLS is configured.
	ModeLoopback Mode = "loopback"
	// ModeProxy serves plain HTTP to a reverse proxy on the same host that
	// terminates TLS, on loopback or on a Unix socket.
	ModeProxy Mode = "proxy"
	// ModeACME serves HTTPS with certificates that it gets and renews from
	// Let's Encrypt.
	ModeACME Mode = "acme"
)

// Config says where Serve listens and how it gets TLS.
type Config struct {
	// Mode is ModeLoopback when empty.
	Mode Mode
	// Addr is the address of the API. In loopback and proxy mode it is a
	// host:port whose host resolves to loopback addresses only, and in proxy
	// mode it may instead be the absolute path of a Unix socket; it
	// defaults to 127.0.0.1:8080. In acme mode it is the HTTPS address,
	// :443 by default.
	Addr string
	// ACMEHosts are the only host names acme mode gets certificates for.
	ACMEHosts []string
	// ACMECacheDir keeps the ACME account key and the certificates across
	// restarts, so a restart does not ask the CA again.
	ACMECacheDir string
	// ACMEHTTPAddr answers HTTP-01 challenges and redirects every other
	// request to HTTPS; :80 by default.
	ACMEHTTPAddr string
}

// ErrNotLoopback means a plain HTTP address would accept connections from
// other hosts.
var ErrNotLoopback = errors.New("plain HTTP listens on loopback addresses only")

const (
	defaultPlainAddr  = "127.0.0.1:8080"
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	shutdownTimeout   = 10 * time.Second
)

// Serve serves handler as cfg says until ctx ends, then shuts down
// gracefully: it stops accepting and waits up to 10 s for the requests in
// flight. It returns nil after a shutdown that ctx started, and an error when
// a listener cannot start or fails.
func Serve(ctx context.Context, cfg Config, handler nethttp.Handler, logger *slog.Logger) error {
	switch cfg.Mode {
	case ModeLoopback, "":
		ln, err := listenLoopback(ctx, cmp.Or(cfg.Addr, defaultPlainAddr))
		if err != nil {
			return err
		}

		return serve(ctx, logger, &listening{name: "api", srv: newServer(handler, logger), ln: ln})
	case ModeProxy:
		ln, err := listenProxied(ctx, cmp.Or(cfg.Addr, defaultPlainAddr))
		if err != nil {
			return err
		}

		logger.InfoContext(ctx, "serving plain HTTP; TLS is the reverse proxy's job")

		return serve(ctx, logger, &listening{name: "api", srv: newServer(handler, logger), ln: ln})
	case ModeACME:
		return serveACME(ctx, cfg, handler, logger)
	default:
		return fmt.Errorf("unknown TLS mode %q", cfg.Mode)
	}
}

// listenLoopback resolves the host of addr, requires every address it
// resolves to be a loopback address, and binds the first. An empty host
// would bind every interface.
func listenLoopback(ctx context.Context, addr string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("listen address: %w", err)
	}

	if host == "" {
		return nil, fmt.Errorf("%w: %q names no host, so it binds every interface", ErrNotLoopback, addr)
	}

	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", host, err)
	}

	for _, ip := range ips {
		if !ip.IsLoopback() {
			return nil, fmt.Errorf("%w: %q resolves to %s", ErrNotLoopback, addr, ip)
		}
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort(ips[0].String(), port))
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}

	return ln, nil
}

// listenProxied takes a Unix socket path or a loopback address; either keeps
// plain HTTP on this host.
func listenProxied(ctx context.Context, addr string) (net.Listener, error) {
	if !strings.HasPrefix(addr, "/") {
		return listenLoopback(ctx, addr)
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "unix", addr)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}

	return ln, nil
}

// serveACME serves handler over HTTPS with certificates for cfg.ACMEHosts
// only, and answers HTTP-01 challenges on a second listener that redirects
// every other request to HTTPS. When either server stops, both do.
func serveACME(ctx context.Context, cfg Config, handler nethttp.Handler, logger *slog.Logger) error {
	switch {
	case len(cfg.ACMEHosts) == 0:
		return errors.New("acme mode needs at least one host name")
	case cfg.ACMECacheDir == "":
		return errors.New("acme mode needs a cache directory")
	}

	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(cfg.ACMEHosts...),
		Cache:      autocert.DirCache(cfg.ACMECacheDir),
	}

	api := &listening{name: "api", srv: newServer(handler, logger), tls: true}
	api.srv.TLSConfig = m.TLSConfig()
	api.srv.TLSConfig.MinVersion = tls.VersionTLS12
	challenges := &listening{name: "acme-http", srv: newServer(m.HTTPHandler(nil), logger)}

	var (
		lc  net.ListenConfig
		err error
	)

	if api.ln, err = lc.Listen(ctx, "tcp", cmp.Or(cfg.Addr, ":443")); err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	if challenges.ln, err = lc.Listen(ctx, "tcp", cmp.Or(cfg.ACMEHTTPAddr, ":80")); err != nil {
		return errors.Join(fmt.Errorf("listen: %w", err), api.ln.Close())
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg           sync.WaitGroup
		challengeErr error
	)

	wg.Go(func() {
		challengeErr = serve(ctx, logger, challenges)

		cancel()
	})

	apiErr := serve(ctx, logger, api)

	cancel()
	wg.Wait()

	return errors.Join(apiErr, challengeErr)
}

func newServer(handler nethttp.Handler, logger *slog.Logger) *nethttp.Server {
	return &nethttp.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
}

// listening is one server on its listener.
type listening struct {
	name    string
	srv     *nethttp.Server
	ln      net.Listener
	tls     bool
	stopped chan struct{}
	err     error
}

// run serves until the server shuts down or its listener fails, keeps what
// ended it in l.err, and closes l.stopped.
func (l *listening) run() {
	defer close(l.stopped)

	if l.tls {
		l.err = l.srv.ServeTLS(l.ln, "", "")

		return
	}

	l.err = l.srv.Serve(l.ln)
}

// serve runs l until ctx ends or l fails, then shuts it down.
func serve(ctx context.Context, logger *slog.Logger, l *listening) error {
	logger.InfoContext(ctx, "listening", slog.String("server", l.name), slog.String("addr", l.ln.Addr().String()))

	l.stopped = make(chan struct{})

	var wg sync.WaitGroup

	wg.Go(l.run)

	select {
	case <-ctx.Done():
	case <-l.stopped:
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	err := l.srv.Shutdown(shutdownCtx)
	if err != nil {
		err = errors.Join(fmt.Errorf("shut down %s server: %w", l.name, err), l.srv.Close())
	}

	wg.Wait()

	if !errors.Is(l.err, nethttp.ErrServerClosed) {
		err = errors.Join(fmt.Errorf("%s server on %s: %w", l.name, l.ln.Addr(), l.err), err)
	}

	return err
}
