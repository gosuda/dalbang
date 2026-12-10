package http

import (
	nethttp "net/http"

	"gosuda.org/dalbang/internal/port"
)

type shareBotBody struct {
	Shared bool `json:"shared"`
}

func (h *handler) teamBotRoutes() []route {
	return []route{
		{nethttp.MethodPost, "/v1/bots/{id}/share", h.authenticated(h.shareBot)},
		{nethttp.MethodGet, "/v1/team/bots", h.authenticated(h.listTeamBots)},
		{nethttp.MethodPost, "/v1/team/bots/{id}/chat", h.authenticated(h.openTeamBotChat)},
		{nethttp.MethodGet, "/v1/team/skills", h.authenticated(h.listTeamSkills)},
	}
}

func (h *handler) shareBot(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in shareBotBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	b, err := h.app.ShareBot(r.Context(), p, port.BotID(r.PathValue("id")), in.Shared)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, botBody(b))
}

func (h *handler) listTeamBots(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	bots, err := h.app.ListTeamBots(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := botsBody{Bots: make([]botBody, len(bots))}
	for i, b := range bots {
		body.Bots[i] = botBody(b)
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) openTeamBotChat(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	chat, created, err := h.app.OpenTeamBotChat(r.Context(), p, port.BotID(r.PathValue("id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	status := nethttp.StatusOK
	if created {
		status = nethttp.StatusCreated
	}

	writeJSON(w, status, botBody(chat))
}

func (h *handler) listTeamSkills(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	skills, err := h.app.ListTeamSkills(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := skillsBody{Skills: make([]skillBody, len(skills))}
	for i, s := range skills {
		body.Skills[i] = skillOf(s, nil)
	}

	writeJSON(w, nethttp.StatusOK, body)
}
