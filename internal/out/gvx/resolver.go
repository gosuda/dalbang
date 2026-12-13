//go:build linux || darwin

package gvx

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// The resolver files of the host, relative to its root, as gvx reads them
// for its own DNS relay: resolv.conf, and systemd-resolved's list of
// upstream servers when resolv.conf names only its loopback stub.
const (
	resolvConf        = "etc/resolv.conf"
	systemdResolvConf = "run/systemd/resolve/resolv.conf"
	systemdStub       = "127.0.0.53"
)

// lookupWait bounds one name lookup, both queries and every server;
// exchangeWait bounds one query to one server, so a server that does not
// answer leaves time to ask the next.
const (
	lookupWait   = 3 * time.Second
	exchangeWait = time.Second
)

// ednsPayload is the UDP answer size a query offers: the size that DNS Flag
// Day 2020 settled on, which passes most paths unfragmented.
const ednsPayload = 1232

// hostDNSServers returns the DNS servers of the host whose root is root,
// read before gvx locks the worker down, in the order gvx's relay reads
// them: resolv.conf, then, when it names only the systemd-resolved stub,
// the stub's non-loopback upstream servers. The worker hands the list to
// gvx too, so the guest's queries and the egress check's lookups ask the
// same servers.
func hostDNSServers(root fs.FS) ([]netip.AddrPort, error) {
	servers, err := readNameservers(root, resolvConf)
	if err != nil {
		return nil, err
	}

	if len(servers) == 1 && servers[0].Addr() == netip.MustParseAddr(systemdStub) {
		upstream, err := readNameservers(root, systemdResolvConf)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}

		for _, s := range upstream {
			if !s.Addr().IsLoopback() {
				servers = append(servers, s)
			}
		}
	}

	return servers, nil
}

func readNameservers(root fs.FS, name string) ([]netip.AddrPort, error) {
	conf, err := fs.ReadFile(root, name)
	if err != nil {
		return nil, err
	}

	var servers []netip.AddrPort

	for line := range strings.Lines(string(conf)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}

		if addr, err := netip.ParseAddr(fields[1]); err == nil && !addr.IsUnspecified() {
			servers = append(servers, netip.AddrPortFrom(addr.Unmap(), 53))
		}
	}

	return servers, nil
}

// resolver asks the host's DNS servers for a name's A and AAAA records
// itself: once gvx has locked the worker down, Go's resolver can no longer
// read the host's resolver files. It serves the egress check's own lookups,
// and the guest's queries too, which gvx hands to the check through its
// LookupHost hook (gfire-sigs/gvx#486).
type resolver struct {
	servers []netip.AddrPort
	dial    func(ctx context.Context, network, address string) (net.Conn, error)
}

// lookup returns name's IPv4 and IPv6 addresses from the first server that
// answers each query. A name that both queries find does not exist fails
// with a *net.DNSError that says so, as the standard library's lookup does.
func (r resolver) lookup(ctx context.Context, name string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupWait)
	defer cancel()

	qname, err := dnsmessage.NewName(strings.TrimSuffix(name, ".") + ".")
	if err != nil {
		return nil, fmt.Errorf("gvx: look up %q: %w", name, err)
	}

	var (
		addrs   []netip.Addr
		errs    []error
		missing int
	)

	for _, qtype := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA} {
		got, err := r.ask(ctx, dnsmessage.Question{Name: qname, Type: qtype, Class: dnsmessage.ClassINET})

		switch {
		case errors.Is(err, errNoSuchName):
			missing++
		default:
			addrs = append(addrs, got...)
			errs = append(errs, err)
		}
	}

	switch {
	case len(addrs) > 0:
		return addrs, nil
	case missing == 2:
		return nil, &net.DNSError{Err: errNoSuchName.Error(), Name: name, IsNotFound: true}
	default:
		return nil, fmt.Errorf("gvx: look up %q: no address: %w", name, errors.Join(errs...))
	}
}

// ask sends q to each server in turn, over UDP and over TCP when the UDP
// answer is truncated, until one answers it. The answer that a name does not
// exist ends the asking and comes back as errNoSuchName.
func (r resolver) ask(ctx context.Context, q dnsmessage.Question) ([]netip.Addr, error) {
	errs := []error{errors.New("no DNS server")}

	for _, server := range r.servers {
		addrs, err := r.exchange(ctx, "udp", server, q)
		if errors.Is(err, errTruncated) {
			addrs, err = r.exchange(ctx, "tcp", server, q)
		}

		if err == nil || errors.Is(err, errNoSuchName) {
			return addrs, err
		}

		errs = append(errs, err)
	}

	return nil, errors.Join(errs...)
}

var (
	errTruncated  = errors.New("the DNS answer is truncated")
	errNoSuchName = errors.New("the name does not exist")
)

func (r resolver) exchange(ctx context.Context, network string, server netip.AddrPort, q dnsmessage.Question) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, exchangeWait)
	defer cancel()

	query, id, err := newQuery(q)
	if err != nil {
		return nil, err
	}

	conn, err := r.dial(ctx, network, server.String())
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	answer, err := roundTrip(conn, network, query)
	if err != nil {
		return nil, err
	}

	return parseAnswer(answer, id, q)
}

func newQuery(q dnsmessage.Question) ([]byte, uint16, error) {
	var idBytes [2]byte
	_, _ = rand.Read(idBytes[:])
	id := binary.BigEndian.Uint16(idBytes[:])

	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: id, RecursionDesired: true})
	b.EnableCompression()

	var opt dnsmessage.ResourceHeader
	if err := opt.SetEDNS0(ednsPayload, dnsmessage.RCodeSuccess, false); err != nil {
		return nil, 0, err
	}

	err := errors.Join(b.StartQuestions(), b.Question(q), b.StartAdditionals(), b.OPTResource(opt, dnsmessage.OPTResource{}))
	if err != nil {
		return nil, 0, err
	}

	msg, err := b.Finish()

	return msg, id, err
}

// roundTrip sends query and reads the answer: one datagram over UDP, and
// each message after its two-byte length over TCP (RFC 1035, 4.2.2).
func roundTrip(conn net.Conn, network string, query []byte) ([]byte, error) {
	if network == "udp" {
		if _, err := conn.Write(query); err != nil {
			return nil, err
		}

		buf := make([]byte, ednsPayload)
		n, err := conn.Read(buf)

		return buf[:n], err
	}

	length := len(query)
	if length > math.MaxUint16 {
		return nil, errors.New("the DNS query is too long for TCP")
	}

	framed := binary.BigEndian.AppendUint16(nil, uint16(length))
	if _, err := conn.Write(append(framed, query...)); err != nil {
		return nil, err
	}

	var size [2]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return nil, err
	}

	answer := make([]byte, binary.BigEndian.Uint16(size[:]))
	_, err := io.ReadFull(conn, answer)

	return answer, err
}

// parseAnswer returns the addresses an answer to query id about q holds,
// or errNoSuchName for a name that does not exist.
func parseAnswer(msg []byte, id uint16, q dnsmessage.Question) ([]netip.Addr, error) {
	var p dnsmessage.Parser

	h, err := p.Start(msg)
	if err != nil {
		return nil, err
	}

	got, err := p.Question()
	if err != nil {
		return nil, err
	}

	if err := checkAnswer(h, id, got == q); err != nil {
		return nil, err
	}

	if err := p.SkipAllQuestions(); err != nil {
		return nil, err
	}

	return answerAddrs(&p)
}

// checkAnswer fails for an answer header h that is not to query id, as
// asked shows of its question, or that holds no answer to use.
func checkAnswer(h dnsmessage.Header, id uint16, asked bool) error {
	switch {
	case h.ID != id || !h.Response || !asked:
		return errors.New("the DNS answer is not to the query")
	case h.Truncated:
		return errTruncated
	case h.RCode == dnsmessage.RCodeNameError:
		return errNoSuchName
	case h.RCode != dnsmessage.RCodeSuccess:
		return fmt.Errorf("the DNS server answered %v", h.RCode)
	default:
		return nil
	}
}

func answerAddrs(p *dnsmessage.Parser) ([]netip.Addr, error) {
	var addrs []netip.Addr

	for {
		rh, err := p.AnswerHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			return addrs, nil
		}

		if err != nil {
			return nil, err
		}

		addr, err := answerAddr(p, rh)
		if err != nil {
			return nil, err
		}

		if addr.IsValid() {
			addrs = append(addrs, addr)
		}
	}
}

// answerAddr reads the record rh heads: the address of an A or AAAA
// record, and the zero Addr for any other.
func answerAddr(p *dnsmessage.Parser, rh dnsmessage.ResourceHeader) (netip.Addr, error) {
	switch rh.Type {
	case dnsmessage.TypeA:
		a, err := p.AResource()

		return netip.AddrFrom4(a.A), err
	case dnsmessage.TypeAAAA:
		a, err := p.AAAAResource()

		return netip.AddrFrom16(a.AAAA).Unmap(), err
	default:
		return netip.Addr{}, p.SkipAnswer()
	}
}
