package http

import (
	"encoding/json"
	nethttp "net/http"
	"strconv"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// defaultAuditLimit is how many events one read of a team's audit log
// returns when the request names no limit.
const defaultAuditLimit = 50

type (
	teamInputBody struct {
		Name  string         `json:"name"`
		Owner port.AccountID `json:"owner_id"`
	}

	teamSummaryBody struct {
		ID             port.TeamID `json:"id"`
		Name           string      `json:"name"`
		HasSSOProvider bool        `json:"has_sso_provider"`
	}

	teamListBody struct {
		Teams []teamSummaryBody `json:"teams"`
	}

	teamPolicyBody struct {
		Name   string          `json:"name"`
		Policy port.TeamPolicy `json:"policy"`
	}

	memberRoleBody struct {
		Role port.TeamRole `json:"role"`
	}

	joinTeamBody struct {
		Code string `json:"code"`
	}

	teamBody struct {
		ID        port.TeamID     `json:"id"`
		Name      string          `json:"name"`
		Policy    port.TeamPolicy `json:"policy"`
		CreatedAt time.Time       `json:"created_at"`
	}

	memberBody struct {
		Account port.AccountID `json:"account_id"`
		Email   string         `json:"email,omitempty"`
		Name    string         `json:"name,omitempty"`
		Role    port.TeamRole  `json:"role"`
		Since   time.Time      `json:"since"`
	}

	myTeamBody struct {
		Team       teamBody   `json:"team"`
		Membership memberBody `json:"membership"`
	}

	membersBody struct {
		Members []memberBody `json:"members"`
	}

	auditEventBody struct {
		Seq     int64           `json:"seq"`
		Kind    port.EventKind  `json:"kind"`
		Time    time.Time       `json:"time"`
		Actor   string          `json:"actor"`
		Payload json.RawMessage `json:"payload"`
	}

	auditBody struct {
		Events []auditEventBody `json:"events"`
	}
)

func (h *handler) teamRoutes() []route {
	return []route{
		{nethttp.MethodPost, "/v1/teams", h.authenticated(h.createTeam)},
		{nethttp.MethodGet, "/v1/teams", h.authenticated(h.listTeams)},
		{nethttp.MethodGet, "/v1/team", h.authenticated(h.myTeam)},
		{nethttp.MethodPut, "/v1/teams/{id}/policy", h.authenticated(h.setTeamPolicy)},
		{nethttp.MethodGet, "/v1/teams/{id}/members", h.authenticated(h.listMembers)},
		{nethttp.MethodPut, "/v1/teams/{id}/members/{account_id}", h.authenticated(h.setMemberRole)},
		{nethttp.MethodDelete, "/v1/teams/{id}/members/{account_id}", h.authenticated(h.removeMember)},
		{nethttp.MethodPost, "/v1/teams/join", h.authenticated(h.joinTeam)},
		{nethttp.MethodGet, "/v1/teams/{id}/audit", h.authenticated(h.teamAudit)},
	}
}

// teamOut writes the policy's rules as a list, empty for none, as the API
// writes every list.
func teamOut(t port.Team) teamBody {
	if t.Policy.Network.Rules == nil {
		t.Policy.Network.Rules = []port.NetworkRule{}
	}

	return teamBody{ID: t.ID, Name: t.Name, Policy: t.Policy, CreatedAt: t.CreatedAt}
}

// membershipOut is m as a member answer shows it, without the account's
// email and name, which only a member list carries.
func membershipOut(m port.Membership) memberBody {
	return memberBody{Account: m.Account, Role: m.Role, Since: m.Since}
}

func memberOut(m port.Member) memberBody {
	body := membershipOut(m.Membership)
	body.Email, body.Name = m.Email, m.Name

	return body
}

func (h *handler) createTeam(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := p.InstanceAdmin(); err != nil {
		h.writeError(w, r, err)

		return
	}

	var in teamInputBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	t, err := h.app.CreateTeam(r.Context(), p, port.TeamInput(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, teamOut(t))
}

func (h *handler) listTeams(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	teams, err := h.app.ListTeams(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := teamListBody{Teams: make([]teamSummaryBody, len(teams))}
	for i, t := range teams {
		body.Teams[i] = teamSummaryBody(t)
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) myTeam(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	t, m, err := h.app.MyTeam(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	membership := membershipOut(m)
	membership.Email, membership.Name = p.Account.Email, p.Account.Name

	writeJSON(w, nethttp.StatusOK, myTeamBody{Team: teamOut(t), Membership: membership})
}

func (h *handler) setTeamPolicy(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in teamPolicyBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	t, err := h.app.SetTeamPolicy(r.Context(), p, port.Team{ID: port.TeamID(r.PathValue("id")), Name: in.Name, Policy: in.Policy})
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, teamOut(t))
}

func (h *handler) listMembers(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	members, err := h.app.ListMembers(r.Context(), p, port.TeamID(r.PathValue("id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := membersBody{Members: make([]memberBody, len(members))}
	for i, m := range members {
		body.Members[i] = memberOut(m)
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) setMemberRole(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in memberRoleBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	m, err := h.app.SetMemberRole(r.Context(), p, port.Membership{
		Team: port.TeamID(r.PathValue("id")), Account: port.AccountID(r.PathValue("account_id")), Role: in.Role,
	})
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, memberOut(m))
}

func (h *handler) removeMember(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	err := h.app.RemoveMember(r.Context(), p, port.TeamID(r.PathValue("id")), port.AccountID(r.PathValue("account_id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

func (h *handler) joinTeam(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in joinTeamBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	m, err := h.app.JoinTeam(r.Context(), p, in.Code)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := membershipOut(m)
	body.Email, body.Name = p.Account.Email, p.Account.Name

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) teamAudit(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	after, err := queryInt(r, "after", 0)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	limit, err := queryInt(r, "limit", defaultAuditLimit)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	events, err := h.app.TeamAudit(r.Context(), p, port.AuditQuery{Team: port.TeamID(r.PathValue("id")), After: int64(after), Limit: limit})
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := auditBody{Events: make([]auditEventBody, len(events))}
	for i, e := range events {
		body.Events[i] = auditEventBody{Seq: e.Seq, Kind: e.Kind, Time: e.Time, Actor: e.Actor, Payload: e.Payload}
	}

	writeJSON(w, nethttp.StatusOK, body)
}

// queryInt reads the one whole number the query names as field, or def when
// it names none.
func queryInt(r *nethttp.Request, field string, def int) (int, error) {
	raw := r.URL.Query()[field]
	if len(raw) == 0 {
		return def, nil
	}

	n, err := strconv.Atoi(raw[0])
	if err != nil || len(raw) > 1 {
		return 0, &port.InvalidError{Field: field, Reason: "must be one whole number"}
	}

	return n, nil
}
