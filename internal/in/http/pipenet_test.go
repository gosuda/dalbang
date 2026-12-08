package http_test

import (
	"context"
	"log/slog"
	"net"
	nethttp "net/http"
	"sync"

	"gosuda.org/dalbang/internal/in/http"
)

// pipeListener is an in-memory network of net.Pipe connections. A synctest
// bubble counts a wait on a pipe as durable, which a wait on a socket is
// not, so the bubble's clock moves past the server's timeouts at once.
type pipeListener struct {
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })

	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	server, client := net.Pipe()

	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// serveOnPipes serves h with the server settings of Serve on an in-memory
// network, and returns a client of it and a function that stops both. Call
// it inside a synctest bubble.
func serveOnPipes(h nethttp.Handler) (*nethttp.Client, func()) {
	l := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	srv := http.NewServer(h, slog.New(slog.DiscardHandler))
	transport := &nethttp.Transport{DialContext: l.dial}

	var wg sync.WaitGroup

	wg.Go(func() { _ = srv.Serve(l) })

	return &nethttp.Client{Transport: transport}, func() {
		transport.CloseIdleConnections()
		_ = srv.Close()
		wg.Wait()
	}
}
