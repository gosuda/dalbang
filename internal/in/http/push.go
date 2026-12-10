package http

import (
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

type (
	// pushSubscriptionRequestBody is a browser's PushSubscription.toJSON()
	// without its expirationTime.
	pushSubscriptionRequestBody struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256DH string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	}

	pushSubscriptionBody struct {
		ID        port.PushSubscriptionID `json:"id"`
		CreatedAt time.Time               `json:"created_at"`
	}
)

func (h *handler) pushRoutes() []route {
	return []route{
		{nethttp.MethodPost, "/v1/push-subscriptions", h.authenticated(h.subscribePush)},
		{nethttp.MethodDelete, "/v1/push-subscriptions/{id}", h.authenticated(h.unsubscribePush)},
	}
}

func (h *handler) subscribePush(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in pushSubscriptionRequestBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	sub, err := h.app.SubscribePush(r.Context(), p, port.PushSubscriptionInput{Endpoint: in.Endpoint, P256DH: in.Keys.P256DH, Auth: in.Keys.Auth})
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, pushSubscriptionBody{ID: sub.ID, CreatedAt: sub.CreatedAt})
}

func (h *handler) unsubscribePush(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.UnsubscribePush(r.Context(), p, port.PushSubscriptionID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}
