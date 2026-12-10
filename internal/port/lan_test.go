package port_test

import (
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestParseLANAllowlist: the operator's list holds prefixes in canonical
// form, each whole inside a private range and clear of the guest's own
// network; every other range, loopback, link-local and cloud metadata
// included, is refused with a reason that names it.
func TestParseLANAllowlist(t *testing.T) {
	for _, tc := range []struct {
		name  string
		texts []string
		want  string // "" accepts; else a part of the refusal
	}{
		{"no ranges", nil, ""},
		{"a home network", []string{"192.168.1.0/24"}, ""},
		{"one host", []string{"192.168.1.10/32"}, ""},
		{"the three IPv4 blocks and IPv6 ULA", []string{"10.1.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7", "fd12:3456::/32"}, ""},
		{"the ranges next to the guest's network", []string{"10.0.1.0/24", "10.0.3.0/24"}, ""},
		{"the last address of the 172 block", []string{"172.31.255.255/32"}, ""},
		{"a bare address", []string{"192.168.1.10"}, "not a CIDR prefix"},
		{"a name", []string{"nas.example.com"}, "not a CIDR prefix"},
		{"nothing", []string{""}, "not a CIDR prefix"},
		{"a length past the address", []string{"10.1.0.0/33"}, "not a CIDR prefix"},
		{"host bits set", []string{"192.168.1.5/24"}, "must be written as 192.168.1.0/24"},
		{"an IPv4 prefix written as IPv6", []string{"::ffff:10.1.0.0/112"}, "write it as IPv4"},
		{"a public range", []string{"8.8.8.0/24"}, "not inside the private ranges"},
		{"every IPv4 address, the guest's network among them", []string{"0.0.0.0/0"}, "overlaps the guest's own network"},
		{"every IPv6 address", []string{"::/0"}, "not inside the private ranges"},
		{"a range that spills past 10.0.0.0/8", []string{"10.0.0.0/7"}, "overlaps the guest's own network"},
		{"a range that spills past 192.168.0.0/16", []string{"192.168.0.0/15"}, "not inside the private ranges"},
		{"a range that holds the 172 block and more", []string{"172.0.0.0/8"}, "not inside the private ranges"},
		{"the first address past the 172 block", []string{"172.32.0.0/16"}, "not inside the private ranges"},
		{"the last address before the 172 block", []string{"172.15.255.0/24"}, "not inside the private ranges"},
		{"loopback", []string{"127.0.0.0/8"}, "not inside the private ranges"},
		{"one loopback address", []string{"127.0.0.1/32"}, "not inside the private ranges"},
		{"IPv6 loopback", []string{"::1/128"}, "not inside the private ranges"},
		{"link-local, where cloud metadata answers", []string{"169.254.0.0/16"}, "not inside the private ranges"},
		{"the metadata address", []string{"169.254.169.254/32"}, "not inside the private ranges"},
		{"IPv6 link-local", []string{"fe80::/10"}, "not inside the private ranges"},
		{"shared address space", []string{"100.64.0.0/10"}, "not inside the private ranges"},
		{"a metadata address in shared space", []string{"100.100.100.200/32"}, "not inside the private ranges"},
		{"the benchmarking range", []string{"198.18.0.0/15"}, "not inside the private ranges"},
		{"multicast", []string{"224.0.0.0/4"}, "not inside the private ranges"},
		{"the guest's own network", []string{"10.0.2.0/24"}, "overlaps the guest's own network 10.0.2.0/24"},
		{"the guest's gateway", []string{"10.0.2.2/32"}, "overlaps the guest's own network"},
		{"a block that holds the guest's network", []string{"10.0.0.0/8"}, "overlaps the guest's own network"},
		{"a narrower block that holds it", []string{"10.0.0.0/16"}, "overlaps the guest's own network"},
		{"a good range, then a bad one", []string{"192.168.1.0/24", "8.8.8.0/24"}, "8.8.8.0/24 is not inside"},
	} {
		list, err := port.ParseLANAllowlist(tc.texts)

		if tc.want == "" {
			if err != nil || list.Empty() != (len(tc.texts) == 0) {
				t.Errorf("%s: ParseLANAllowlist(%q) = empty %v, %v; want it accepted", tc.name, tc.texts, list.Empty(), err)
			}

			continue
		}

		invalid, ok := errors.AsType[*port.InvalidError](err)
		if !ok || invalid.Field != "lan_allowlist" || !strings.Contains(err.Error(), tc.want) || !list.Empty() {
			t.Errorf("%s: ParseLANAllowlist(%q) = %v, empty %v; want an InvalidError of lan_allowlist saying %q and no list", tc.name, tc.texts, err, list.Empty(), tc.want)
		}
	}
}

// TestLANAllowlist_contains: a range holds its own addresses and no
// neighbour's, an IPv4-mapped address counts as its IPv4 one, and the
// empty list holds none.
func TestLANAllowlist_contains(t *testing.T) {
	list, err := port.ParseLANAllowlist([]string{"192.168.1.0/24", "fd00::/8"})
	if err != nil {
		t.Fatal(err)
	}

	for addr, want := range map[string]bool{
		"192.168.1.10":         true,
		"192.168.1.255":        true,
		"::ffff:192.168.1.10":  true,
		"192.168.2.1":          false,
		"192.168.0.255":        false,
		"fd00::5":              true,
		"fe00::5":              false,
		"10.0.0.1":             false,
		"::ffff:192.168.2.1":   false,
		"2001:db8::1":          false,
		"93.184.215.14":        false,
		"::ffff:93.184.215.14": false,
	} {
		if got := list.Contains(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Contains(%s) = %v, want %v", addr, got, want)
		}
	}

	if (port.LANAllowlist{}).Contains(netip.MustParseAddr("192.168.1.10")) {
		t.Error("the empty list holds an address")
	}
}

// TestLANAllowlist_reaches: a computer reaches every public address, an
// address the list holds, and nothing else: no unlisted private address, and
// none of the ranges that reach no public host, listed neighbours or not.
func TestLANAllowlist_reaches(t *testing.T) {
	list, err := port.ParseLANAllowlist([]string{"192.168.1.0/24", "fd00::/8"})
	if err != nil {
		t.Fatal(err)
	}

	for addr, want := range map[string]bool{
		"93.184.215.14":        true,
		"2606:4700::6810:1":    true,
		"::ffff:93.184.215.14": true,
		"192.168.1.10":         true,
		"::ffff:192.168.1.10":  true,
		"fd00::5":              true,
		"192.168.2.1":          false,
		"10.0.0.5":             false,
		"10.0.2.2":             false, // the guest's host gateway
		"127.0.0.1":            false,
		"169.254.169.254":      false,
		"100.100.100.200":      false,
		"198.18.0.1":           false,
		"64:ff9b::a00:5":       false,
		"2002:a00:5::1":        false,
		"fe80::1":              false,
		"224.0.0.251":          false,
		"0.0.0.0":              false,
	} {
		if got := list.Reaches(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Reaches(%s) = %v, want %v", addr, got, want)
		}
	}

	if (port.LANAllowlist{}).Reaches(netip.MustParseAddr("192.168.1.10")) {
		t.Error("the empty list reaches a private address")
	}

	if !(port.LANAllowlist{}).Reaches(netip.MustParseAddr("93.184.215.14")) {
		t.Error("the empty list reaches no public address")
	}
}

// TestLANAllowlist_prefixes: the ranges come back as the list holds them,
// each a copy, so a caller that changes them changes no list.
func TestLANAllowlist_prefixes(t *testing.T) {
	list, err := port.ParseLANAllowlist([]string{"192.168.1.0/24", "fd00::/8"})
	if err != nil {
		t.Fatal(err)
	}

	got := list.Prefixes()
	if len(got) != 2 || got[0] != netip.MustParsePrefix("192.168.1.0/24") || got[1] != netip.MustParsePrefix("fd00::/8") {
		t.Fatalf("Prefixes() = %v, want 192.168.1.0/24 and fd00::/8", got)
	}

	got[0] = netip.MustParsePrefix("10.1.0.0/16")

	if list.Prefixes()[0] != netip.MustParsePrefix("192.168.1.0/24") {
		t.Error("a change to the returned ranges changed the list")
	}

	if empty := (port.LANAllowlist{}).Prefixes(); len(empty) != 0 {
		t.Errorf("the empty list has ranges %v", empty)
	}
}

// TestLANAllowlist_json: a list travels as an array of CIDR strings.
func TestLANAllowlist_json(t *testing.T) {
	list, err := port.ParseLANAllowlist([]string{"192.168.1.0/24", "fd00::/8"})
	if err != nil {
		t.Fatal(err)
	}

	wire, err := json.Marshal(list)
	if err != nil || string(wire) != `["192.168.1.0/24","fd00::/8"]` {
		t.Fatalf("Marshal = %s, %v; want the two CIDR strings", wire, err)
	}

	var back port.LANAllowlist
	if err := json.Unmarshal(wire, &back); err != nil || !back.Contains(netip.MustParseAddr("192.168.1.10")) || back.Contains(netip.MustParseAddr("192.168.2.1")) {
		t.Errorf("Unmarshal(%s) = %v, %v; want the same two ranges", wire, back, err)
	}
}

// TestLANAllowlist_jsonReadsNoRangeAsTheEmptyList: null and an empty array
// are the empty list, which a config without a list writes.
func TestLANAllowlist_jsonReadsNoRangeAsTheEmptyList(t *testing.T) {
	for _, empty := range []string{`null`, `[]`} {
		var l port.LANAllowlist
		if err := json.Unmarshal([]byte(empty), &l); err != nil || !l.Empty() {
			t.Errorf("Unmarshal(%s) = empty %v, %v; want the empty list", empty, l.Empty(), err)
		}
	}
}

// TestLANAllowlist_jsonChecksOnTheWayIn: a list read from JSON passes the
// checks of ParseLANAllowlist, so a worker never runs with a range the
// server would have refused.
func TestLANAllowlist_jsonChecksOnTheWayIn(t *testing.T) {
	for _, bad := range []string{`["8.8.8.0/24"]`, `["10.0.2.0/24"]`, `["192.168.1.5/24"]`, `"192.168.1.0/24"`, `[1]`} {
		var l port.LANAllowlist
		if err := json.Unmarshal([]byte(bad), &l); err == nil || !l.Empty() {
			t.Errorf("Unmarshal(%s) = %v, empty %v; want a refusal and no list", bad, err, l.Empty())
		}
	}
}
