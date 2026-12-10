//go:build linux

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
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"z.gfire.dev/gvx/pkg/netbackend"

	"gosuda.org/dalbang/internal/port"
)

// The public addresses the tests' names resolve to, and one they do not.
var (
	exampleAddr = netip.MustParseAddr("93.184.215.14")
	otherAddr   = netip.MustParseAddr("198.51.100.7")
)

// fakeLookup is the host's DNS as the tests see it: example.com and
// pkg.example.org resolve to exampleAddr, and nothing else resolves.
func fakeLookup(_ context.Context, name string) ([]netip.Addr, error) {
	switch name {
	case "example.com", "pkg.example.org":
		return []netip.Addr{exampleAddr}, nil
	default:
		return nil, errors.New("no such host")
	}
}

// pair returns the two ends of a loopback TCP connection: what the guest
// holds, and what gvx hands the interceptor as the guest side.
func pair(t *testing.T) (client, server net.Conn) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	// The listener's backlog completes the handshake before Accept.
	client, err = net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	server, err = ln.Accept()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _, _ = client.Close(), server.Close() })

	return client, server
}

// upstream serves each connection to a loopback port with handle until the
// test ends, and returns the port's address.
func upstream(t *testing.T, handle func(net.Conn)) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	var serving sync.WaitGroup

	t.Cleanup(func() {
		_ = ln.Close()
		serving.Wait()
	})

	serving.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			handle(conn)
			_ = conn.Close()
		}
	})

	return ln.Addr().String()
}

// intercepted runs the interceptor of policy on a guest connection to dst,
// with the host side dialed to up, as gvx does, and returns the guest's end
// and the interceptor's error once it returns.
func intercepted(t *testing.T, policy port.NetworkPolicy, dst netip.AddrPort, up string) (net.Conn, <-chan error) {
	t.Helper()

	return interceptedBy(t, egress{policy: policy, lookup: fakeLookup}, dst, up)
}

// interceptedBy is intercepted for the egress check e.
func interceptedBy(t *testing.T, e egress, dst netip.AddrPort, up string) (net.Conn, <-chan error) {
	t.Helper()

	guest, guestSide := pair(t)

	host, err := net.Dial("tcp", up)
	if err != nil {
		t.Fatal(err)
	}

	errs := make(chan error, 1)

	var running sync.WaitGroup

	t.Cleanup(func() {
		_, _, _ = guest.Close(), guestSide.Close(), host.Close()
		running.Wait()
	})

	running.Go(func() {
		err := e.intercept(t.Context(), dst.String(), guestSide, host)
		_, _ = guestSide.Close(), host.Close()
		errs <- err
	})

	return guest, errs
}

// counting returns an upstream that counts the bytes it receives.
func counting(t *testing.T) (string, *atomic.Int64) {
	t.Helper()

	var received atomic.Int64

	addr := upstream(t, func(conn net.Conn) {
		n, _ := io.Copy(io.Discard, conn)
		received.Add(n)
	})

	return addr, &received
}

func allowlist(rules ...port.NetworkRule) port.NetworkPolicy {
	return port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: rules}
}

// TestIntercept_admitsAnAllowedTLSNameAndRelaysTheHandshake: the
// ClientHello the interceptor read for its name must reach the server
// whole, or no TLS connection through the egress path would ever open.
func TestIntercept_admitsAnAllowedTLSNameAndRelaysTheHandshake(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "hello "+r.Host) }))
	defer srv.Close()

	guest, errs := intercepted(t, allowlist("example.com"), netip.AddrPortFrom(exampleAddr, 443), srv.Listener.Addr().String())

	tlsCfg := srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	tlsCfg.ServerName = "example.com"

	body, err := httpsGet(guest, tlsCfg, "example.com")
	if err != nil {
		t.Fatalf("GET through the interceptor: %v", err)
	}

	if body != "hello example.com" {
		t.Errorf("body = %q, want the server's answer", body)
	}

	_ = guest.Close()

	if err := <-errs; err != nil {
		t.Errorf("intercept = %v, want nil", err)
	}
}

func httpsGet(conn net.Conn, cfg *tls.Config, host string) (string, error) {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	tc := tls.Client(conn, cfg)
	if err := tc.Handshake(); err != nil {
		return "", err
	}

	return httpGet(tc, host)
}

func httpGet(conn net.Conn, host string) (string, error) {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	if _, err := fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", host); err != nil {
		return "", err
	}

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	b, err := io.ReadAll(resp.Body)

	return string(b), err
}

// TestIntercept_admitsAnAllowedHTTPHost: plain HTTP, such as Ubuntu's
// package archive, is named by its Host header, port and all.
func TestIntercept_admitsAnAllowedHTTPHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "plain "+r.Host) }))
	defer srv.Close()

	guest, _ := intercepted(t, allowlist("*.example.org"), netip.AddrPortFrom(exampleAddr, 80), srv.Listener.Addr().String())

	body, err := httpGet(guest, "pkg.example.org:80")
	if err != nil {
		t.Fatalf("GET through the interceptor: %v", err)
	}

	if body != "plain pkg.example.org:80" {
		t.Errorf("body = %q, want the server's answer to the request as sent", body)
	}
}

// TestIntercept_refusesWithoutRelayingAByte: each refusal must happen
// before any of the guest's bytes reach the host, whatever the guest sends:
// a borrowed TLS name, a borrowed Host, a name the policy does not list, a
// non-public address under allow_all, and a name deny_listed blocks.
func TestIntercept_refusesWithoutRelayingAByte(t *testing.T) {
	// The handshake never gets an answer to verify: only the ClientHello
	// matters.
	hello := func(name string) func(net.Conn) {
		return func(c net.Conn) { _ = tls.Client(c, &tls.Config{ServerName: name}).Handshake() }
	}
	plain := func(host string) func(net.Conn) { return func(c net.Conn) { _, _ = httpGet(c, host) } }

	cases := []struct {
		name   string
		policy port.NetworkPolicy
		dst    netip.Addr
		send   func(net.Conn)
	}{
		{"an allowed TLS name on another address", allowlist("example.com"), otherAddr, hello("example.com")},
		{"an allowed Host on another address", allowlist("example.com"), otherAddr, plain("example.com")},
		{"a TLS name that does not resolve", allowlist("example.com"), exampleAddr, hello("unlisted.example.net")},
		{"no name at all", allowlist("example.com"), exampleAddr, func(c net.Conn) { _, _ = c.Write([]byte("SSH-2.0-OpenSSH_9.6\r\n")) }},
		{"a shared-address-space host under allow_all", port.NetworkPolicy{Mode: port.NetworkAllowAll}, netip.MustParseAddr("100.100.100.200"), plain("metadata")},
		{"a 6to4 address carrying a private one", port.NetworkPolicy{Mode: port.NetworkAllowAll}, netip.MustParseAddr("2002:a00:1::1"), plain("example.com")},
		{"a name deny_listed lists", port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"example.com"}}, exampleAddr, hello("example.com")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, received := counting(t)
			guest, errs := intercepted(t, tc.policy, netip.AddrPortFrom(tc.dst, 443), up)

			// A relayed connection would wait on the silent upstream for good.
			_ = guest.SetDeadline(time.Now().Add(3 * time.Second))
			tc.send(guest)
			_ = guest.Close()

			if err := <-errs; !errors.Is(err, ErrEgressRefused) {
				t.Fatalf("intercept = %v, want ErrEgressRefused", err)
			}

			// The host side is closed by now; give its reader the time to
			// count what it got.
			time.Sleep(50 * time.Millisecond)

			if n := received.Load(); n != 0 {
				t.Errorf("the host received %d bytes of a refused connection", n)
			}
		})
	}
}

// TestIntercept_admitsAServerThatSpeaksFirst: a protocol whose server
// sends first gets no name; a mode that admits its address must still
// relay it once the sniff gives up, both ways.
func TestIntercept_admitsAServerThatSpeaksFirst(t *testing.T) {
	up := upstream(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, "220 smtp ready\r\n")
		line, _ := bufio.NewReader(conn).ReadString('\n')
		_, _ = io.WriteString(conn, "echo "+line)
	})

	deny := port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"example.com"}}
	guest, _ := intercepted(t, deny, netip.AddrPortFrom(exampleAddr, 25), up)

	_ = guest.SetDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(guest)

	greeting, err := r.ReadString('\n')
	if err != nil || greeting != "220 smtp ready\r\n" {
		t.Fatalf("greeting = %q, %v", greeting, err)
	}

	if _, err := io.WriteString(guest, "EHLO guest\r\n"); err != nil {
		t.Fatal(err)
	}

	if echo, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(echo, "echo EHLO") {
		t.Errorf("echo = %q, %v", echo, err)
	}
}

// TestIntercept_halfClosesTheHost: a client that sends its request and
// shuts its writing side, as nc -N and many HTTP/1.0 clients do, must still
// read the whole answer.
func TestIntercept_halfClosesTheHost(t *testing.T) {
	up := upstream(t, func(conn net.Conn) {
		req, _ := io.ReadAll(conn)
		_, _ = fmt.Fprintf(conn, "got %d bytes", len(req))
	})

	guest, _ := intercepted(t, port.NetworkPolicy{Mode: port.NetworkAllowAll}, netip.AddrPortFrom(exampleAddr, 80), up)

	req := "GET / HTTP/1.0\r\nHost: example.com\r\n\r\n"
	if _, err := io.WriteString(guest, req); err != nil {
		t.Fatal(err)
	}

	_ = guest.(*net.TCPConn).CloseWrite()
	_ = guest.SetReadDeadline(time.Now().Add(10 * time.Second))

	answer, err := io.ReadAll(guest)
	if want := fmt.Sprintf("got %d bytes", len(req)); err != nil || string(answer) != want {
		t.Errorf("answer = %q, %v, want %q", answer, err, want)
	}
}

// TestIntercept_readsNoNameNoRuleCouldUse: a policy decides on a name only
// through a host rule, so where none applies the interceptor neither waits
// for the guest's first bytes nor asks DNS: a server that speaks first
// answers at once, as without the policy, and a name no host rule matches
// is never looked up.
func TestIntercept_readsNoNameNoRuleCouldUse(t *testing.T) {
	up := upstream(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, "220 smtp ready\r\n")
		_, _ = io.Copy(io.Discard, conn)
	})

	for _, policy := range []port.NetworkPolicy{
		{Mode: port.NetworkAllowAll},
		{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"203.0.113.0/24"}},
	} {
		wantGreetingAtOnce(t, policy, up)
	}

	var lookups atomic.Int32

	e := egress{policy: allowlist("example.com", "93.184.215.0/24"), lookup: func(ctx context.Context, name string) ([]netip.Addr, error) {
		lookups.Add(1)

		return fakeLookup(ctx, name)
	}}
	guest, guestSide := pair(t)

	host, err := net.Dial("tcp", up)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })

	var sending sync.WaitGroup
	defer sending.Wait()

	sending.Go(func() {
		_, _ = io.WriteString(guest, "GET / HTTP/1.1\r\nHost: pkg.example.org\r\n\r\n")
		_ = guest.(*net.TCPConn).CloseWrite()
	})

	if err := e.intercept(t.Context(), netip.AddrPortFrom(exampleAddr, 80).String(), guestSide, host); err != nil {
		t.Errorf("a name no rule matches at an allowed address: %v, want relayed", err)
	}

	if n := lookups.Load(); n != 0 {
		t.Errorf("a name no host rule matches was looked up %d times, want none", n)
	}
}

// wantGreetingAtOnce fails the test unless, under policy, a guest reads the
// greeting of the server at up before any sniff could have ended, and the
// interceptor asked DNS nothing.
func wantGreetingAtOnce(t *testing.T, policy port.NetworkPolicy, up string) {
	t.Helper()

	var lookups atomic.Int32

	guest, guestSide := pair(t)

	host, err := net.Dial("tcp", up)
	if err != nil {
		t.Fatal(err)
	}

	e := egress{policy: policy, lookup: func(ctx context.Context, name string) ([]netip.Addr, error) {
		lookups.Add(1)

		return fakeLookup(ctx, name)
	}}

	var running sync.WaitGroup

	running.Go(func() { _ = e.intercept(t.Context(), netip.AddrPortFrom(exampleAddr, 25).String(), guestSide, host) })

	_ = guest.SetDeadline(time.Now().Add(sniffWait / 4))
	if greeting, err := bufio.NewReader(guest).ReadString('\n'); err != nil || greeting != "220 smtp ready\r\n" {
		t.Errorf("%s: the greeting within %v = %q, %v; want it before any sniff wait", policy.Mode, sniffWait/4, greeting, err)
	}

	_, _, _ = guest.Close(), guestSide.Close(), host.Close()
	running.Wait()

	if n := lookups.Load(); n != 0 {
		t.Errorf("%s: %d lookups, want none", policy.Mode, n)
	}
}

func mustLAN(t *testing.T, ranges ...string) port.LANAllowlist {
	t.Helper()

	lan, err := port.ParseLANAllowlist(ranges)
	if err != nil {
		t.Fatalf("ParseLANAllowlist(%q): %v", ranges, err)
	}

	return lan
}

// TestIntercept_reachesAListedPrivateAddressOnlyWhereTheModeAdmitsIt: the
// operator's list lets a private address through the egress check, and
// then the team's mode decides on it as on a public one; an address the
// list does not hold is refused under every mode, the host's loopback,
// which gvx maps the gateway to, and the metadata address included.
func TestIntercept_reachesAListedPrivateAddressOnlyWhereTheModeAdmitsIt(t *testing.T) {
	lan := mustLAN(t, "192.168.1.0/24")
	allow := func(mode port.NetworkMode, rules ...port.NetworkRule) port.NetworkPolicy {
		return port.NetworkPolicy{Mode: mode, Rules: rules}
	}

	for _, tc := range []struct {
		name    string
		lan     port.LANAllowlist
		policy  port.NetworkPolicy
		dst     string
		relayed bool
	}{
		{"a listed address under allow_all", lan, allow(port.NetworkAllowAll), "192.168.1.10:445", true},
		{"a listed address under allowlist_only with a rule that matches it", lan, allow(port.NetworkAllowlistOnly, "192.168.1.0/24"), "192.168.1.10:445", true},
		{"a listed address under allowlist_only with no rule that matches it", lan, allow(port.NetworkAllowlistOnly, "example.com"), "192.168.1.10:445", false},
		{"a listed address a deny list names", lan, allow(port.NetworkDenyListed, "192.168.1.10/32"), "192.168.1.10:445", false},
		{"a private address outside the list", lan, allow(port.NetworkAllowAll), "192.168.2.1:445", false},
		{"the same address under no list", port.LANAllowlist{}, allow(port.NetworkAllowAll), "192.168.1.10:445", false},
		{"the host's loopback, which the gateway maps to", lan, allow(port.NetworkAllowAll), "127.0.0.1:445", false},
		{"the metadata address", lan, allow(port.NetworkAllowAll), "169.254.169.254:80", false},
		{"the guest's own gateway", lan, allow(port.NetworkAllowAll), "10.0.2.2:445", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const request = "GET / HTTP/1.0\r\n\r\n"

			if tc.relayed {
				// An echo upstream hands the request back only if it was relayed.
				up := upstream(t, func(conn net.Conn) { _, _ = io.Copy(conn, conn) })
				guest, errs := interceptedBy(t, egress{policy: tc.policy, lan: tc.lan, lookup: fakeLookup}, netip.MustParseAddrPort(tc.dst), up)

				_ = guest.SetDeadline(time.Now().Add(3 * time.Second))
				_, _ = io.WriteString(guest, request)

				echo := make([]byte, len(request))
				if _, err := io.ReadFull(guest, echo); err != nil || string(echo) != request {
					t.Errorf("the guest read %q, %v; want its own request echoed by the host", echo, err)
				}

				_ = guest.Close()
				<-errs

				return
			}

			up, received := counting(t)
			guest, errs := interceptedBy(t, egress{policy: tc.policy, lan: tc.lan, lookup: fakeLookup}, netip.MustParseAddrPort(tc.dst), up)

			// A relayed connection would wait on the silent upstream for good.
			_ = guest.SetDeadline(time.Now().Add(3 * time.Second))
			_, _ = io.WriteString(guest, request)

			if err := <-errs; !errors.Is(err, ErrEgressRefused) {
				t.Fatalf("intercept = %v, want ErrEgressRefused", err)
			}

			time.Sleep(50 * time.Millisecond)

			if n := received.Load(); n != 0 {
				t.Errorf("the host received %d bytes of a refused connection", n)
			}
		})
	}
}

// TestSandboxConfig_aLANListLiftsIsolationAndReachesTheEgressCheck: gvx
// can exempt no range from its LAN isolation, so a list turns it off and the
// interceptor, built from the same config, must hold the list, or it would
// refuse every address the isolation no longer does. With no list the
// isolation stays on.
func TestSandboxConfig_aLANListLiftsIsolationAndReachesTheEgressCheck(t *testing.T) {
	up := upstream(t, func(conn net.Conn) { _, _ = io.WriteString(conn, "hello\n") })

	for _, tc := range []struct {
		name     string
		lan      port.LANAllowlist
		isolated bool
		dst      string
		relayed  bool
	}{
		{"no list isolates the LAN, and the check refuses a private address too", port.LANAllowlist{}, true, "192.168.1.10:445", false},
		{"a list lifts the isolation and its address is relayed", mustLAN(t, "192.168.1.0/24"), false, "192.168.1.10:445", true},
		{"a list leaves another private address refused", mustLAN(t, "192.168.1.0/24"), false, "192.168.2.1:445", false},
		{"a list leaves the gateway's loopback refused", mustLAN(t, "192.168.1.0/24"), false, "127.0.0.1:445", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sb := sandboxConfig(Config{Network: port.NetworkPolicy{Mode: port.NetworkAllowAll}, LAN: tc.lan}, nil, nil, io.Discard)
			if sb.IsolateLAN != tc.isolated {
				t.Errorf("IsolateLAN = %v, want %v", sb.IsolateLAN, tc.isolated)
			}

			guest, guestSide := pair(t)

			host, err := net.Dial("tcp", up)
			if err != nil {
				t.Fatal(err)
			}

			errs := make(chan error, 1)

			var running sync.WaitGroup

			running.Go(func() {
				err := sb.StreamInterceptor(t.Context(), tc.dst, guestSide, host)
				_, _ = guestSide.Close(), host.Close()
				errs <- err
			})
			t.Cleanup(running.Wait)

			_ = guest.SetDeadline(time.Now().Add(3 * time.Second))

			if tc.relayed {
				if line, err := bufio.NewReader(guest).ReadString('\n'); err != nil || line != "hello\n" {
					t.Errorf("the guest read %q, %v; want the upstream's greeting", line, err)
				}

				_ = guest.Close()
				<-errs

				return
			}

			if err := <-errs; !errors.Is(err, ErrEgressRefused) {
				t.Errorf("intercept = %v, want ErrEgressRefused", err)
			}

			_ = guest.Close()
		})
	}
}

// TestGuestNetwork_holdsTheAddressesGvxReserves: port.GuestNetwork, which no
// operator list may name any part of, is gvx's own NAT network: the guest,
// the host gateway and the DNS the sandbox answers all lie in it, and it is
// the /24 gvx gives the guest.
func TestGuestNetwork_holdsTheAddressesGvxReserves(t *testing.T) {
	guest := netip.MustParseAddr(netbackend.DefaultGuestIPv4)

	for _, a := range []string{netbackend.DefaultGuestIPv4, netbackend.HostGatewayIPv4, netbackend.HostDNSIPv4} {
		if !port.GuestNetwork.Contains(netip.MustParseAddr(a)) {
			t.Errorf("%s, an address gvx reserves, lies outside port.GuestNetwork %s", a, port.GuestNetwork)
		}
	}

	if want := netip.PrefixFrom(guest, 24).Masked(); port.GuestNetwork != want {
		t.Errorf("port.GuestNetwork = %s, want %s, the /24 of the guest", port.GuestNetwork, want)
	}
}
