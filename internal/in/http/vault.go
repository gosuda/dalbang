package http

import (
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// The vault's bodies. Values only come in: vaultItemBody, the one answer,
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

	vaultItemBody struct {
		ID        port.VaultItemID   `json:"id"`
		Name      port.VaultItemName `json:"name"`
		Kind      port.VaultItemKind `json:"kind"`
		Origins   []port.Origin      `json:"origins,omitempty"`
		Username  string             `json:"username,omitempty"`
		CardLast4 string             `json:"card_last4,omitempty"`
		EnvName   string             `json:"env_name,omitempty"`
		CreatedAt time.Time          `json:"created_at"`
		UpdatedAt time.Time          `json:"updated_at"`
	}

	vaultItemsBody struct {
		Items []vaultItemBody `json:"items"`
	}
)

func itemBody(item port.VaultItem) vaultItemBody {
	return vaultItemBody{
		ID: item.ID, Name: item.Name, Kind: item.Kind, Origins: item.Origins, Username: item.Username,
		CardLast4: item.CardLast4, EnvName: item.EnvName, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt,
	}
}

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

	body := vaultItemsBody{Items: make([]vaultItemBody, 0, len(items))}
	for _, item := range items {
		body.Items = append(body.Items, itemBody(item))
	}

	writeJSON(w, nethttp.StatusOK, body)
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

	writeJSON(w, nethttp.StatusCreated, itemBody(item))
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

	writeJSON(w, nethttp.StatusOK, itemBody(item))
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

	writeJSON(w, nethttp.StatusCreated, itemBody(item))
}

func (h *handler) declineSecureForm(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.DeclineSecureForm(r.Context(), p, port.SecureFormID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}
