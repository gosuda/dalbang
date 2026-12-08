package http

import (
	"context"
	"log/slog"
	"net"
	nethttp "net/http"
	"net/netip"
)

// ListenResolving is Listen with lookup in place of the system resolver.
func ListenResolving(ctx context.Context, cfg Config, lookup func(ctx context.Context, network, host string) ([]netip.Addr, error)) (*Listeners, error) {
	return listen(ctx, cfg, lookup)
}

// APIAddr is the address the API listener is bound to.
func (ls *Listeners) APIAddr() net.Addr { return ls.api.Addr() }

// NewServer is the server that Serve runs handler with, timeouts included.
func NewServer(handler nethttp.Handler, logger *slog.Logger) *nethttp.Server {
	return newServer(handler, logger)
}
