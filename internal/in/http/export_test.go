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

// Access is a route's row of routeAccess: who calls it, as anyone, key,
// socket, account, admin or team.
type Access struct {
	Who string
}

// RouteAccess returns routeAccess by method and path.
func RouteAccess() map[string]Access {
	names := map[audience]string{
		anyone: "anyone", keyHolder: "key", socketSession: "socket", ownAccount: "account", instanceAdmin: "admin", teamRole: "team",
	}

	out := make(map[string]Access, len(routeAccess))
	for key, a := range routeAccess {
		out[key] = Access{Who: names[a.who]}
	}

	return out
}

// ClientAddr is clientAddr.
var ClientAddr = clientAddr
