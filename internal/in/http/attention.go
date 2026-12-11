package http

import (
	nethttp "net/http"

	"gosuda.org/dalbang/internal/port"
)

func (h *handler) attentionRoutes() []route {
	return []route{
		{nethttp.MethodPost, "/v1/attentions/{id}/acknowledge", h.authenticated(h.acknowledgeAttention)},
	}
}

func (h *handler) acknowledgeAttention(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.AcknowledgeAttention(r.Context(), p, port.AttentionID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}
