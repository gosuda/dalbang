// Package pipenet serves an HTTP handler on an in-memory network of
// net.Pipe connections, for the fakes of remote services. A synctest bubble
// counts a wait on a pipe as durable, which a wait on a socket is not, so
// the bubble's clock moves past the waits of client and server alike.
package pipenet

import (
	"context"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Network serves one handler. Make it inside the synctest bubble that uses
// it, and Close it there.
type Network struct {
	listener  *listener
	server    *http.Server
	transport *http.Transport
	served    sync.WaitGroup
}

// Serve starts serving h.
func Serve(h http.Handler) *Network {
	return ServeServer(&http.Server{Handler: h, ReadHeaderTimeout: time.Minute})
}

// ServeServer starts srv, for a test of a server's own settings.
func ServeServer(srv *http.Server) *Network {
	open, closeListener := context.WithCancel(context.Background())
	held, release := context.WithCancel(context.Background())
	l := &listener{conns: make(chan net.Conn), open: open, close: closeListener, held: held, release: release}
	n := &Network{
		listener:  l,
		server:    srv,
		transport: &http.Transport{DialContext: l.dial},
	}

	n.served.Go(func() { _ = n.server.Serve(l) })

	return n
}

// Transport sends every request to the handler, an https or wss one as
// plain HTTP with its host name kept: the fakes stand in for the TLS
// servers of the services they model, and route by that name.
func (n *Network) Transport() http.RoundTripper {
	return plainTransport{n.transport}
}

// Hang makes every open connection stop delivering what the client sends,
// as a network that dropped them without a close: the server reads nothing
// more, so it answers nothing, a WebSocket ping included. Connections
// opened later work.
func (n *Network) Hang() {
	n.listener.mu.Lock()
	defer n.listener.mu.Unlock()

	for _, c := range n.listener.served {
		c.hung.Store(true)
	}
}

// Close stops the server and the client's idle connections, and releases
// the connections Hang holds. A connection the handler hijacked, such as a
// WebSocket, is the handler's to close.
func (n *Network) Close() {
	n.transport.CloseIdleConnections()
	_ = n.server.Close()
	n.served.Wait()
	n.listener.release()
}

type plainTransport struct{ next http.RoundTripper }

func (p plainTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	plain := r.Clone(r.Context())
	plain.URL.Scheme = "http"

	return p.next.RoundTrip(plain)
}

type listener struct {
	conns chan net.Conn
	// open ends when the listener closes.
	open  context.Context
	close context.CancelFunc
	// held ends when the network closes, and releases the hung connections.
	held    context.Context
	release context.CancelFunc

	mu sync.Mutex
	// +checklocks:mu
	served []*serverConn
}

// serverConn is the server's end of a pipe, which Hang can stop.
type serverConn struct {
	net.Conn
	hung atomic.Bool
	held context.Context
}

func (c *serverConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.hung.Load() {
		<-c.held.Done()

		return 0, net.ErrClosed
	}

	return n, err
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.open.Done():
		return nil, net.ErrClosed
	}
}

func (l *listener) Close() error {
	l.close()

	return nil
}

func (*listener) Addr() net.Addr { return pipeAddr{} }

func (l *listener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	pipe, client := net.Pipe()
	server := &serverConn{Conn: pipe, held: l.held}

	l.mu.Lock()
	l.served = append(l.served, server)
	l.mu.Unlock()

	select {
	case l.conns <- server:
		return client, nil
	case <-l.open.Done():
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
