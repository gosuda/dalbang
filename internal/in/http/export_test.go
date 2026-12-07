package http

import (
	"context"
	"net"
	"net/netip"
)

// ListenResolving is Listen with lookup in place of the system resolver.
func ListenResolving(ctx context.Context, cfg Config, lookup func(ctx context.Context, network, host string) ([]netip.Addr, error)) (*Listeners, error) {
	return listen(ctx, cfg, lookup)
}

// APIAddr is the address the API listener is bound to.
func (ls *Listeners) APIAddr() net.Addr { return ls.api.Addr() }
