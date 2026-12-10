package http

import (
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func (h *handler) ssoRoutes() []route {
	return []route{
		{nethttp.MethodPut, "/v1/teams/{id}/sso", h.authenticated(h.setSSOProvider)},
		{nethttp.MethodDelete, "/v1/teams/{id}/sso", h.authenticated(h.removeSSOProvider)},
		{nethttp.MethodPost, "/v1/sso/start", h.startSSO},
		{nethttp.MethodPost, "/v1/sso/link", h.authenticated(h.startSSOLink)},
		{nethttp.MethodGet, "/v1/sso/callback", h.finishSSO},
		{nethttp.MethodPost, "/v1/sso/exchange", h.exchangeSSO},
	}
}

type (
	ssoProviderInputBody struct {
		Issuer       string `json:"issuer"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		EmailDomain  string `json:"email_domain"`
	}
	// ssoProviderBody never carries the client secret.
	ssoProviderBody struct {
		Team        port.TeamID `json:"team_id"`
		Issuer      string      `json:"issuer"`
		ClientID    string      `json:"client_id"`
		EmailDomain string      `json:"email_domain"`
		UpdatedAt   time.Time   `json:"updated_at"`
	}
	ssoStartBody struct {
		Email           string         `json:"email"`
		ClientChallenge string         `json:"client_challenge"`
		ReturnTo        port.SSOReturn `json:"return_to"`
	}
	ssoLinkBody struct {
		ClientChallenge string         `json:"client_challenge"`
		ReturnTo        port.SSOReturn `json:"return_to"`
	}
	ssoURLBody struct {
		URL string `json:"url"`
	}
	ssoExchangeBody struct {
		Code     string `json:"code"`
		Verifier string `json:"verifier"`
	}
)

func (h *handler) setSSOProvider(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := p.InstanceAdmin(); err != nil {
		h.writeError(w, r, err)

		return
	}

	var in ssoProviderInputBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	prov, err := h.app.SetSSOProvider(r.Context(), p, port.TeamID(r.PathValue("id")), port.SSOProviderInput(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, ssoProviderBody{
		Team: prov.Team, Issuer: prov.Issuer, ClientID: prov.ClientID, EmailDomain: prov.EmailDomain, UpdatedAt: prov.UpdatedAt,
	})
}

func (h *handler) removeSSOProvider(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.RemoveSSOProvider(r.Context(), p, port.TeamID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

func (h *handler) startSSO(w nethttp.ResponseWriter, r *nethttp.Request) {
	var in ssoStartBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	h.writeSSOURL(w, r)(h.app.StartSSO(r.Context(), port.SSOStart{
		Email: in.Email, ClientChallenge: in.ClientChallenge, ReturnTo: in.ReturnTo, Client: h.clientAddr(r),
	}))
}

func (h *handler) startSSOLink(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in ssoLinkBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	h.writeSSOURL(w, r)(h.app.StartSSOLink(r.Context(), p, port.SSOStart{ClientChallenge: in.ClientChallenge, ReturnTo: in.ReturnTo}))
}

// writeSSOURL answers with the provider's URL a start returned, or its
// error.
func (h *handler) writeSSOURL(w nethttp.ResponseWriter, r *nethttp.Request) func(string, error) {
	return func(u string, err error) {
		if err != nil {
			h.writeError(w, r, err)

			return
		}

		writeJSON(w, nethttp.StatusOK, ssoURLBody{URL: u})
	}
}

// finishSSO completes a sign-in from the provider's redirect, which carries
// no session, and sends the browser on to where the use case says, in
// success and failure alike; a server without single sign-on has nowhere
// to send it, and answers with the error. A redirect with the provider's error carries
// no code, which the use case reads as the provider's refusal.
func (h *handler) finishSSO(w nethttp.ResponseWriter, r *nethttp.Request) {
	q := r.URL.Query()

	code := q.Get("code")
	if q.Has("error") {
		code = ""
	}

	to, err := h.app.FinishSSO(r.Context(), q.Get("state"), code)

	switch {
	case to == "":
		h.writeError(w, r, err)

		return
	case err != nil:
		// errorBody logs a failure of the server's own with the request ID.
		_ = h.errorBody(r.Context(), err, w.Header().Get(requestIDHeader))
	}

	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Location", to)
	w.WriteHeader(nethttp.StatusSeeOther)
}

func (h *handler) exchangeSSO(w nethttp.ResponseWriter, r *nethttp.Request) {
	var in ssoExchangeBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	s, err := h.app.ExchangeSSO(r.Context(), in.Code, in.Verifier)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, sessionBody(s))
}
