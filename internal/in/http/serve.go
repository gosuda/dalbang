package http

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	nethttp "net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"syscall"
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

// Config says where Listen binds and how Serve gets TLS.
type Config struct {
	// Mode is ModeLoopback when empty.
	Mode Mode
	// Addr is the address of the API. In loopback and proxy mode it is a
	// host:port whose host resolves to loopback addresses only, and in proxy
	// mode it may instead be the absolute path of a Unix socket; it
	// defaults to 127.0.0.1:8080. A socket file that a crashed server left
	// behind is replaced. The socket takes its permissions from the process
	// umask, and connecting needs write permission, so a reverse proxy that
	// runs as another user in the server's group needs a umask that leaves
	// the group write access, such as UMask=0007 in a systemd unit. In acme mode it is the HTTPS address,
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
	// PublicOrigin is where browsers reach the API, as scheme://host[:port]:
	// the live view refuses pages of every other origin. Empty, it is http://
	// and Addr in loopback mode, since plain HTTP on loopback is reached at
	// the address it listens on, and in the other modes no page may open the
	// live view.
	PublicOrigin string
	// TrustedProxies are the reverse proxies whose X-Forwarded-For the API
	// believes, as CIDR prefixes in canonical form, such as 127.0.0.1/32. A
	// request whose connection comes from none of them counts as coming from
	// that connection, whatever header it sends; one over a Unix socket
	// counts as coming from 127.0.0.1. Empty, no header is believed.
	TrustedProxies []string
}

// ErrNotLoopback means a plain HTTP address would accept connections from
// other hosts.
var ErrNotLoopback = errors.New("plain HTTP listens on loopback addresses only")

// FieldError is a Config field that Listen refuses or cannot bind. Field is
// the field's name in snake case, as a config file spells it: mode, addr,
// acme_hosts, acme_cache_dir, acme_http_addr, public_origin or
// trusted_proxies.
type FieldError struct {
	Field string
	Err   error
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Err.Error() }

func (e *FieldError) Unwrap() error { return e.Err }

const (
	defaultPlainAddr  = "127.0.0.1:8080"
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	shutdownTimeout   = 10 * time.Second
)

// Validate checks c as far as it can without the network: the mode, that a
// plain HTTP address names a host, that a literal IP there is a loopback
// address, that acme mode has its hosts and cache, and the public origin.
// Only Listen resolves a host name, so only Listen checks where a name
// points.
func (c Config) Validate() error {
	var err error

	switch c.Mode {
	case ModeLoopback, "", ModeProxy:
		err = c.validatePlain()
	case ModeACME:
		err = c.validateACME()
	default:
		return &FieldError{Field: "mode", Err: fmt.Errorf("%q is not %s, %s or %s", c.Mode, ModeLoopback, ModeProxy, ModeACME)}
	}

	if err != nil {
		return err
	}

	if _, err = c.Origin(); err != nil {
		return err
	}

	_, err = c.proxies()

	return err
}

// proxies parses TrustedProxies. Each is a prefix in canonical form, the way
// a network rule is, and an IPv4 one is written as IPv4, since the API
// compares the IPv4 address of a mapped one.
func (c Config) proxies() ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, len(c.TrustedProxies))

	for i, s := range c.TrustedProxies {
		p, err := netip.ParsePrefix(s)

		switch {
		case err != nil:
			return nil, &FieldError{Field: "trusted_proxies", Err: fmt.Errorf("%q is not a CIDR prefix such as 127.0.0.1/32 or 10.0.0.0/8", s)}
		case p.Masked() != p:
			return nil, &FieldError{Field: "trusted_proxies", Err: fmt.Errorf("%q must be written as %s", s, p.Masked())}
		case p.Addr().Is4In6():
			return nil, &FieldError{Field: "trusted_proxies", Err: fmt.Errorf("%q is an IPv4 prefix written as IPv6; write it as IPv4", s)}
		}

		prefixes[i] = p
	}

	return prefixes, nil
}

// Origin is where browsers reach the API: the origin whose pages the live
// view admits, as a browser writes it in an Origin header, and the origin
// an OAuth sign-in returns to. It is empty when browsers reach no page.
func (c Config) Origin() (string, error) {
	public := c.PublicOrigin

	switch {
	case public == "" && (c.Mode == ModeLoopback || c.Mode == ""):
		public = "http://" + c.apiAddr()
	case public == "":
		return "", nil
	}

	origin, err := parsePublicOrigin(public)
	if err != nil {
		return "", &FieldError{Field: "public_origin", Err: err}
	}

	return origin, nil
}

func (c Config) validatePlain() error {
	addr := c.apiAddr()
	if c.Mode == ModeProxy && isSocketPath(addr) {
		return nil
	}

	host, _, err := splitPlainAddr(addr)
	if err != nil {
		return err
	}

	if ip, err := netip.ParseAddr(host); err == nil {
		return requireLoopback(addr, ip)
	}

	return nil
}

func (c Config) validateACME() error {
	switch {
	case len(c.ACMEHosts) == 0:
		return &FieldError{Field: "acme_hosts", Err: errors.New("acme mode needs at least one host name to get certificates for")}
	case c.ACMECacheDir == "":
		return &FieldError{Field: "acme_cache_dir", Err: errors.New("acme mode needs a directory for its account key and certificates")}
	default:
		return nil
	}
}

func (c Config) apiAddr() string {
	if c.Mode == ModeACME {
		return cmp.Or(c.Addr, ":443")
	}

	return cmp.Or(c.Addr, defaultPlainAddr)
}

func isSocketPath(addr string) bool { return strings.HasPrefix(addr, "/") }

// splitPlainAddr splits a plain HTTP address, which must name its host: an
// empty host would bind every interface.
func splitPlainAddr(addr string) (host, port string, err error) {
	host, port, err = net.SplitHostPort(addr)

	switch {
	case err != nil:
		return "", "", &FieldError{Field: "addr", Err: err}
	case host == "":
		return "", "", &FieldError{Field: "addr", Err: fmt.Errorf("%q names no host, so it would listen on every interface: %w", addr, ErrNotLoopback)}
	default:
		return host, port, nil
	}
}

// requireLoopback fails unless every address that addr resolves to is a
// loopback address. It prints an IPv4 address in its plain form, the way an
// operator writes it.
func requireLoopback(addr string, ips ...netip.Addr) error {
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return &FieldError{Field: "addr", Err: fmt.Errorf("%q resolves to %s: %w", addr, ip.Unmap(), ErrNotLoopback)}
		}
	}

	return nil
}

// Listeners are the bound sockets of a Config. Serve serves and closes them;
// Close releases them when Serve will not run.
type Listeners struct {
	cfg        Config
	api        net.Listener
	challenges net.Listener // acme mode only
}

// lookupNetIP resolves a host name the way net.Resolver.LookupNetIP does.
type lookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)

// Listen validates cfg and binds its listeners, so a caller learns of a bad
// or taken address before it serves anything. A plain HTTP address binds
// only when every address its host resolves to is a loopback address, and
// Listen binds the address it checked, so the name has no second chance to
// resolve elsewhere.
func Listen(ctx context.Context, cfg Config) (*Listeners, error) {
	return listen(ctx, cfg, net.DefaultResolver.LookupNetIP)
}

func listen(ctx context.Context, cfg Config, lookup lookupNetIP) (*Listeners, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	ls := &Listeners{cfg: cfg}

	var err error

	switch {
	case cfg.Mode == ModeACME:
		if ls.api, err = bind(ctx, "tcp", cfg.apiAddr(), "addr"); err != nil {
			return nil, err
		}

		if ls.challenges, err = bind(ctx, "tcp", cmp.Or(cfg.ACMEHTTPAddr, ":80"), "acme_http_addr"); err != nil {
			return nil, errors.Join(err, ls.api.Close())
		}
	case cfg.Mode == ModeProxy && isSocketPath(cfg.apiAddr()):
		ls.api, err = bindUnix(ctx, cfg.apiAddr())
	default:
		ls.api, err = listenLoopback(ctx, cfg.apiAddr(), lookup)
	}

	if err != nil {
		return nil, err
	}

	return ls, nil
}

// listenLoopback resolves the host of addr, requires every address it
// resolves to be a loopback address, and binds the first.
func listenLoopback(ctx context.Context, addr string, lookup lookupNetIP) (net.Listener, error) {
	host, port, err := splitPlainAddr(addr)
	if err != nil {
		return nil, err
	}

	ips, err := lookup(ctx, "ip", host)
	if err == nil && len(ips) == 0 {
		err = errors.New("no address")
	}

	if err != nil {
		return nil, &FieldError{Field: "addr", Err: fmt.Errorf("resolve %q: %w", host, err)}
	}

	if err := requireLoopback(addr, ips...); err != nil {
		return nil, err
	}

	return bind(ctx, "tcp", net.JoinHostPort(ips[0].Unmap().String(), port), "addr")
}

// bindUnix binds the Unix socket at path once no stale socket holds it.
func bindUnix(ctx context.Context, path string) (net.Listener, error) {
	if err := removeStaleSocket(ctx, path); err != nil {
		return nil, &FieldError{Field: "addr", Err: err}
	}

	return bind(ctx, "unix", path, "addr")
}

// removeStaleSocket removes the socket at path when nothing listens on it:
// a server that dies before it closes its listener leaves the file, which
// would fail every later bind. A socket that answers, or a file that is no
// socket, stays where it is.
func removeStaleSocket(ctx context.Context, path string) error {
	info, err := os.Lstat(path)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case info.Mode().Type() != fs.ModeSocket:
		return fmt.Errorf("%s exists and is not a socket, so it is not replaced", path)
	}

	var d net.Dialer

	conn, err := d.DialContext(ctx, "unix", path)

	switch {
	case err == nil:
		// A server listens there; the bind reports the address in use.
		return conn.Close()
	case errors.Is(err, syscall.ECONNREFUSED):
		return os.Remove(path)
	default:
		return nil
	}
}

// bind listens on addr and blames field when it cannot.
func bind(ctx context.Context, network, addr, field string) (net.Listener, error) {
	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, network, addr)
	if err != nil {
		return nil, &FieldError{Field: field, Err: err}
	}

	return ln, nil
}

// Close closes ls, for a caller that will not Serve it.
func (ls *Listeners) Close() error {
	err := ls.api.Close()
	if ls.challenges != nil {
		err = errors.Join(err, ls.challenges.Close())
	}

	return err
}

// Serve serves handler on ls until ctx ends, then shuts down gracefully: it
// stops accepting and waits up to 10 s for the requests in flight. It closes
// ls, and returns nil after a shutdown that ctx started and an error when a
// listener fails.
func Serve(ctx context.Context, ls *Listeners, handler nethttp.Handler, logger *slog.Logger) error {
	if ls.cfg.Mode == ModeACME {
		return serveACME(ctx, ls, handler, logger)
	}

	if ls.cfg.Mode == ModeProxy {
		logger.InfoContext(ctx, "serving plain HTTP; TLS is the reverse proxy's job")
	}

	return serve(ctx, logger, &listening{name: "api", srv: newServer(handler, logger), ln: ls.api})
}

// serveACME serves handler over HTTPS with certificates for the configured
// hosts only, and answers HTTP-01 challenges on the second listener, which
// redirects every other request to HTTPS. When either server stops, both
// do.
func serveACME(ctx context.Context, ls *Listeners, handler nethttp.Handler, logger *slog.Logger) error {
	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(ls.cfg.ACMEHosts...),
		Cache:      autocert.DirCache(ls.cfg.ACMECacheDir),
	}

	api := &listening{name: "api", srv: newServer(handler, logger), ln: ls.api, tls: true}
	api.srv.TLSConfig = m.TLSConfig()
	api.srv.TLSConfig.MinVersion = tls.VersionTLS12
	challenges := &listening{name: "acme-http", srv: newServer(m.HTTPHandler(nil), logger), ln: ls.challenges}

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
