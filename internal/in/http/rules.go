package http

import (
	nethttp "net/http"

	"gosuda.org/dalbang/internal/port"
)

func (h *handler) listRules(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	rules, err := h.app.ListRules(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := rulesBody{Rules: make([]ruleBody, 0, len(rules))}
	for _, rule := range rules {
		body.Rules = append(body.Rules, ruleBody(rule))
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) createRule(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in ruleInputBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	rule, err := h.app.CreateRule(r.Context(), p, port.RuleInput(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, ruleBody(rule))
}

func (h *handler) updateRule(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in ruleInputBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	rule, err := h.app.UpdateRule(r.Context(), p, port.RuleID(r.PathValue("id")), port.RuleInput(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, ruleBody(rule))
}

func (h *handler) deleteRule(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.DeleteRule(r.Context(), p, port.RuleID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}
