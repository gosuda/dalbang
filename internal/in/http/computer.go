package http

import (
	"context"
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// computerWait bounds how long a request waits for its computer. A first
// wake provisions volumes and pulls the desktop image, which outlasts the
// server's 30 s write timeout, and a status read can wait behind a change
// under way. The change runs to its end even when the wait does not, and
// GET /v1/computer shows how far it got.
const computerWait = 10 * time.Minute

func (h *handler) computerRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/v1/computer", h.authenticated(h.computer(h.lifecycle.ComputerStatus))},
		{nethttp.MethodPost, "/v1/computer/wake", h.authenticated(h.computer(h.lifecycle.WakeComputer))},
		{nethttp.MethodPost, "/v1/computer/hibernate", h.authenticated(h.computer(h.lifecycle.HibernateComputer))},
		{nethttp.MethodPost, "/v1/computer/reset", h.authenticated(h.computer(h.lifecycle.ResetComputer))},
		{nethttp.MethodPost, "/v1/computer/recover", h.authenticated(h.computer(h.lifecycle.RecoverComputer))},
		{nethttp.MethodGet, "/v1/computer/screen", h.viewScreen},
	}
}

// computer answers with the status that use returns for the caller's
// computer.
func (h *handler) computer(
	use func(context.Context, port.Principal) (port.ComputerStatus, error),
) func(nethttp.ResponseWriter, *nethttp.Request, port.Principal) {
	return func(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
		waitLonger(w, computerWait)

		s, err := use(r.Context(), p)
		if err != nil {
			h.writeError(w, r, err)

			return
		}

		writeJSON(w, nethttp.StatusOK, computerStatusBody(s))
	}
}

// waitLonger moves the write deadline to d from now, so the server's write
// timeout does not cut the answer off. A writer that cannot move it, such as
// a test's recorder, has none to move.
func waitLonger(w nethttp.ResponseWriter, d time.Duration) {
	_ = nethttp.NewResponseController(w).SetWriteDeadline(time.Now().Add(d))
}
