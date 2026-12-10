package http

import (
	nethttp "net/http"

	"gosuda.org/dalbang/internal/port"
)

type (
	emailChangeBody struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}

	emailConfirmationBody struct {
		Token string `json:"token"`
	}

	confirmedEmailBody struct {
		Email string `json:"email"`
	}
)

func (h *handler) emailRoutes() []route {
	return []route{
		{nethttp.MethodPut, "/v1/me/email", h.authenticated(h.changeEmail)},
		{nethttp.MethodPost, "/v1/email-confirmations", h.authenticated(h.sendEmailConfirmation)},
		{nethttp.MethodPost, "/v1/email-confirmations/confirm", h.confirmEmail},
	}
}

func (h *handler) changeEmail(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in emailChangeBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	account, err := h.app.ChangeEmail(r.Context(), p, port.EmailChange(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, accountBodyOf(account))
}

func (h *handler) sendEmailConfirmation(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.SendEmailConfirmation(r.Context(), p); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

// confirmEmail needs no session: the token of the link is the credential, and
// the person who follows it may be on a device that holds none.
func (h *handler) confirmEmail(w nethttp.ResponseWriter, r *nethttp.Request) {
	var in emailConfirmationBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	email, err := h.app.ConfirmEmail(r.Context(), in.Token)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, confirmedEmailBody{Email: email})
}
