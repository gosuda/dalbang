package http

import (
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func (h *handler) memoryRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/v1/bots/{id}/memory", h.authenticated(h.listMemory)},
		{nethttp.MethodPut, "/v1/memory/{id}", h.authenticated(h.editMemoryEntry)},
		{nethttp.MethodPost, "/v1/memory/{id}/decision", h.authenticated(h.decideMemoryEntry)},
		{nethttp.MethodDelete, "/v1/memory/{id}", h.authenticated(h.deleteMemoryEntry)},
	}
}

// The memory bodies have the fields of their port types in the same order,
// as contract.go's do.
type (
	memoryInputBody struct {
		Kind port.MemoryKind `json:"kind"`
		Text string          `json:"text"`
	}

	memoryVerdictBody struct {
		Verdict string `json:"verdict"`
	}

	memoryEntryBody struct {
		ID         port.MemoryEntryID `json:"id"`
		Bot        port.BotID         `json:"bot_id"`
		Kind       port.MemoryKind    `json:"kind"`
		Text       string             `json:"text"`
		Source     port.MemorySource  `json:"source"`
		ProposedBy port.AccountID     `json:"proposed_by"`
		State      port.MemoryState   `json:"state"`
		Untrusted  bool               `json:"untrusted,omitempty"`
		CreatedAt  time.Time          `json:"created_at"`
		UpdatedAt  time.Time          `json:"updated_at"`
	}

	memoryBody struct {
		Entries []memoryEntryBody `json:"entries"`
	}
)

// approves reads a verdict of the wire as DecideMemoryEntry takes it.
func (b memoryVerdictBody) approves() (bool, error) {
	switch b.Verdict {
	case "approve":
		return true, nil
	case "reject":
		return false, nil
	default:
		return false, &port.InvalidError{Field: "verdict", Reason: "must be approve or reject"}
	}
}

func (h *handler) listMemory(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	entries, err := h.app.ListMemory(r.Context(), p, port.BotID(r.PathValue("id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := memoryBody{Entries: make([]memoryEntryBody, 0, len(entries))}
	for _, e := range entries {
		body.Entries = append(body.Entries, memoryEntryBody(e))
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) editMemoryEntry(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in memoryInputBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	e, err := h.app.EditMemoryEntry(r.Context(), p, port.MemoryEntryID(r.PathValue("id")), port.MemoryInput(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, memoryEntryBody(e))
}

func (h *handler) decideMemoryEntry(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in memoryVerdictBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	approve, err := in.approves()
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	e, err := h.app.DecideMemoryEntry(r.Context(), p, port.MemoryEntryID(r.PathValue("id")), approve)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, memoryEntryBody(e))
}

func (h *handler) deleteMemoryEntry(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.DeleteMemoryEntry(r.Context(), p, port.MemoryEntryID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}
