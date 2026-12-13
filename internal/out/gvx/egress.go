//go:build linux || darwin

package gvx

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"z.gfire.dev/gvx/pkg/netbackend"

	"gosuda.org/dalbang/internal/port"
)

// Under a policy with a host rule, the first bytes a guest connection sends
// are read for its name: a TLS ClientHello or HTTP request headers fit in
// sniffBytes, and a client that speaks first sends them within sniffWait of
// connecting. A connection to a server that speaks first gets no name.
const (
	sniffBytes = 64 << 10
	sniffWait  = 2 * time.Second
)

// ErrEgressRefused marks a guest connection the network policy refused.
var ErrEgressRefused = errors.New("gvx: the network policy refuses the destination")

// egress checks each new guest TCP connection against the computer's
// network policy and the operator's LAN list, whose Admits is the one egress
// decision; egress only builds the port.Destination it asks about.
// HostLookup resolves a host name as the host would.
type HostLookup func(ctx context.Context, name string) ([]netip.Addr, error)

// HostDNS is the host's flat DNS server list and the lookup path the worker
// uses for A and AAAA names. On macOS the lookup can be the operating system
// resolver even when the flat list cannot carry its scoped configuration.
type HostDNS struct {
	Servers []netip.AddrPort
	Lookup  HostLookup
}

type egress struct {
	policy port.NetworkPolicy
	lan    port.LANAllowlist
	// lookup returns the addresses the host's resolvers give for a name.
	lookup HostLookup
}

// reaches is the gvx TCP egress filter: it admits a connection to dst, the
// address gvx would dial, only if the computer may reach that address at all
// (LANAllowlist.Reaches). gvx's LAN isolation has refused the private,
// link-local and multicast addresses by then, so what this refuses is the
// rest that reach no public host: shared address space, benchmarking,
// NAT64 and 6to4. The mode decides on what it admits, in intercept.
func (e egress) reaches(dst netip.AddrPort) bool { return e.lan.Reaches(dst.Addr()) }

// intercept is the gvx stream interceptor. gvx has dialed dstAddr already
// when it calls it (relayTCP in gvx's pkg/netbackend/nat_forwarder.go), so
// a refused connection has had its TCP handshake with the host, but none of
// the guest's bytes reach it: they are read here, and relayed only once
// Admits allows them. An address that cfg.LAN does not reach never gets
// here: gvx's isolation and reaches refuse it before the dial.
func (e egress) intercept(ctx context.Context, dstAddr string, guest, host net.Conn) error {
	target, err := netip.ParseAddrPort(dstAddr)
	if err != nil {
		return fmt.Errorf("gvx: egress to %q: %w", dstAddr, err)
	}

	dst := port.Destination{Addr: target.Addr().Unmap(), Port: target.Port()}

	var first []byte

	if e.policy.ReadsNames() {
		var name string

		first, name = sniffName(ctx, guest, time.Now().Add(sniffWait))
		if name != "" && e.policy.Names(name) && e.resolvesTo(ctx, name, dst.Addr) {
			dst.Host = name
		}
	}

	if !e.policy.Admits(dst, e.lan) {
		return fmt.Errorf("%w: %s (name %q)", ErrEgressRefused, target, dst.Host)
	}

	if _, err := host.Write(first); err != nil {
		return fmt.Errorf("gvx: egress to %s: %w", target, err)
	}

	relay(ctx, guest, host)

	return nil
}

// resolvesTo reports whether the host's own lookup of name gives addr, so
// a guest cannot borrow a name for an address the name does not lead to.
func (e egress) resolvesTo(ctx context.Context, name string, addr netip.Addr) bool {
	addrs, err := e.lookup(ctx, name)
	if err != nil {
		return false
	}

	return slices.ContainsFunc(addrs, func(a netip.Addr) bool { return a.Unmap() == addr })
}

// lookupHost answers a guest's DNS query for name, which gvx hands to the
// check (gfire-sigs/gvx#486) instead of asking its upstream servers. A name
// the policy could admit no connection by is refused before any resolver sees
// it, so it carries nothing out in its labels; any other name gets the host's
// addresses, or NXDOMAIN when the host says it does not exist. A failed
// lookup is a refusal too: gvx falls back to its upstream servers on any
// other error.
func (e egress) lookupHost(ctx context.Context, name string) ([]netip.Addr, error) {
	if !e.policy.MayResolve(name) {
		return nil, netbackend.ErrDNSRefused
	}

	addrs, err := e.lookup(ctx, name)

	var notFound *net.DNSError

	switch {
	case errors.As(err, &notFound) && notFound.IsNotFound:
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("%w: %w", netbackend.ErrDNSRefused, err)
	default:
		return addrs, nil
	}
}

// sniffName reads the start of what the guest sends, until deadline, and
// returns the bytes it read, which the relay must send first, and the name
// they ask for: the TLS server name of a ClientHello, or the Host of an HTTP
// request, without its port. The name is empty when the bytes are neither.
func sniffName(ctx context.Context, conn net.Conn, deadline time.Time) ([]byte, string) {
	_ = conn.SetReadDeadline(deadline)
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()

	rec := &recording{r: conn}
	br := bufio.NewReader(rec)

	head, err := br.Peek(1)
	if err != nil {
		return rec.read, ""
	}

	var name string
	if head[0] == tlsHandshakeRecord {
		name = tlsServerName(ctx, conn, br)
	} else {
		name = httpHost(br)
	}

	return rec.read, name
}

// tlsHandshakeRecord is the content type of a TLS handshake record, the
// first byte of every ClientHello.
const tlsHandshakeRecord = 0x16

var errNameRead = errors.New("the ClientHello is read")

// tlsServerName parses a ClientHello with crypto/tls, which reads it however
// many records and segments it spans, and stops the handshake there.
func tlsServerName(ctx context.Context, conn net.Conn, br *bufio.Reader) string {
	var name string

	cfg := &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		name = hello.ServerName

		return nil, errNameRead
	}}

	_ = tls.Server(readOnlyConn{Conn: conn, r: br}, cfg).HandshakeContext(ctx)

	return name
}

func httpHost(br *bufio.Reader) string {
	req, err := http.ReadRequest(br)
	if err != nil {
		return ""
	}

	if host, _, err := net.SplitHostPort(req.Host); err == nil {
		return host
	}

	return req.Host
}

// recording keeps every byte read from r, up to sniffBytes.
type recording struct {
	r    io.Reader
	read []byte
}

var errSniffFull = errors.New("the guest sent more than a name needs")

func (rec *recording) Read(p []byte) (int, error) {
	room := sniffBytes - len(rec.read)
	if room <= 0 {
		return 0, errSniffFull
	}

	n, err := rec.r.Read(p[:min(len(p), room)])
	rec.read = append(rec.read, p[:n]...)

	return n, err
}

// readOnlyConn reads from r and writes nothing, so the parse of a
// ClientHello answers the guest nothing.
type readOnlyConn struct {
	net.Conn
	r io.Reader
}

var errReadOnly = errors.New("the name sniffer writes nothing")

func (c readOnlyConn) Read(p []byte) (int, error) { return c.r.Read(p) }
func (readOnlyConn) Write([]byte) (int, error)    { return 0, errReadOnly }
func (readOnlyConn) Close() error                 { return nil }

// relay copies both ways between guest and host until both directions end
// or ctx does. A direction that ends cleanly half-closes its destination, so
// a client that sends its request and closes its side still reads the
// answer; one that fails ends both, as gvx's own relay does.
func relay(ctx context.Context, guest, host net.Conn) {
	closeBoth := func() {
		_ = guest.Close()
		_ = host.Close()
	}

	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()

	var pumps sync.WaitGroup

	pump := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)

		if cw, ok := dst.(interface{ CloseWrite() error }); ok && err == nil && cw.CloseWrite() == nil {
			return
		}

		closeBoth()
	}

	pumps.Go(func() { pump(host, guest) })
	pumps.Go(func() { pump(guest, host) })
	pumps.Wait()
}
