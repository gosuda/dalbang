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
// publicness and each rule's matches by hand, not through the code under
// test.
var (
	addrPool = map[string]bool{ // address: reaches a public host
		"93.184.215.14":        true,
		"203.0.113.9":          true,
		"2606:4700::6810:1":    true,
		"::ffff:93.184.215.14": true,
		"10.0.0.5":             false,
		"192.168.1.10":         false,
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

// oracleAdmits is what the mode says of a connection to host at addr.
func oracleAdmits(p port.NetworkPolicy, host, addr string) bool {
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

	return admitted && addrPool[addr]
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

// TestNetworkPolicy_admitsAsTheModeSays: for random policies over the pools,
// Admits agrees with the oracle: nothing but public addresses, then the
// mode's reading of its rules, the defaults included.
func TestNetworkPolicy_admitsAsTheModeSays(t *testing.T) {
	r := rand.New(rand.NewPCG(9, 9))
	addrs := slices.Sorted(maps.Keys(addrPool))

	for range 2000 {
		p := randomPolicy(r)
		host := hostPool[r.IntN(len(hostPool))]
		addr := addrs[r.IntN(len(addrs))]

		got := p.Admits(port.Destination{Host: host, Addr: netip.MustParseAddr(addr), Port: 443})
		if want := oracleAdmits(p, host, addr); got != want {
			t.Fatalf("%+v admits host %q at %s = %v, want %v", p, host, addr, got, want)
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

		if oracleAdmits(p, host, addr) != oracleAdmits(p, "", addr) && (!p.ReadsNames() || !p.Names(host)) {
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
