//go:build linux || darwin

package gvx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/errgroup"
	"z.gfire.dev/gvx/pkg/hostlockdown"
)

// dnsBrokerConcurrency bounds the system lookups one computer can leave
// open at once. Further requests wait in the stream, not in more goroutines.
const dnsBrokerConcurrency = 16

// dnsRequest asks the server to resolve Name with the host operating
// system's own resolver. ID matches the response to the request.
type dnsRequest struct {
	ID   uint64 `json:"id"`
	Name string `json:"name"`
}

type dnsResponse struct {
	ID       uint64   `json:"id"`
	Addrs    []string `json:"addrs,omitempty"`
	NotFound bool     `json:"not_found,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// dnsBroker is the server end of one computer's system-DNS connection. The
// listener admits only the worker's first connection and then leaves the
// filesystem, so no later process of the user can take the worker's place.
type dnsBroker struct {
	ln   net.Listener
	path string

	listenerOnce sync.Once
	closeOnce    sync.Once
	closing      atomic.Bool
	accepting    sync.WaitGroup
	serving      sync.WaitGroup

	connMu sync.Mutex
	// +checklocks:connMu
	conn net.Conn
}

func listenDNSBroker(ctx context.Context, path string) (*dnsBroker, error) {
	if path == "" {
		return nil, nil
	}

	if err := privateDir(filepath.Dir(path)); err != nil {
		return nil, err
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}

	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, err
	}

	b := &dnsBroker{ln: ln, path: path}
	b.accepting.Go(b.accept)

	return b, nil
}

func (b *dnsBroker) accept() {
	conn, err := b.ln.Accept()
	b.closeListener()
	if err != nil {
		return
	}

	b.connMu.Lock()
	b.conn = conn
	b.connMu.Unlock()
	if b.closing.Load() {
		_ = conn.Close()
	}

	b.serving.Go(func() { serveDNSBroker(conn) })
}

func (b *dnsBroker) closeListener() {
	b.listenerOnce.Do(func() {
		_ = b.ln.Close()
		_ = os.Remove(b.path)
	})
}

func (b *dnsBroker) close() {
	if b == nil {
		return
	}

	b.closeOnce.Do(func() {
		b.closing.Store(true)
		b.closeListener()

		b.connMu.Lock()
		if b.conn != nil {
			_ = b.conn.Close()
		}
		b.connMu.Unlock()
	})

	b.accepting.Wait()
	b.serving.Wait()
}

// serveDNSBroker resolves requests with the unlocked server's resolver. On
// macOS that resolver is the operating system's, including scoped and VPN
// configuration that neither resolv.conf nor a DNS packet to one server
// carries. Responses carry IDs because lookups finish out of order.
func serveDNSBroker(conn net.Conn) {
	defer conn.Close()

	ctx, cancel := context.WithCancel(context.Background())

	lookups, lookupCtx := errgroup.WithContext(ctx)
	lookups.SetLimit(dnsBrokerConcurrency)
	decode := json.NewDecoder(conn)
	encode := json.NewEncoder(conn)

	var write sync.Mutex

	for {
		var req dnsRequest
		if err := decode.Decode(&req); err != nil {
			break
		}

		lookups.Go(func() error {
			resp := resolveDNSRequest(lookupCtx, req)

			write.Lock()
			_ = encode.Encode(resp)
			write.Unlock()

			return nil
		})
	}

	cancel()
	_ = lookups.Wait()
}

func resolveDNSRequest(ctx context.Context, req dnsRequest) dnsResponse {
	ctx, cancel := context.WithTimeout(ctx, lookupWait)
	defer cancel()

	resp := dnsResponse{ID: req.ID}

	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", absoluteDNSName(req.Name))
	if err == nil {
		for _, ip := range ips {
			if addr, ok := netip.AddrFromSlice(ip); ok {
				resp.Addrs = append(resp.Addrs, addr.Unmap().String())
			}
		}
		resp.NotFound = len(resp.Addrs) == 0

		return resp
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		resp.NotFound = true
	} else {
		resp.Error = err.Error()
	}

	return resp
}

// absoluteDNSName keeps a guest DNS name absolute when the operating system
// resolver applies search domains to names without a root dot.
func absoluteDNSName(name string) string {
	return strings.TrimSuffix(name, ".") + "."
}

// dnsBrokerClient is the worker end of the connection. It is opened before
// gvx locks the worker down; the already connected socket then remains
// usable when a new Unix-socket connect would not.
type dnsBrokerClient struct {
	conn net.Conn
	// +checklocks:write
	encode *json.Encoder
	decode *json.Decoder

	next      atomic.Uint64
	write     sync.Mutex
	pendingMu sync.Mutex
	// +checklocks:pendingMu
	pending map[uint64]chan dnsResponse
	done    chan struct{}
	reading sync.WaitGroup
	slots   chan struct{}
}

func dialDNSBroker(ctx context.Context, path string) (*dnsBrokerClient, error) {
	conn, err := hostlockdown.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}

	return newDNSBrokerClient(conn), nil
}

func newDNSBrokerClient(conn net.Conn) *dnsBrokerClient {
	c := &dnsBrokerClient{
		conn:    conn,
		encode:  json.NewEncoder(conn),
		decode:  json.NewDecoder(conn),
		pending: make(map[uint64]chan dnsResponse),
		done:    make(chan struct{}),
		slots:   make(chan struct{}, dnsBrokerConcurrency),
	}
	c.reading.Go(c.read)

	return c
}

func (c *dnsBrokerClient) lookup(ctx context.Context, name string) ([]netip.Addr, error) {
	select {
	case c.slots <- struct{}{}:
		defer func() {
			select {
			case <-c.slots:
			default:
			}
		}()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, errors.New("gvx: the host DNS broker closed")
	}

	id := c.next.Add(1)
	answer := make(chan dnsResponse, 1)

	c.pendingMu.Lock()
	c.pending[id] = answer
	c.pendingMu.Unlock()
	defer c.removePending(id)

	c.write.Lock()
	err := c.encode.Encode(dnsRequest{ID: id, Name: name})
	c.write.Unlock()
	if err != nil {
		return nil, err
	}

	select {
	case resp := <-answer:
		return dnsAnswer(name, resp)
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, errors.New("gvx: the host DNS broker closed")
	}
}

func (c *dnsBrokerClient) read() {
	for {
		var resp dnsResponse
		if err := c.decode.Decode(&resp); err != nil {
			break
		}

		c.pendingMu.Lock()
		answer := c.pending[resp.ID]
		delete(c.pending, resp.ID)
		c.pendingMu.Unlock()

		if answer != nil {
			select {
			case answer <- resp:
			default:
			}
		}
	}

	close(c.done)
}

func (c *dnsBrokerClient) removePending(id uint64) {
	c.pendingMu.Lock()
	delete(c.pending, id)
	c.pendingMu.Unlock()
}

func (c *dnsBrokerClient) close() {
	_ = c.conn.Close()
	c.reading.Wait()
}

func dnsAnswer(name string, resp dnsResponse) ([]netip.Addr, error) {
	if resp.NotFound {
		return nil, &net.DNSError{Err: errNoSuchName.Error(), Name: name, IsNotFound: true}
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("gvx: the host resolver could not look up %q: %s", name, resp.Error)
	}

	addrs := make([]netip.Addr, 0, len(resp.Addrs))
	for _, text := range resp.Addrs {
		addr, err := netip.ParseAddr(text)
		if err != nil {
			return nil, fmt.Errorf("gvx: the host resolver answered with %q: %w", text, err)
		}
		addrs = append(addrs, addr)
	}
	if len(addrs) == 0 {
		return nil, &net.DNSError{Err: errNoSuchName.Error(), Name: name, IsNotFound: true}
	}

	return addrs, nil
}
