//go:build linux || darwin

package gvx

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/fstest"

	"golang.org/x/net/dns/dnsmessage"
)

// dnsServer answers A and AAAA queries over UDP and TCP, from zone, in the
// real wire format. With truncate set, every UDP answer comes truncated and
// empty, so only TCP gets the records. A resolver names a server by one
// address for both networks, but a port that is free for UDP can be taken for
// TCP, so each network listens on a port of its own, and dial sends a TCP
// connection to the server's address to the TCP listener.
type dnsServer struct {
	zone     map[string][]netip.Addr
	truncate bool
	udp, tcp string // the listeners' addresses
}

// startDNS starts s and returns the address a resolver names it by.
func startDNS(t *testing.T, s *dnsServer) netip.AddrPort {
	t.Helper()

	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	var serving sync.WaitGroup

	t.Cleanup(func() {
		_, _ = pc.Close(), ln.Close()
		serving.Wait()
	})

	serving.Go(func() { s.serveUDP(pc) })
	serving.Go(func() { s.serveTCP(ln) })

	s.udp, s.tcp = pc.LocalAddr().String(), ln.Addr().String()

	return netip.MustParseAddrPort(s.udp)
}

// dial is the dial of a resolver whose servers include the one s was started
// as: it dials every other address as it stands.
func (s *dnsServer) dial(ctx context.Context, network, address string) (net.Conn, error) {
	if network == "tcp" && address == s.udp {
		address = s.tcp
	}

	return dialNet(ctx, network, address)
}

func (s *dnsServer) serveUDP(pc net.PacketConn) {
	buf := make([]byte, 1500)

	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}

		if answer, err := s.answer(buf[:n], s.truncate); err == nil {
			_, _ = pc.WriteTo(answer, from)
		}
	}
}

func (s *dnsServer) serveTCP(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}

		s.answerTCP(conn)
		_ = conn.Close()
	}
}

// answerTCP answers one query framed by its two-byte length.
func (s *dnsServer) answerTCP(conn net.Conn) {
	var size [2]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return
	}

	query := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(conn, query); err != nil {
		return
	}

	if answer, err := s.answer(query, false); err == nil {
		_, _ = conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(answer))), answer...))
	}
}

func (s *dnsServer) answer(query []byte, truncated bool) ([]byte, error) {
	var p dnsmessage.Parser

	h, err := p.Start(query)
	if err != nil {
		return nil, err
	}

	q, err := p.Question()
	if err != nil {
		return nil, err
	}

	addrs, known := s.zone[q.Name.String()]

	rh := dnsmessage.Header{ID: h.ID, Response: true, RecursionDesired: true, RecursionAvailable: true, Truncated: truncated}
	if !known {
		rh.RCode = dnsmessage.RCodeNameError
	}

	b := dnsmessage.NewBuilder(nil, rh)
	if err := errors.Join(b.StartQuestions(), b.Question(q), b.StartAnswers()); err != nil {
		return nil, err
	}

	if !truncated {
		for _, a := range addrs {
			if err := addRecord(&b, q, a); err != nil {
				return nil, err
			}
		}
	}

	return b.Finish()
}

// addRecord adds a's record to b when it is of the type q asks for.
func addRecord(b *dnsmessage.Builder, q dnsmessage.Question, a netip.Addr) error {
	res := dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 60}

	switch {
	case a.Is4() && q.Type == dnsmessage.TypeA:
		return b.AResource(res, dnsmessage.AResource{A: a.As4()})
	case a.Is6() && q.Type == dnsmessage.TypeAAAA:
		return b.AAAAResource(res, dnsmessage.AAAAResource{AAAA: a.As16()})
	default:
		return nil
	}
}

var zone = map[string][]netip.Addr{
	"example.com.": {netip.MustParseAddr("93.184.215.14"), netip.MustParseAddr("2606:2800:21f:cb07:6820:80da:af6b:8b2c")},
}

func dialNet(ctx context.Context, network, address string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, address)
}

// TestResolver_looksUpBothFamilies: a name's IPv4 and IPv6 addresses both
// count, or a guest that connects over IPv6 to an allowed name is refused.
func TestResolver_looksUpBothFamilies(t *testing.T) {
	s := &dnsServer{zone: zone}
	srv := startDNS(t, s)

	got, err := resolver{servers: []netip.AddrPort{srv}, dial: s.dial}.lookup(t.Context(), "example.com")
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, zone["example.com."]) {
		t.Errorf("lookup = %v, want %v", got, zone["example.com."])
	}
}

// TestResolver_retriesATruncatedAnswerOverTCP: a name with many addresses
// can outgrow a UDP answer; the lookup must not take the truncated list for
// the whole one.
func TestResolver_retriesATruncatedAnswerOverTCP(t *testing.T) {
	s := &dnsServer{zone: zone, truncate: true}
	srv := startDNS(t, s)

	got, err := resolver{servers: []netip.AddrPort{srv}, dial: s.dial}.lookup(t.Context(), "example.com.")
	if err != nil || len(got) != 2 {
		t.Errorf("lookup = %v, %v, want both addresses over TCP", got, err)
	}
}

// TestResolver_movesToTheNextServer: a server that never answers must not
// use up the lookup while another server can answer.
func TestResolver_movesToTheNextServer(t *testing.T) {
	dead, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dead.Close() })

	s := &dnsServer{zone: zone}
	srv := startDNS(t, s)
	r := resolver{servers: []netip.AddrPort{netip.MustParseAddrPort(dead.LocalAddr().String()), srv}, dial: s.dial}

	if got, err := r.lookup(t.Context(), "example.com"); err != nil || len(got) != 2 {
		t.Errorf("lookup = %v, %v, want the second server's answer", got, err)
	}
}

// TestResolver_failsForAnUnknownName: a name with no address must fail, so
// the egress check sets no name for it. A name that does not exist fails as
// the standard library's lookup does, with IsNotFound, which the DNS hook
// answers to the guest as NXDOMAIN.
func TestResolver_failsForAnUnknownName(t *testing.T) {
	s := &dnsServer{zone: zone}
	srv := startDNS(t, s)

	got, err := (resolver{servers: []netip.AddrPort{srv}, dial: s.dial}).lookup(t.Context(), "unlisted.example.net")

	var dnsErr *net.DNSError
	if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
		t.Errorf("lookup = %v, %v, want a DNS error that says the name does not exist", got, err)
	}
}

// TestParseAnswer_refusesAnAnswerToAnotherQuery: an answer whose ID or
// question differs is not to this query, and its addresses must not count.
func TestParseAnswer_refusesAnAnswerToAnotherQuery(t *testing.T) {
	s := &dnsServer{zone: zone}
	q := dnsmessage.Question{Name: dnsmessage.MustNewName("example.com."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}

	query, id, err := newQuery(q)
	if err != nil {
		t.Fatal(err)
	}

	answer, err := s.answer(query, false)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := parseAnswer(answer, id+1, q); err == nil {
		t.Error("an answer with another ID was taken")
	}

	other := q
	other.Name = dnsmessage.MustNewName("example.net.")

	if _, err := parseAnswer(answer, id, other); err == nil {
		t.Error("an answer to another name was taken")
	}
}

// TestHostDNSServers_readsWhatGvxReads: the servers come from the
// nameserver lines alone, each on port 53, and behind a lone
// systemd-resolved stub come its non-loopback upstream servers, as gvx's
// relay reads them; otherwise the guest and the egress check would ask
// different servers.
func TestHostDNSServers_readsWhatGvxReads(t *testing.T) {
	cases := []struct {
		name string
		root fstest.MapFS
		want []string
	}{
		{"plain resolv.conf", fstest.MapFS{
			"etc/resolv.conf": {Data: []byte("# generated\nsearch example.org\nnameserver 192.0.2.53\noptions edns0\nnameserver 2001:db8::53\nnameserver 0.0.0.0\nnameserver bogus\n")},
		}, []string{"192.0.2.53:53", "[2001:db8::53]:53"}},
		{"the systemd stub and its upstreams", fstest.MapFS{
			"etc/resolv.conf":                 {Data: []byte("nameserver 127.0.0.53\noptions edns0 trust-ad\n")},
			"run/systemd/resolve/resolv.conf": {Data: []byte("nameserver 192.168.1.1\nnameserver 127.0.0.1\n")},
		}, []string{"127.0.0.53:53", "192.168.1.1:53"}},
		{"the systemd stub alone", fstest.MapFS{
			"etc/resolv.conf": {Data: []byte("nameserver 127.0.0.53\n")},
		}, []string{"127.0.0.53:53"}},
	}

	for _, tc := range cases {
		got, err := hostDNSServers(tc.root)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)

			continue
		}

		var names []string
		for _, s := range got {
			names = append(names, s.String())
		}

		if !slices.Equal(names, tc.want) {
			t.Errorf("%s: hostDNSServers = %q, want %q", tc.name, names, tc.want)
		}
	}
}
