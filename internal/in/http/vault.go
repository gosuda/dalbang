package http

import (
	nethttp "net/http"

	"gosuda.org/dalbang/internal/port"
)

// The vault's bodies. Values only come in: port.VaultItem, the one answer,
// has no field that could hold one, and port.Secret refuses to be encoded.
type (
	vaultInputBody struct {
		Name     port.VaultItemName `json:"name"`
		Kind     port.VaultItemKind `json:"kind"`
		Origins  []port.Origin      `json:"origins"`
		Username string             `json:"username"`
		EnvName  string             `json:"env_name"`
		Values   port.VaultValues   `json:"values"`
	}

	secureFormAnswerBody struct {
		Username string           `json:"username"`
		Values   port.VaultValues `json:"values"`
		Save     bool             `json:"save"`
	}

	vaultItemsBody struct {
		Items []port.VaultItem `json:"items"`
	}
)

func (h *handler) vaultRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/v1/vault/items", h.authenticated(h.listVaultItems)},
		{nethttp.MethodPost, "/v1/vault/items", h.authenticated(h.createVaultItem)},
		{nethttp.MethodPut, "/v1/vault/items/{id}", h.authenticated(h.updateVaultItem)},
		{nethttp.MethodDelete, "/v1/vault/items/{id}", h.authenticated(h.deleteVaultItem)},
		{nethttp.MethodPost, "/v1/secure-forms/{id}/answer", h.authenticated(h.answerSecureForm)},
		{nethttp.MethodPost, "/v1/secure-forms/{id}/decline", h.authenticated(h.declineSecureForm)},
	}
}

func (h *handler) listVaultItems(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	items, err := h.app.ListVaultItems(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	if items == nil {
		items = []port.VaultItem{}
	}

	writeJSON(w, nethttp.StatusOK, vaultItemsBody{Items: items})
}

func (h *handler) createVaultItem(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in vaultInputBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	item, err := h.app.CreateVaultItem(r.Context(), p, port.VaultItemInput(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, item)
}

func (h *handler) updateVaultItem(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in vaultInputBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	item, err := h.app.UpdateVaultItem(r.Context(), p, port.VaultItemID(r.PathValue("id")), port.VaultItemInput(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, item)
}

func (h *handler) deleteVaultItem(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.DeleteVaultItem(r.Context(), p, port.VaultItemID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

func (h *handler) answerSecureForm(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in secureFormAnswerBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	item, err := h.app.AnswerSecureForm(r.Context(), p, port.SecureFormID(r.PathValue("id")), port.SecureFormAnswer(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, item)
}

func (h *handler) declineSecureForm(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.DeclineSecureForm(r.Context(), p, port.SecureFormID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}
