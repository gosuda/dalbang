package http

import (
	nethttp "net/http"
	"net/netip"
	"slices"
	"strings"
)

// loopback is the address a connection over a Unix socket counts as coming
// from: its peer is a process on this host, a reverse proxy.
var loopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// clientAddr is the address r came from: its connection's peer, or, when the
// peer is a trusted proxy, the address that proxy was told of.
func (h *handler) clientAddr(r *nethttp.Request) netip.Addr {
	return clientAddr(r.RemoteAddr, r.Header.Values("X-Forwarded-For"), h.trusted)
}

// clientAddr reads where a request came from, given the address of its
// connection and the lines of its X-Forwarded-For header, which proxies
// append to: each adds the address it received the request from. Only
// what a trusted proxy appended is believed, so the answer is the nearest
// address, from the right, that is not a trusted proxy's own, and a client's
// own entries to its left change nothing. The answer is the peer itself
// when the peer is no trusted proxy, when a hop is no address, and when every
// hop is a trusted proxy's.
func clientAddr(remote string, forwarded []string, trusted []netip.Prefix) netip.Addr {
	peer := peerAddr(remote)
	if !isTrusted(trusted, peer) {
		return peer
	}

	var hops []string

	for _, line := range forwarded {
		for hop := range strings.SplitSeq(line, ",") {
			hops = append(hops, strings.TrimSpace(hop))
		}
	}

	for _, hop := range slices.Backward(hops) {
		addr, ok := parseHop(hop)
		if !ok {
			return peer
		}

		if !isTrusted(trusted, addr) {
			return addr
		}
	}

	return peer
}

// peerAddr is the address of the connection that sent a request: the IP of
// a TCP peer, and loopback for the peer of a Unix socket.
func peerAddr(remote string) netip.Addr {
	if ap, err := netip.ParseAddrPort(remote); err == nil {
		return ap.Addr().Unmap().WithZone("")
	}

	return loopback
}

// parseHop reads one entry of X-Forwarded-For: an address, with or without a
// port.
func parseHop(s string) (netip.Addr, bool) {
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap().WithZone(""), true
	}

	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}

	return netip.Addr{}, false
}

func isTrusted(trusted []netip.Prefix, a netip.Addr) bool {
	return slices.ContainsFunc(trusted, func(p netip.Prefix) bool { return p.Contains(a) })
}
