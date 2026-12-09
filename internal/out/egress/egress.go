// Package egress dials only public addresses, for the adapters that reach a
// host someone other than the operator named: a page the agent fetches, a
// mailbox a routine reads, an MCP server or authorization server an account
// set up. It hides the
// resolver, the address ranges that count as inside, and the check that
// keeps a name with an inside address from being raced to it.
package egress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"time"
)

const dialTimeout = 10 * time.Second

// ErrRefused marks a dial the guard refused, so a caller can report it as a
// bad address rather than an outage.
var ErrRefused = errors.New("refused")

// Resolve returns the addresses of a host name.
type Resolve func(ctx context.Context, host string) ([]netip.Addr, error)

// Dial connects to an address that passed the checks.
type Dial func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)

// Dialer connects to public addresses only. It never uses a proxy: a proxy
// would make the connection, so the address checks would guard the wrong
// one.
type Dialer struct {
	resolve Resolve
	dial    Dial
}

// System returns a Dialer on the host's resolver and network.
func System() Dialer {
	d := &net.Dialer{Timeout: dialTimeout}

	return New(
		func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", addr.String())
		},
	)
}

// New returns a Dialer that resolves names with resolve and connects with
// dial, which it calls only with an address that passed the checks.
func New(resolve Resolve, dial Dial) Dialer {
	return Dialer{resolve: resolve, dial: dial}
}

// DialContext resolves address and connects to it only when every address
// the name resolves to is public, so a name that also points inside cannot
// be raced to the inside address. Its signature is that of
// http.Transport.DialContext, so redirects dial through here too.
func (d Dialer) DialContext(ctx context.Context, _, address string) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRefused, err)
	}

	portNum, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("%w: port %q: %w", ErrRefused, portText, err)
	}

	addrs, err := d.addrsOf(ctx, host)
	if err != nil {
		return nil, err
	}

	for _, a := range addrs {
		if !Public(a) {
			return nil, fmt.Errorf("%w: %s resolves to %s, which is not a public address", ErrRefused, host, a)
		}
	}

	var errs []error
	for _, a := range addrs {
		conn, err := d.dial(ctx, netip.AddrPortFrom(a.Unmap(), uint16(portNum)))
		if err == nil {
			return conn, nil
		}

		errs = append(errs, err)
	}

	return nil, errors.Join(errs...)
}

func (d Dialer) addrsOf(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}

	addrs, err := d.resolve(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}

	if len(addrs) == 0 {
		return nil, fmt.Errorf("resolve %s: no addresses", host)
	}

	return addrs, nil
}

// notPublic lists the ranges IsGlobalUnicast and IsPrivate leave in that
// still reach no public host.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),      // this network
	netip.MustParsePrefix("100.64.0.0/10"),  // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),   // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),  // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),    // reserved, broadcast included
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64, which reaches any IPv4 address
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
	netip.MustParsePrefix("2002::/16"),      // 6to4, which embeds any IPv4 address
	netip.MustParsePrefix("100::/64"),       // discard
	netip.MustParsePrefix("2001:db8::/32"),  // documentation
	netip.MustParsePrefix("fec0::/10"),      // deprecated site-local
}

// Public reports whether a is a public unicast address: not loopback,
// private, link-local, carrier-grade NAT, multicast, unspecified or
// reserved, read through an IPv4-mapped IPv6 form.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}

	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}

	return true
}
