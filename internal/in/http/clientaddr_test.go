package http_test

import (
	"errors"
	"math/rand/v2"
	"net/netip"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/in/http"
)

func prefixes(texts ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(texts))
	for i, text := range texts {
		out[i] = netip.MustParsePrefix(text)
	}

	return out
}

// TestClientAddr_decisionTable: what a request's client is, by its
// connection, its X-Forwarded-For lines and the proxies the operator trusts.
func TestClientAddr_decisionTable(t *testing.T) {
	trusted := prefixes("10.0.0.0/8", "fd00::/8")

	for _, tc := range []struct {
		name      string
		remote    string
		forwarded []string
		trusted   []netip.Prefix
		want      string
	}{
		{"no list: the peer, whatever the header says", "203.0.113.5:443", []string{"198.51.100.1"}, nil, "203.0.113.5"},
		{"a peer that is no proxy of the list: the peer", "203.0.113.5:443", []string{"198.51.100.1"}, trusted, "203.0.113.5"},
		{"a trusted peer that sent no header: the peer", "10.0.0.2:443", nil, trusted, "10.0.0.2"},
		{"a trusted peer: the address it appended", "10.0.0.2:443", []string{"198.51.100.1"}, trusted, "198.51.100.1"},
		{"the entries a client wrote to the left change nothing", "10.0.0.2:443", []string{"1.1.1.1, 2.2.2.2, 198.51.100.1"}, trusted, "198.51.100.1"},
		{"through a chain of trusted proxies", "10.0.0.3:1", []string{"198.51.100.1, 10.0.0.2"}, trusted, "198.51.100.1"},
		{"many lines are one chain, in order", "10.0.0.3:1", []string{"9.9.9.9", "198.51.100.1, 10.0.0.2"}, trusted, "198.51.100.1"},
		{"a port is dropped", "10.0.0.2:1", []string{"198.51.100.1:5555"}, trusted, "198.51.100.1"},
		{"IPv6 in brackets, with a port", "10.0.0.2:1", []string{"[2001:db8::7]:5555"}, trusted, "2001:db8::7"},
		{"a mapped address is its IPv4", "10.0.0.2:1", []string{"::ffff:198.51.100.1"}, trusted, "198.51.100.1"},
		{"a zone is dropped", "10.0.0.2:1", []string{"2001:db8::7%eth0"}, trusted, "2001:db8::7"},
		{"a name where an address belongs: the peer", "10.0.0.2:1", []string{"198.51.100.1, unknown"}, trusted, "10.0.0.2"},
		{"an empty entry: the peer", "10.0.0.2:1", []string{"198.51.100.1,"}, trusted, "10.0.0.2"},
		{"a chain of trusted proxies only: the peer", "10.0.0.3:1", []string{"10.0.0.9, 10.0.0.2"}, trusted, "10.0.0.3"},
		{"a mapped trusted peer", "[::ffff:10.0.0.2]:1", []string{"198.51.100.1"}, trusted, "198.51.100.1"},
		{"an IPv6 trusted peer", "[fd00::2]:1", []string{"198.51.100.1"}, trusted, "198.51.100.1"},
		{"a Unix socket's peer is 127.0.0.1, which a list can trust", "@", []string{"198.51.100.1"}, prefixes("127.0.0.1/32"), "198.51.100.1"},
		{"a Unix socket's peer under no list", "", []string{"198.51.100.1"}, nil, "127.0.0.1"},
		{"a Unix socket's peer under a list of others", "@", []string{"198.51.100.1"}, trusted, "127.0.0.1"},
	} {
		if got := http.ClientAddr(tc.remote, tc.forwarded, tc.trusted); got != netip.MustParseAddr(tc.want) {
			t.Errorf("%s: client of %s with %q is %s, want %s", tc.name, tc.remote, tc.forwarded, got, tc.want)
		}
	}
}

// The pools of the property. Trusted proxies and clients are disjoint by
// construction, so each chain's answer is known without reading it.
var (
	proxyPrefixes = []string{"10.0.0.0/8", "192.168.0.0/16", "fd00::/8", "2001:db8:ffff::/48"}
	proxyAddrs    = []string{"10.1.2.3", "10.200.0.9", "192.168.4.5", "fd00::7", "2001:db8:ffff::9"}
	clientAddrs   = []string{"198.51.100.7", "203.0.113.200", "8.8.8.8", "2001:db8:1::7", "2a00:1450::1"}
	junk          = []string{"198.51.100.99", "10.9.9.9", "unknown", "", "999.1.1.1", "[::1", "1.2.3.4:99", "_hidden", "fd00::1", "8.8.4.4"}
)

// TestClientAddr_property: on random chains, built so that the client's
// address is the rightmost one outside the trusted prefixes, whatever
// junk the client wrote to its left, the answer is that address; and from a
// peer outside the prefixes, or under no prefix, it is the peer.
func TestClientAddr_property(t *testing.T) {
	r := rand.New(rand.NewPCG(2, 7))
	trusted := prefixes(proxyPrefixes...)

	pick := func(pool []string) string { return pool[r.IntN(len(pool))] }

	for range 3000 {
		// The client, then the proxies that carried it; the last is the peer.
		client := pick(clientAddrs)
		hops := make([]string, 1+r.IntN(3))
		for i := range hops {
			hops[i] = pick(proxyAddrs)
		}

		chain := make([]string, 0, 12)
		for range r.IntN(5) {
			chain = append(chain, pick(junk))
		}

		chain = append(chain, client)
		chain = append(chain, hops[:len(hops)-1]...)

		// The same chain, as one line or as one line for each entry.
		forwarded := []string{strings.Join(chain, ", ")}
		if r.IntN(2) == 0 {
			forwarded = chain
		}

		peer := netip.MustParseAddr(hops[len(hops)-1])
		remote := netip.AddrPortFrom(peer, uint16(1+r.IntN(60000))).String()

		if got := http.ClientAddr(remote, forwarded, trusted); got != netip.MustParseAddr(client) {
			t.Fatalf("behind %v the client of %s with %q is %s, want %s", hops, remote, forwarded, got, client)
		}

		stranger := netip.AddrPortFrom(netip.MustParseAddr(pick(clientAddrs)), 4000)
		for name, list := range map[string][]netip.Prefix{"under no list": nil, "outside the list": trusted} {
			if got := http.ClientAddr(stranger.String(), forwarded, list); got != stranger.Addr() {
				t.Fatalf("a peer %s with %q is %s, want itself", name, forwarded, got)
			}
		}
	}
}

// TestConfig_Validate_trustedProxies: each proxy is a CIDR prefix in canonical
// form, an IPv4 one written as IPv4, and the field a refusal names is
// trusted_proxies.
func TestConfig_Validate_trustedProxies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		proxies []string
		want    string
	}{
		{"none", nil, ""},
		{"prefixes of both families", []string{"127.0.0.1/32", "10.0.0.0/8", "fd00::/8"}, ""},
		{"a bare address", []string{"10.0.0.1"}, "not a CIDR prefix"},
		{"a name", []string{"proxy.example.com"}, "not a CIDR prefix"},
		{"a prefix with host bits", []string{"10.0.0.1/8"}, "must be written as 10.0.0.0/8"},
		{"an IPv4 prefix written as IPv6", []string{"::ffff:10.0.0.0/104"}, "write it as IPv4"},
	} {
		err := http.Config{TrustedProxies: tc.proxies}.Validate()
		field, isField := errors.AsType[*http.FieldError](err)

		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v, want it accepted", tc.name, err)
		case tc.want != "" && (!isField || field.Field != "trusted_proxies" || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want a refusal of trusted_proxies saying %q", tc.name, err, tc.want)
		}
	}
}
