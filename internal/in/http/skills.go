package http

import (
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// maxSkillBodyBytes caps the body of a skill route, which holds a skill's
// instructions and up to 16 files of 256 KiB, escaped as JSON.
const maxSkillBodyBytes = 8 << 20

type (
	skillFileInputBody struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}

	skillInputBody struct {
		Name         port.SkillName       `json:"name"`
		Description  string               `json:"description"`
		Instructions string               `json:"instructions"`
		Files        []skillFileInputBody `json:"files"`
	}

	publishSkillBody struct {
		Team port.TeamID `json:"team_id"`
	}

	// skillFileBody is a file of a skill; Content is set only where a
	// skill is read whole, and may be empty there.
	skillFileBody struct {
		Path    string  `json:"path"`
		Bytes   int64   `json:"bytes"`
		Content *string `json:"content,omitempty"`
	}

	skillBody struct {
		ID           port.SkillID    `json:"id"`
		Name         port.SkillName  `json:"name"`
		Description  string          `json:"description"`
		Instructions string          `json:"instructions"`
		Files        []skillFileBody `json:"files"`
		Team         port.TeamID     `json:"team_id,omitempty"`
		CreatedAt    time.Time       `json:"created_at"`
		UpdatedAt    time.Time       `json:"updated_at"`
	}

	skillsBody struct {
		Skills []skillBody `json:"skills"`
	}
)

func (h *handler) skillRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/v1/skills", h.authenticated(h.listSkills)},
		{nethttp.MethodPost, "/v1/skills", h.authenticated(h.createSkill)},
		{nethttp.MethodGet, "/v1/skills/{id}", h.authenticated(h.readSkill)},
		{nethttp.MethodPut, "/v1/skills/{id}", h.authenticated(h.updateSkill)},
		{nethttp.MethodDelete, "/v1/skills/{id}", h.authenticated(h.deleteSkill)},
		{nethttp.MethodPost, "/v1/skills/{id}/publish", h.authenticated(h.publishSkill)},
	}
}

// skillOf is s as answers show it, each file with its text from contents
// when contents is not nil.
func skillOf(s port.Skill, contents []port.SkillFileInput) skillBody {
	files := make([]skillFileBody, len(s.Files))
	for i, f := range s.Files {
		files[i] = skillFileBody{Path: f.Path, Bytes: f.Bytes}
		if contents != nil {
			files[i].Content = &contents[i].Content
		}
	}

	return skillBody{
		ID: s.ID, Name: s.Name, Description: s.Description, Instructions: s.Instructions, Files: files,
		Team: s.Team, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}
}

// readSkillInput decodes a skill input body of at most maxSkillBodyBytes.
func readSkillInput(w nethttp.ResponseWriter, r *nethttp.Request) (port.SkillInput, error) {
	var in skillInputBody
	if err := readJSONUpTo(w, r, &in, maxSkillBodyBytes); err != nil {
		return port.SkillInput{}, err
	}

	files := make([]port.SkillFileInput, len(in.Files))
	for i, f := range in.Files {
		files[i] = port.SkillFileInput(f)
	}

	return port.SkillInput{Name: in.Name, Description: in.Description, Instructions: in.Instructions, Files: files}, nil
}

func (h *handler) listSkills(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	skills, err := h.app.ListSkills(r.Context(), p)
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

func (h *handler) readSkill(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	s, files, err := h.app.ReadSkill(r.Context(), p, port.SkillID(r.PathValue("id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, skillOf(s, files))
}

func (h *handler) createSkill(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	in, err := readSkillInput(w, r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	s, err := h.app.CreateSkill(r.Context(), p, in)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, skillOf(s, nil))
}

func (h *handler) updateSkill(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	in, err := readSkillInput(w, r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	s, err := h.app.UpdateSkill(r.Context(), p, port.SkillID(r.PathValue("id")), in)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, skillOf(s, nil))
}

func (h *handler) deleteSkill(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.DeleteSkill(r.Context(), p, port.SkillID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

func (h *handler) publishSkill(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in publishSkillBody
	if err := readJSONUpTo(w, r, &in, maxSkillBodyBytes); err != nil {
		h.writeError(w, r, err)

		return
	}

	s, err := h.app.PublishSkill(r.Context(), p, port.SkillID(r.PathValue("id")), in.Team)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, skillOf(s, nil))
}
