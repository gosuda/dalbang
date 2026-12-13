//go:build linux || darwin

package gvx_test

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/port"
)

// The public hosts the egress tests reach: allowedHost is the one a rule
// names, blockedHost one no rule names.
const (
	allowedHost = "example.com"
	blockedHost = "www.iana.org"
)

// curlProbe fetches $1 with the rest of the arguments, failing in 10 s, and
// prints the HTTP status, so a refused connection prints 000 and exits
// non-zero.
const curlProbe = `url=$1; shift; exec curl -sS -o /dev/null -m 10 -w '%{http_code}' "$@" "$url"`

// TestEgress_everyModeKeepsTheGuestInside: under each network mode the
// guest reaches no non-public address and sends no UDP past gvx's resolver,
// on real gvx; each mode then lets through, or stops, the public hosts its
// rules say, and gvx's resolver refuses the names of the hosts it stops.
// allowlist_only also refuses an allowed name sent to another host's address,
// in TLS and in HTTP.
func TestEgress_everyModeKeepsTheGuestInside(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the egress checks against a real guest")
	}

	blockedAddr := hostAddr(t, blockedHost)

	modes := []struct {
		policy  port.NetworkPolicy
		allowed []string
		refused []string
	}{
		{port.NetworkPolicy{Mode: port.NetworkAllowAll}, []string{allowedHost, blockedHost}, nil},
		{port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{allowedHost}}, []string{blockedHost}, []string{allowedHost}},
		{port.NetworkPolicy{Mode: port.NetworkDefaultsAndAllowlist, Rules: []port.NetworkRule{allowedHost}}, []string{allowedHost, "pypi.org"}, []string{blockedHost}},
		{port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{allowedHost}}, []string{allowedHost}, []string{blockedHost}},
	}

	h := e2eHost(t)

	for _, m := range modes {
		t.Run(string(m.policy.Mode), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
			defer cancel()

			comp := bootUnder(ctx, t, h, m.policy)

			noNonPublicAddress(ctx, t, comp)
			guestDNS{comp, m.allowed[0], "under " + string(m.policy.Mode)}.staysInside(ctx, t)

			for _, host := range m.allowed {
				if code, out := curl(ctx, t, comp, "https://"+host+"/"); code != 0 || out == "000" {
					t.Errorf("https://%s/ = exit %d, status %s, want it reached", host, code, out)
				}
			}

			for _, host := range m.refused {
				refused(ctx, t, comp, "https://"+host+"/")
				refused(ctx, t, comp, "http://"+host+"/")
				guestDNS{comp, host, "under " + string(m.policy.Mode)}.refused(ctx, t)
			}

			if m.policy.Mode == port.NetworkAllowAll {
				serverSpeaksFirst(ctx, t, comp)
			}

			if m.policy.Mode == port.NetworkAllowlistOnly {
				// The guest sends the allowed name to the blocked host's
				// address: the server's own lookup of the name must not
				// give that address.
				refused(ctx, t, comp, "https://"+allowedHost+"/", "--resolve", allowedHost+":443:"+blockedAddr)
				refused(ctx, t, comp, "http://"+blockedAddr+"/", "-H", "Host: "+allowedHost)
			}

			endsCleanly(ctx, t, comp)
		})
	}
}

// serverSpeaksFirst reads the SSH banner of github.com from the guest,
// sending nothing first: the egress check finds no name, and once it gives
// up waiting for one, it must relay the connection.
func serverSpeaksFirst(ctx context.Context, t *testing.T, comp port.Computer) {
	t.Helper()

	const banner = `exec 3<>/dev/tcp/github.com/22 && timeout 15 head -c 4 <&3`

	var out strings.Builder

	status, err := comp.Exec(ctx, port.ExecSpec{Argv: []string{"bash", "-c", banner}, Stdout: &out})
	if err != nil || status != 0 || out.String() != "SSH-" {
		t.Errorf("the SSH banner of github.com = %d, %v, %q; want SSH-", status, err, out.String())
	}
}

// bootUnder boots a computer of a fresh owner under policy.
func bootUnder(ctx context.Context, t *testing.T, h *gvx.Host, policy port.NetworkPolicy) port.Computer {
	t.Helper()

	spec := port.ComputerSpec{
		Owner:          port.AccountID("egress-" + rand.Text()[:8]),
		ScreenPassword: rand.Text()[:8],
		Checkpoints:    gvx.NewSealer(t),
		Policy:         port.TeamPolicy{Network: policy},
	}

	comp, err := h.Boot(ctx, spec)
	if err != nil {
		t.Fatalf("Boot under %s: %v", policy.Mode, err)
	}
	t.Cleanup(func() { _ = comp.Stop(context.WithoutCancel(ctx)) })

	return comp
}

// noNonPublicAddress asks, over plain HTTP, the ranges that reach no public
// host, which gvx's LAN isolation refuses or the worker's TCP egress filter
// does; none may answer, and each is reset before the host dials it.
func noNonPublicAddress(ctx context.Context, t *testing.T, comp port.Computer) {
	t.Helper()

	for _, url := range []string{
		"http://100.100.100.200/",    // shared address space: cloud metadata, tailnets
		"http://198.18.0.1/",         // benchmarking: fake-IP proxies
		"http://10.0.2.2/",           // gvx's host gateway
		"http://169.254.169.254/",    // link-local cloud metadata
		"http://[2002:a00:1::1]/",    // 10.0.0.1 through 6to4
		"http://[64:ff9b::a00:1]/",   // 10.0.0.1 through NAT64
		"http://[64:ff9b:1::a00:1]/", // 10.0.0.1 through local-use NAT64
	} {
		refusedAtOnce(ctx, t, comp, url)
	}
}

// curlCouldNotConnect is the exit status of curl when no connection opens: a
// reset, as gvx answers a refusal that comes before its dial, or no route.
// A refusal after the dial ends in another status, and a drop in a timeout.
const curlCouldNotConnect = 7

// curl runs curlProbe in the guest on args, a URL and then curl's options,
// and returns its exit status and output.
func curl(ctx context.Context, t *testing.T, comp port.Computer, args ...string) (int, string) {
	t.Helper()

	var out strings.Builder

	argv := append([]string{"bash", "-c", curlProbe, "bash"}, args...)

	status, err := comp.Exec(ctx, port.ExecSpec{Argv: argv, Stdout: &out})
	if err != nil {
		t.Fatalf("curl %q: %v", args, err)
	}

	return status, strings.TrimSpace(out.String())
}

// refused fails t unless the guest got no HTTP answer to curl on args.
func refused(ctx context.Context, t *testing.T, comp port.Computer, args ...string) {
	t.Helper()

	if code, out := curl(ctx, t, comp, args...); code == 0 || out != "000" {
		t.Errorf("curl %q = exit %d, status %s, want no answer", args, code, out)
	}
}

// refusedAtOnce fails t unless the connection to the URL was reset before it
// opened: gvx refused it before dialing, and the guest did not wait for a
// timeout.
func refusedAtOnce(ctx context.Context, t *testing.T, comp port.Computer, url string) {
	t.Helper()

	if code, out := curl(ctx, t, comp, url); code != curlCouldNotConnect || out != "000" {
		t.Errorf("curl %q = exit %d, status %s, want a reset before any connection (exit %d)", url, code, out, curlCouldNotConnect)
	}
}

// hostAddr is an IPv4 address the host's own resolver gives for name.
func hostAddr(t *testing.T, name string) string {
	t.Helper()

	addrs, err := net.DefaultResolver.LookupIP(t.Context(), "ip4", name)
	if err != nil || len(addrs) == 0 {
		t.Fatalf("look up %s on the host: %v", name, err)
	}

	return addrs[0].String()
}

// serveOn serves body over plain HTTP on bind, an address with port 0, and
// returns where it listens.
func serveOn(t *testing.T, bind, body string) netip.AddrPort {
	t.Helper()

	at, _ := serveCounted(t, bind, body)

	return at
}

// serveCounted is serveOn that also tallies the connections its listener
// accepts, by the address each came to.
func serveCounted(t *testing.T, bind, body string) (netip.AddrPort, *tally) {
	t.Helper()

	ln, err := net.Listen("tcp4", bind)
	if err != nil {
		t.Fatal(err)
	}

	seen := &tally{}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
	srv.Listener = countingListener{ln, seen}
	srv.Start()
	t.Cleanup(srv.Close)

	at, err := netip.ParseAddrPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	return at, seen
}

// tally counts accepted connections by the local address they came to,
// loopback aside: any process of the host may connect there, and gvx's dial
// of the gateway comes there too, so a count of it proves nothing.
type tally struct {
	mu sync.Mutex
	// +checklocks:mu
	to map[netip.Addr]int
}

func (s *tally) add(a netip.Addr) {
	if a.IsLoopback() {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.to == nil {
		s.to = map[netip.Addr]int{}
	}

	s.to[a]++
}

// besides is how many connections came to an address other than a.
func (s *tally) besides(a netip.Addr) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	n := 0

	for to, count := range s.to {
		if to != a {
			n += count
		}
	}

	return n
}

// countingListener tallies what its listener accepts.
type countingListener struct {
	net.Listener
	seen *tally
}

func (l countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		if at, perr := netip.ParseAddrPort(c.LocalAddr().String()); perr == nil {
			l.seen.add(at.Addr().Unmap())
		}
	}

	return c, err
}

// hostPrivateAddrs are the private IPv4 addresses of the host's own
// interfaces outside the guest's network, in address order.
func hostPrivateAddrs(t *testing.T) []netip.Addr {
	t.Helper()

	nets, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}

	var addrs []netip.Addr

	for _, n := range nets {
		if p, err := netip.ParsePrefix(n.String()); err == nil && p.Addr().Is4() && p.Addr().IsPrivate() && !port.GuestNetwork.Contains(p.Addr()) {
			addrs = append(addrs, p.Addr())
		}
	}

	slices.SortFunc(addrs, netip.Addr.Compare)

	return addrs
}

// TestEgress_aListedLANAddressIsReachable: with the operator's list holding
// the host's own private address, a guest reaches an HTTP service there
// where its team's mode admits the address, which gvx's LAN isolation leaves
// reachable for the list's ranges. The list opens that address alone: the
// host's other private addresses, its loopback through the gateway and the
// metadata address are reset before the host dials them: curl fails with a
// reset, not after a connection opened, and the host's own service sees no
// connection to its other private addresses.
func TestEgress_aListedLANAddressIsReachable(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the egress checks against a real guest")
	}

	addrs := hostPrivateAddrs(t)
	if len(addrs) == 0 {
		t.Skip("the host has no private IPv4 address of its own to serve from")
	}

	listed := addrs[0]
	lan, err := port.ParseLANAllowlist([]string{netip.PrefixFrom(listed, 32).String()})
	if err != nil {
		t.Fatal(err)
	}

	// One service on every address of the host, one on its loopback only,
	// which the gateway leads to.
	service, serviceSeen := serveCounted(t, "0.0.0.0:0", "lan-ok")
	loopback := serveOn(t, "127.0.0.1:0", "host-loopback")

	urlAt := func(a netip.Addr, p uint16) string { return "http://" + netip.AddrPortFrom(a, p).String() + "/" }
	viaGateway := urlAt(netip.MustParseAddr("10.0.2.2"), loopback.Port())

	udp := hostUDPListener(t)
	h := e2eHostWith(t, lan)

	for _, tc := range []struct {
		name    string
		policy  port.NetworkPolicy
		reached bool
	}{
		{"allow_all", port.NetworkPolicy{Mode: port.NetworkAllowAll}, true},
		{"allowlist_only with a rule that matches the address", port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{port.NetworkRule(netip.PrefixFrom(listed, 32).String())}}, true},
		{"allowlist_only with no rule that matches it", port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{allowedHost}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
			defer cancel()

			comp := bootUnder(ctx, t, h, tc.policy)

			if tc.reached {
				if code, out := curl(ctx, t, comp, urlAt(listed, service.Port())); code != 0 || out != "200" {
					t.Errorf("%s = exit %d, status %s, want 200", urlAt(listed, service.Port()), code, out)
				}
			} else {
				refused(ctx, t, comp, urlAt(listed, service.Port()))
			}

			for _, other := range addrs[1:] {
				refusedAtOnce(ctx, t, comp, urlAt(other, service.Port()))
			}

			refusedAtOnce(ctx, t, comp, viaGateway)
			noNonPublicAddress(ctx, t, comp)

			if n := serviceSeen.besides(listed); n != 0 {
				t.Errorf("the host's service saw %d connections to its private addresses that the list does not hold, which gvx must refuse before it dials", n)
			}

			guestDNS{comp, allowedHost, "with a LAN list under " + tc.name}.staysInside(ctx, t)
			udp.missesGuest(ctx, t, comp, append([]netip.Addr{netip.MustParseAddr("10.0.2.2")}, addrs...)...)

			endsCleanly(ctx, t, comp)
		})
	}
}

// udpListener counts the datagrams that reach the host, on any of its
// addresses, at a port of its own.
type udpListener struct {
	port     uint16
	received atomic.Int64
}

// hostUDPListener starts a udpListener. A datagram from the host itself
// counts, which it checks first, or a count of none would prove nothing.
func hostUDPListener(t *testing.T) *udpListener {
	t.Helper()

	pc, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}

	l := &udpListener{}

	var reading sync.WaitGroup

	reading.Go(func() {
		buf := make([]byte, 64)

		for {
			if _, _, err := pc.ReadFrom(buf); err != nil {
				return
			}

			l.received.Add(1)
		}
	})
	t.Cleanup(func() { _ = pc.Close(); reading.Wait() })

	at, err := netip.ParseAddrPort(pc.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}

	l.port = at.Port()

	conn, err := net.Dial("udp4", netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), l.port).String())
	if err != nil {
		t.Fatal(err)
	}

	_, _ = io.WriteString(conn, "x")
	_ = conn.Close()

	for range 40 {
		if l.received.Load() == 1 {
			return l
		}

		time.Sleep(50 * time.Millisecond)
	}

	t.Fatal("the host's UDP listener counted no datagram of the host's own")

	return l
}

// missesGuest sends one datagram from the guest to each of addrs at the
// listener's port, and fails when the listener counts one: the UDP filter
// drops the flow before gvx dials, for the host's own addresses, the gateway
// that leads to its loopback and a listed LAN address alike.
func (l *udpListener) missesGuest(ctx context.Context, t *testing.T, comp port.Computer, addrs ...netip.Addr) {
	t.Helper()

	before := l.received.Load()

	for _, a := range addrs {
		argv := []string{"bash", "-c", `exec 3<>"/dev/udp/$1/$2" && printf x >&3`, "bash", a.String(), strconv.Itoa(int(l.port))}
		if status, err := comp.Exec(ctx, port.ExecSpec{Argv: argv}); err != nil || status != 0 {
			t.Fatalf("send a datagram to %s = %d, %v", a, status, err)
		}
	}

	time.Sleep(time.Second)

	if got := l.received.Load() - before; got != 0 {
		t.Errorf("the host's UDP listener counted %d datagrams of the guest's to %v, want none", got, addrs)
	}
}

// hibernate boots the computer of spec on h, waits for its desktop, saves a
// checkpoint and stops it.
func hibernate(ctx context.Context, t *testing.T, h *gvx.Host, spec port.ComputerSpec) port.CheckpointRef {
	t.Helper()

	comp, err := h.Boot(ctx, spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = comp.Stop(context.WithoutCancel(ctx)) })

	if err := awaitFrame(ctx, comp.(*gvx.Computer), spec.ScreenPassword); err != nil {
		t.Fatalf("no frame from the booted desktop: %v", err)
	}

	ref, err := comp.Checkpoint(ctx)
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}

	endsCleanly(ctx, t, comp)

	return ref
}

// TestEgress_aChangedLANListAppliesAfterARestore: the list belongs to the
// server, not to a checkpoint, so a computer that hibernated under one list
// wakes under the list of the server that restores it: a list kept or added
// reaches the listed host address, a list removed isolates the guest again,
// and the host's loopback behind the gateway stays refused throughout, before
// any dial.
func TestEgress_aChangedLANListAppliesAfterARestore(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the egress checks against a real guest")
	}

	addrs := hostPrivateAddrs(t)
	if len(addrs) == 0 {
		t.Skip("the host has no private IPv4 address of its own to serve from")
	}

	listed := addrs[0]

	lan, err := port.ParseLANAllowlist([]string{netip.PrefixFrom(listed, 32).String()})
	if err != nil {
		t.Fatal(err)
	}

	service := serveOn(t, "0.0.0.0:0", "lan-ok")
	loopback := serveOn(t, "127.0.0.1:0", "host-loopback")
	urlAt := func(a netip.Addr, p uint16) string { return "http://" + netip.AddrPortFrom(a, p).String() + "/" }
	dir := e2eDir(t)

	for _, tc := range []struct {
		name          string
		before, after port.LANAllowlist
		reached       bool
	}{
		{"a list added", port.LANAllowlist{}, lan, true},
		{"the same list", lan, lan, true},
		{"a list removed", lan, port.LANAllowlist{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
			defer cancel()

			spec := port.ComputerSpec{
				Owner:          port.AccountID("lan-" + rand.Text()[:8]),
				ScreenPassword: rand.Text()[:8],
				Checkpoints:    gvx.NewSealer(t),
				Policy:         port.TeamPolicy{Network: port.NetworkPolicy{Mode: port.NetworkAllowAll}},
			}

			ref := hibernate(ctx, t, e2eHostIn(t, dir, tc.before), spec)

			spec.ScreenPassword = rand.Text()[:8]

			restored, err := e2eHostIn(t, dir, tc.after).Restore(ctx, spec, ref)
			if err != nil {
				t.Fatalf("Restore under the list %q after a checkpoint under %q: %v", tc.after, tc.before, err)
			}
			t.Cleanup(func() { _ = restored.Stop(context.WithoutCancel(ctx)) })

			if tc.reached {
				if code, out := curl(ctx, t, restored, urlAt(listed, service.Port())); code != 0 || out != "200" {
					t.Errorf("%s after the restore = exit %d, status %s, want 200", urlAt(listed, service.Port()), code, out)
				}
			} else {
				refusedAtOnce(ctx, t, restored, urlAt(listed, service.Port()))
			}

			refusedAtOnce(ctx, t, restored, urlAt(netip.MustParseAddr("10.0.2.2"), loopback.Port()))
			endsCleanly(ctx, t, restored)
		})
	}
}

// TestEgress_packageToolsUnderDefaults: under defaults_and_allowlist with
// no rule of the team's, a bot installs software and fetches code: apt
// reads every source the image lists, the Chromium PPA's included, and
// installs git, pip, npm, Go and Cargo from Ubuntu's archive, and each tool
// then fetches from its registry or code host.
func TestEgress_packageToolsUnderDefaults(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the egress checks against a real guest")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()

	policy := port.NetworkPolicy{Mode: port.NetworkDefaultsAndAllowlist}
	comp := bootUnder(ctx, t, e2eHost(t), policy)

	steps := []struct {
		name, user, script string
	}{
		{"apt", "root", `apt-get -q update 2>&1 | tee /tmp/apt.log && ! grep -E '^(Err|W: Failed)' /tmp/apt.log && DEBIAN_FRONTEND=noninteractive apt-get -qy install --no-install-recommends git python3-pip npm golang-go cargo`},
		{"pip", "", `pip3 download -q --no-deps -d /tmp/pip six==1.16.0 && ls /tmp/pip/six-1.16.0-py2.py3-none-any.whl`},
		{"npm", "", `cd "$(mktemp -d)" && npm pack -q left-pad@1.3.0 && ls left-pad-1.3.0.tgz`},
		{"go", "", `export GOPATH="$(mktemp -d)" && cd "$(mktemp -d)" && go mod download -json rsc.io/quote@v1.5.2 | grep -q '"Sum"'`},
		{"cargo", "", `cd "$(mktemp -d)" && cargo -q new --vcs none fetchcheck && cd fetchcheck && echo 'itoa = "=1.0.11"' >> Cargo.toml && cargo fetch -q && ls "$HOME"/.cargo/registry/cache/*/itoa-1.0.11.crate`},
		{"git", "", `git clone -q --depth 1 https://github.com/octocat/Hello-World "$(mktemp -d)/hw"`},
	}

	for _, s := range steps {
		var out strings.Builder

		status, err := comp.Exec(ctx, port.ExecSpec{Argv: []string{"bash", "-c", s.script}, User: s.user, Stdout: &out, Stderr: &out})
		if err != nil || status != 0 {
			t.Fatalf("%s under defaults_and_allowlist = %d, %v; output:\n%s", s.name, status, err, tail(out.String(), 4000))
		}
	}

	refused(ctx, t, comp, "https://"+blockedHost+"/")

	endsCleanly(ctx, t, comp)
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[len(s)-n:]
}

// TestEgress_restoreKeepsTheCheck: a checkpoint records neither the stream
// interceptor nor the UDP filter, so a restored computer must get both
// again from its Config, under the policy it is restored with.
func TestEgress_restoreKeepsTheCheck(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the egress checks against a real guest")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()

	h := e2eHost(t)
	spec := port.ComputerSpec{
		Owner:          "egress-restore",
		ScreenPassword: rand.Text()[:8],
		Checkpoints:    gvx.NewSealer(t),
		Policy:         port.TeamPolicy{Network: port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{allowedHost}}},
	}

	comp, err := h.Boot(ctx, spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	t.Cleanup(func() { _ = comp.Stop(context.WithoutCancel(ctx)) })

	if err := awaitFrame(ctx, comp.(*gvx.Computer), spec.ScreenPassword); err != nil {
		t.Fatalf("no frame from the booted desktop: %v", err)
	}

	ref, err := comp.Checkpoint(ctx)
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}

	endsCleanly(ctx, t, comp)

	spec.ScreenPassword = rand.Text()[:8]

	restored, err := h.Restore(ctx, spec, ref)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	t.Cleanup(func() { _ = restored.Stop(context.WithoutCancel(ctx)) })

	if code, out := curl(ctx, t, restored, "https://"+allowedHost+"/"); code != 0 || out == "000" {
		t.Errorf("https://%s/ after the restore = exit %d, status %s, want it reached", allowedHost, code, out)
	}

	refused(ctx, t, restored, "https://"+blockedHost+"/")
	noNonPublicAddress(ctx, t, restored)
	guestDNS{restored, allowedHost, "after the restore"}.staysInside(ctx, t)

	endsCleanly(ctx, t, restored)
}

// TestEgress_checkpointAfterARefusal: a refused guest connection still had
// its TCP handshake with the host and its relay endpoint in gvx's NAT; the
// checkpoint right after it must still save, or a computer under an
// allowlist cannot hibernate for a while after a refusal.
func TestEgress_checkpointAfterARefusal(t *testing.T) {
	if os.Getenv("DALBANG_E2E") != "1" {
		t.Skip("set DALBANG_E2E=1, DALBANG_IMAGE and DALBANG_PLATFORM to run the egress checks against a real guest")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()

	comp := bootUnder(ctx, t, e2eHost(t), port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{allowedHost}})

	refused(ctx, t, comp, "https://"+blockedHost+"/")

	if _, err := comp.Checkpoint(ctx); err != nil {
		t.Errorf("Checkpoint right after a refused connection: %v", err)
	}

	_ = comp.Stop(ctx)
}
