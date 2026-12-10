package port

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
)

// LANAllowlist is the private ranges the operator lets every computer
// reach, such as the network of a NAS or an intranet. It belongs to the
// deployment, not to a team: a team's rules never put a private address in
// reach, and NetworkPolicy.Admits lets one pass only when Reaches says so and
// the team's mode admits it too. The zero value is the empty list, which
// reaches nothing. Every value is valid, since ParseLANAllowlist is the one
// way to make a non-empty one, JSON included.
type LANAllowlist struct {
	prefixes []netip.Prefix
}

// privateRanges are the ranges a LANAllowlist may name, whole or in part:
// RFC 1918 and the unique local addresses of IPv6. Loopback, link-local
// (cloud metadata services answer there), shared address space and every
// public range are outside them.
var privateRanges = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("fc00::/7"),
}

// GuestNetwork is the NAT network of a guest: the guest at 10.0.2.15, the
// sandbox's DNS at 10.0.2.3 and the host gateway at 10.0.2.2, which the
// sandbox turns into the host's own loopback. No list names any part of it.
var GuestNetwork = netip.MustParsePrefix("10.0.2.0/24")

// ParseLANAllowlist reads texts as CIDR prefixes in canonical form, each
// inside the private ranges and clear of GuestNetwork, and refuses with an
// InvalidError the first that is not.
func ParseLANAllowlist(texts []string) (LANAllowlist, error) {
	prefixes := make([]netip.Prefix, len(texts))

	for i, text := range texts {
		p, err := netip.ParsePrefix(text)
		if err != nil {
			return LANAllowlist{}, &InvalidError{Field: "lan_allowlist", Reason: fmt.Sprintf("%q is not a CIDR prefix such as 192.168.1.0/24", text)}
		}

		if reason := lanProblem(p); reason != "" {
			return LANAllowlist{}, &InvalidError{Field: "lan_allowlist", Reason: text + " " + reason}
		}

		prefixes[i] = p
	}

	return LANAllowlist{prefixes: prefixes}, nil
}

// lanProblem says why p may not be in a list, or returns "" when it may.
func lanProblem(p netip.Prefix) string {
	switch {
	case p.Masked() != p:
		return "must be written as " + p.Masked().String()
	case p.Addr().Is4In6():
		return "is an IPv4 prefix written as IPv6; write it as IPv4"
	case p.Overlaps(GuestNetwork):
		return "overlaps the guest's own network " + GuestNetwork.String() + "; list the ranges of the LAN beside it"
	case !slices.ContainsFunc(privateRanges, func(r netip.Prefix) bool { return r.Bits() <= p.Bits() && r.Contains(p.Addr()) }):
		return "is not inside the private ranges 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 and fc00::/7"
	default:
		return ""
	}
}

// Empty reports whether l names no range.
func (l LANAllowlist) Empty() bool { return len(l.prefixes) == 0 }

// Contains reports whether a, an IPv4-mapped address as its IPv4 one, lies
// in a range of l.
func (l LANAllowlist) Contains(a netip.Addr) bool {
	a = a.Unmap()

	return slices.ContainsFunc(l.prefixes, func(p netip.Prefix) bool { return p.Contains(a) })
}

// Reaches reports whether a computer may reach a at all: a is a public
// address, or l holds it. Every other address, private, link-local, shared,
// benchmarking or translated, is out of reach whatever a team's mode says.
func (l LANAllowlist) Reaches(a netip.Addr) bool { return PublicAddr(a) || l.Contains(a) }

// Prefixes returns the ranges of l, as a list of their own, for gvx's LAN
// isolation to leave reachable.
func (l LANAllowlist) Prefixes() []netip.Prefix { return slices.Clone(l.prefixes) }

// MarshalJSON writes the ranges as an array of CIDR strings.
func (l LANAllowlist) MarshalJSON() ([]byte, error) { return json.Marshal(l.prefixes) }

// UnmarshalJSON reads an array of CIDR strings, as ParseLANAllowlist does.
func (l *LANAllowlist) UnmarshalJSON(b []byte) error {
	var texts []string
	if err := json.Unmarshal(b, &texts); err != nil {
		return err
	}

	parsed, err := ParseLANAllowlist(texts)
	if err != nil {
		return err
	}

	*l = parsed

	return nil
}
