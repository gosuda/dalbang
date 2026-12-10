package port_test

import (
	"errors"
	"maps"
	"math/rand/v2"
	"net/netip"
	"slices"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// The pools of the admission property. The oracle knows each address's
// publicness, each rule's matches and each LAN range's members by hand, not
// through the code under test.
var (
	addrPool = map[string]bool{ // address: reaches a public host
		"93.184.215.14":        true,
		"203.0.113.9":          true,
		"172.32.0.1":           true, // the first address past 172.16.0.0/12
		"2606:4700::6810:1":    true,
		"::ffff:93.184.215.14": true,
		"10.0.0.5":             false,
		"10.1.2.3":             false,
		"10.2.0.9":             false,
		"10.0.2.2":             false, // the guest's host gateway
		"172.20.0.5":           false,
		"192.168.1.10":         false,
		"192.168.2.1":          false,
		"fd00::5":              false,
		"127.0.0.1":            false,
		"169.254.169.254":      false,
		"100.100.100.200":      false,
		"198.18.0.1":           false,
		"64:ff9b::a00:5":       false,
		"2002:a00:5::1":        false,
		"fe80::1":              false,
		"224.0.0.251":          false,
		"0.0.0.0":              false,
	}
	// lanMembers are the LAN ranges the operator may list, with the pool's
	// addresses each holds: 10.0.0.5, 10.2.0.9, 192.168.2.1 and the guest's
	// 10.0.2.2 lie in no range, though they are private.
	lanMembers = map[string][]string{
		"10.1.0.0/16":    {"10.1.2.3"},
		"192.168.1.0/24": {"192.168.1.10"},
		"172.16.0.0/12":  {"172.20.0.5"},
		"fd00::/8":       {"fd00::5"},
	}
	hostPool = []string{"", "example.com", "EXAMPLE.com.", "api.example.com", "deep.api.example.com", "badexample.com", "github.com", "pypi.org"}
	rulePool = []port.NetworkRule{"example.com", "*.example.com", "203.0.113.0/24", "93.184.215.0/24", "2606:4700::/32", "pypi.org"}
)

// ruleMatches is the oracle's own reading of each rule in the pool: the
// host names and addresses, as the pools write them, that each matches.
var ruleMatches = map[port.NetworkRule][]string{
	"example.com":     {"example.com", "EXAMPLE.com."},
	"*.example.com":   {"api.example.com", "deep.api.example.com"},
	"pypi.org":        {"pypi.org"},
	"203.0.113.0/24":  {"203.0.113.9"},
	"93.184.215.0/24": {"93.184.215.14", "::ffff:93.184.215.14"},
	"2606:4700::/32":  {"2606:4700::6810:1"},
}

// oracleAdmits is what the mode says of a connection to host at addr, with
// the operator's LAN ranges lan: a private address is reachable only inside
// one, and the mode then says of it what it says of a public one.
func oracleAdmits(p port.NetworkPolicy, lan []string, host, addr string) bool {
	listed := slices.ContainsFunc(p.Rules, func(rule port.NetworkRule) bool {
		return slices.Contains(ruleMatches[rule], host) || slices.Contains(ruleMatches[rule], addr)
	})

	var admitted bool
	switch p.Mode {
	case port.NetworkAllowAll:
		admitted = true
	case port.NetworkDenyListed:
		admitted = !listed
	case port.NetworkDefaultsAndAllowlist:
		admitted = listed || host == "github.com" || host == "pypi.org"
	case port.NetworkAllowlistOnly:
		admitted = listed
	}

	reachable := addrPool[addr] || slices.ContainsFunc(lan, func(r string) bool { return slices.Contains(lanMembers[r], addr) })

	return admitted && reachable
}

func randomPolicy(r *rand.Rand) port.NetworkPolicy {
	modes := []port.NetworkMode{port.NetworkAllowAll, port.NetworkDenyListed, port.NetworkDefaultsAndAllowlist, port.NetworkAllowlistOnly}
	p := port.NetworkPolicy{Mode: modes[r.IntN(len(modes))]}

	if p.Mode != port.NetworkAllowAll {
		for _, rule := range rulePool {
			if r.IntN(2) == 0 {
				p.Rules = append(p.Rules, rule)
			}
		}
	}

	return p
}

// randomLAN picks the operator's list: each range of the pool, or none.
func randomLAN(r *rand.Rand) []string {
	var lan []string

	for _, rng := range slices.Sorted(maps.Keys(lanMembers)) {
		if r.IntN(2) == 0 {
			lan = append(lan, rng)
		}
	}

	return lan
}

func parseLAN(t *testing.T, lan []string) port.LANAllowlist {
	t.Helper()

	list, err := port.ParseLANAllowlist(lan)
	if err != nil {
		t.Fatalf("ParseLANAllowlist(%q): %v", lan, err)
	}

	return list
}

// TestNetworkPolicy_admitsAsTheModeSays: for random policies and operator
// lists over the pools, Admits agrees with the oracle: nothing but public
// addresses and the listed private ones, then the mode's reading of its
// rules, the defaults included.
func TestNetworkPolicy_admitsAsTheModeSays(t *testing.T) {
	r := rand.New(rand.NewPCG(9, 9))
	addrs := slices.Sorted(maps.Keys(addrPool))

	for range 4000 {
		p := randomPolicy(r)
		lan := randomLAN(r)
		host := hostPool[r.IntN(len(hostPool))]
		addr := addrs[r.IntN(len(addrs))]

		got := p.Admits(port.Destination{Host: host, Addr: netip.MustParseAddr(addr), Port: 443}, parseLAN(t, lan))
		if want := oracleAdmits(p, lan, host, addr); got != want {
			t.Fatalf("%+v with the LAN %q admits host %q at %s = %v, want %v", p, lan, host, addr, got, want)
		}
	}
}

// TestNetworkPolicy_aListedAddressStillNeedsItsTeamsMode: a private address
// in the operator's list is reached only where the team's mode admits it,
// and one outside the list under no mode, whatever the team's rules say.
func TestNetworkPolicy_aListedAddressStillNeedsItsTeamsMode(t *testing.T) {
	lan := parseLAN(t, []string{"192.168.1.0/24"})
	rule := func(rules ...port.NetworkRule) []port.NetworkRule { return rules }

	for _, tc := range []struct {
		name   string
		mode   port.NetworkMode
		rules  []port.NetworkRule
		listed bool // 192.168.1.10, in the list; else 192.168.2.1, outside it
		want   bool
	}{
		{"allow_all reaches a listed address", port.NetworkAllowAll, nil, true, true},
		{"allow_all refuses an unlisted private address", port.NetworkAllowAll, nil, false, false},
		{"deny_listed reaches a listed address its rules do not match", port.NetworkDenyListed, rule("203.0.113.0/24"), true, true},
		{"deny_listed refuses a listed address its rules match", port.NetworkDenyListed, rule("192.168.1.0/24"), true, false},
		{"deny_listed refuses an unlisted private address", port.NetworkDenyListed, nil, false, false},
		{"defaults_and_allowlist refuses a listed address without a rule", port.NetworkDefaultsAndAllowlist, rule("203.0.113.0/24"), true, false},
		{"defaults_and_allowlist reaches a listed address a rule matches", port.NetworkDefaultsAndAllowlist, rule("192.168.1.0/24"), true, true},
		{"allowlist_only refuses a listed address without a rule", port.NetworkAllowlistOnly, rule("203.0.113.0/24"), true, false},
		{"allowlist_only reaches a listed address a rule matches", port.NetworkAllowlistOnly, rule("192.168.1.0/24"), true, true},
		{"allowlist_only refuses an unlisted address a rule matches", port.NetworkAllowlistOnly, rule("192.168.2.0/24"), false, false},
	} {
		addr := netip.MustParseAddr("192.168.2.1")
		if tc.listed {
			addr = netip.MustParseAddr("192.168.1.10")
		}

		p := port.NetworkPolicy{Mode: tc.mode, Rules: tc.rules}
		if got := p.Admits(port.Destination{Addr: addr, Port: 445}, lan); got != tc.want {
			t.Errorf("%s: Admits = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestNetworkPolicy_noListReachesTheHostItself: with every range the
// operator may list, no mode admits the host's loopback, the link-local
// ranges where cloud metadata answers, shared address space, or an address
// of the guest's own network, the gateway among them.
func TestNetworkPolicy_noListReachesTheHostItself(t *testing.T) {
	lan := parseLAN(t, []string{"10.1.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"})

	for _, addr := range []string{
		"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "100.100.100.200", "198.18.0.1", "0.0.0.0", "224.0.0.251",
		"10.0.2.2", "10.0.2.3", "10.0.2.15",
	} {
		for _, mode := range []port.NetworkMode{port.NetworkAllowAll, port.NetworkDenyListed} {
			p := port.NetworkPolicy{Mode: mode}
			if p.Admits(port.Destination{Addr: netip.MustParseAddr(addr), Port: 80}, lan) {
				t.Errorf("%s admits %s with the widest list", mode, addr)
			}
		}
	}
}

// TestNetworkPolicy_readsANameOnlyWhereItCounts: the egress path reads a
// connection's name only where ReadsNames, and checks it only where Names:
// for random policies over the pools, a name that changes the oracle's
// verdict on an address is one that Names, of a policy that ReadsNames.
func TestNetworkPolicy_readsANameOnlyWhereItCounts(t *testing.T) {
	r := rand.New(rand.NewPCG(4, 7))
	addrs := slices.Sorted(maps.Keys(addrPool))

	for range 2000 {
		p := randomPolicy(r)
		host := hostPool[1+r.IntN(len(hostPool)-1)]
		addr := addrs[r.IntN(len(addrs))]

		if oracleAdmits(p, nil, host, addr) != oracleAdmits(p, nil, "", addr) && (!p.ReadsNames() || !p.Names(host)) {
			t.Fatalf("%+v: host %q decides %s, but ReadsNames %v and Names %v", p, host, addr, p.ReadsNames(), p.Names(host))
		}
	}

	if (port.NetworkPolicy{Mode: port.NetworkAllowAll}).ReadsNames() {
		t.Error("allow_all reads names, which it never decides on")
	}

	if (port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"203.0.113.0/24"}}).ReadsNames() {
		t.Error("a deny list of prefixes alone reads names")
	}
}

// TestNetworkPolicy_mayResolve: a guest's query for a name is answered only
// where some connection by that name could be admitted, so a name no rule
// could admit reaches no resolver. allow_all answers every name and
// deny_listed every name no host rule matches; the allow modes answer a name a
// host rule matches, and every name once a prefix rule could admit the
// address a name leads to.
func TestNetworkPolicy_mayResolve(t *testing.T) {
	prefixes := []port.NetworkRule{"203.0.113.0/24"}

	for _, tc := range []struct {
		name string
		p    port.NetworkPolicy
		host string
		want bool
	}{
		{"allow_all answers any name", port.NetworkPolicy{Mode: port.NetworkAllowAll}, "anything.example", true},
		{"deny_listed answers a name no host rule matches", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"denied.example"}}, "other.example", true},
		{"deny_listed refuses the name of a host rule", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"denied.example"}}, "denied.example", false},
		{"deny_listed refuses a name a wildcard matches", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"*.denied.example"}}, "a.denied.example", false},
		{"deny_listed answers the apex a wildcard does not match", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"*.denied.example"}}, "denied.example", true},
		{"deny_listed on prefixes alone answers every name", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: prefixes}, "any.example", true},
		{"allowlist_only answers the name of a host rule", port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"pkg.example.org"}}, "pkg.example.org", true},
		{"allowlist_only refuses another name", port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"pkg.example.org"}}, "other.example", false},
		{"allowlist_only answers the names of a wildcard", port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"*.example.org"}}, "a.example.org", true},
		{"allowlist_only refuses the apex of a wildcard", port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"*.example.org"}}, "example.org", false},
		{"allowlist_only with a prefix answers every name", port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: append([]port.NetworkRule{"pkg.example.org"}, prefixes...)}, "other.example", true},
		{"allowlist_only compares names as the egress path does", port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"Pkg.Example.org"}}, "pkg.EXAMPLE.org.", true},
		{"defaults_and_allowlist answers a default name", port.NetworkPolicy{Mode: port.NetworkDefaultsAndAllowlist}, "pypi.org", true},
		{"defaults_and_allowlist refuses another name", port.NetworkPolicy{Mode: port.NetworkDefaultsAndAllowlist}, "other.example", false},
		{"defaults_and_allowlist answers the name of a team rule", port.NetworkPolicy{Mode: port.NetworkDefaultsAndAllowlist, Rules: []port.NetworkRule{"team.example"}}, "team.example", true},
		{"defaults_and_allowlist with a prefix answers every name", port.NetworkPolicy{Mode: port.NetworkDefaultsAndAllowlist, Rules: prefixes}, "other.example", true},
		{"an unknown mode answers no name", port.NetworkPolicy{Mode: "bogus"}, "any.example", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.p.MayResolve(tc.host); got != tc.want {
				t.Errorf("%+v MayResolve(%q) = %v, want %v", tc.p, tc.host, got, tc.want)
			}
		})
	}
}

// TestNetworkPolicy_validate: what each mode accepts of its rules.
func TestNetworkPolicy_validate(t *testing.T) {
	many := make([]port.NetworkRule, port.MaxNetworkRules+1)
	for i := range many {
		many[i] = port.NetworkRule(netip.AddrFrom4([4]byte{198, 51, byte(i >> 8), byte(i)}).String() + "/32")
	}

	for _, tc := range []struct {
		name  string
		p     port.NetworkPolicy
		valid bool
	}{
		{"allow_all bare", port.NetworkPolicy{Mode: port.NetworkAllowAll}, true},
		{"allow_all with a rule", port.NetworkPolicy{Mode: port.NetworkAllowAll, Rules: []port.NetworkRule{"example.com"}}, false},
		{"allowlist_only empty", port.NetworkPolicy{Mode: port.NetworkAllowlistOnly}, false},
		{"allowlist_only of a name and a prefix", port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"*.example.com", "2001:db8::/32"}}, true},
		{"deny_listed empty", port.NetworkPolicy{Mode: port.NetworkDenyListed}, true},
		{"a prefix not in canonical form", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"203.0.113.9/24"}}, false},
		{"a single label", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"localhost"}}, false},
		{"a wildcard in the middle", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"a.*.example.com"}}, false},
		{"a URL", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"https://example.com"}}, false},
		{"a repeated rule", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"example.com", "example.com"}}, false},
		{"too many rules", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: many}, false},
		{"an unknown mode", port.NetworkPolicy{Mode: "open"}, false},
		{"no mode", port.NetworkPolicy{}, false},
	} {
		err := tc.p.Validate()

		var invalid *port.InvalidError
		if (err == nil) != tc.valid || (err != nil && !errors.As(err, &invalid)) {
			t.Errorf("%s: Validate = %v, want valid %v", tc.name, err, tc.valid)
		}
	}

	if err := port.DefaultTeamPolicy.Validate(); err != nil {
		t.Errorf("the default policy: %v", err)
	}

	for _, rule := range port.DefaultDestinations {
		if err := rule.Validate(); err != nil {
			t.Errorf("default destination %s: %v", rule, err)
		}
	}
}

// TestRetentionPolicy_validate: zero keeps for good; a period is 30 to 365
// days.
func TestRetentionPolicy_validate(t *testing.T) {
	for days, valid := range map[int]bool{0: true, 29: false, 30: true, 365: true, 366: false, -30: false} {
		for _, p := range []port.RetentionPolicy{{MessagesDays: days}, {ComputersDays: days}} {
			if err := p.Validate(); (err == nil) != valid {
				t.Errorf("%+v: Validate = %v, want valid %v", p, err, valid)
			}
		}
	}
}
