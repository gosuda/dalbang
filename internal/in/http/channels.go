package http

import (
	"context"
	"errors"
	"io"
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// maxActivityBody caps a Bot Framework activity: a message's text is at
// most 28 KB in Teams, and the rest of an activity is far smaller.
const maxActivityBody = 256 << 10

// The channels' bodies. A spec is one object whose kind says which of its
// fields it has.
type (
	channelSpecBody struct {
		Kind             port.ChannelKind `json:"kind"`
		AppTokenItem     port.VaultItemID `json:"app_token_item,omitempty"`
		BotTokenItem     port.VaultItemID `json:"bot_token_item,omitempty"`
		AppID            string           `json:"app_id,omitempty"`
		TenantID         string           `json:"tenant_id,omitempty"`
		ClientSecretItem port.VaultItemID `json:"client_secret_item,omitempty"`
		LoginItem        port.VaultItemID `json:"login_item,omitempty"`
		Address          string           `json:"address,omitempty"`
		IMAPHost         string           `json:"imap_host,omitempty"`
		IMAPPort         int              `json:"imap_port,omitempty"`
		SMTPHost         string           `json:"smtp_host,omitempty"`
		SMTPPort         int              `json:"smtp_port,omitempty"`
		Folder           string           `json:"folder,omitempty"`
		UserID           string           `json:"user_id,omitempty"`
		Username         string           `json:"username,omitempty"`
	}

	channelInputBody struct {
		Spec    channelSpecBody `json:"spec"`
		Enabled bool            `json:"enabled"`
	}

	channelBody struct {
		ID        port.ChannelID      `json:"id"`
		Bot       port.BotID          `json:"bot_id"`
		Spec      channelSpecBody     `json:"spec"`
		Enabled   bool                `json:"enabled"`
		State     port.ChannelState   `json:"state"`
		Problem   port.ChannelProblem `json:"problem,omitempty"`
		CreatedAt time.Time           `json:"created_at"`
		UpdatedAt time.Time           `json:"updated_at"`
	}

	channelsBody struct {
		Channels []channelBody `json:"channels"`
	}

	xLinkBody struct {
		SignInURL string `json:"sign_in_url"`
	}

	// xHandoffBody is port.XHandoff: the secret is the one the landing page
	// gave the browser.
	xHandoffBody struct {
		State  string      `json:"state"`
		Secret port.Secret `json:"handoff"`
	}
)

func (h *handler) channelRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/v1/channels", h.authenticated(h.listChannels)},
		{nethttp.MethodPost, "/v1/bots/{id}/channels", h.authenticated(h.createChannel)},
		{nethttp.MethodPut, "/v1/channels/{id}", h.authenticated(h.updateChannel)},
		{nethttp.MethodDelete, "/v1/channels/{id}", h.authenticated(h.deleteChannel)},
		{nethttp.MethodPost, "/v1/channels/{id}/test", h.authenticated(h.testChannel)},
		{nethttp.MethodPost, "/v1/channels/{id}/teams/activities", h.receiveTeamsActivity},
		{nethttp.MethodPost, "/v1/bots/{id}/x-link", h.authenticated(h.startXLink)},
		{nethttp.MethodGet, "/v1/x/oauth/callback", h.landXLink},
		{nethttp.MethodPost, "/v1/x/oauth/finish", h.authenticated(h.finishXLink)},
	}
}

// spec returns the spec b describes, nil for an unknown kind, which
// ChannelInput.Validate refuses. A field of another kind than b's is
// invalid.
func (b channelSpecBody) spec() (port.ChannelSpec, error) {
	var spec port.ChannelSpec

	switch b.Kind {
	case port.ChannelSlack:
		spec = port.SlackChannel{AppToken: b.AppTokenItem, BotToken: b.BotTokenItem}
	case port.ChannelTeams:
		spec = port.TeamsChannel{AppID: b.AppID, TenantID: b.TenantID, ClientSecret: b.ClientSecretItem}
	case port.ChannelMailbox:
		spec = port.MailboxChannel{
			Login: b.LoginItem, Address: b.Address, IMAPHost: b.IMAPHost, IMAPPort: b.IMAPPort, SMTPHost: b.SMTPHost, SMTPPort: b.SMTPPort, Folder: b.Folder,
		}
	case port.ChannelX:
		spec = port.XChannel{UserID: b.UserID, Username: b.Username}
	default:
		return nil, nil
	}

	if specBodyOf(spec) != b {
		return nil, &port.InvalidError{Field: "spec.kind", Reason: "must be the kind of every field the spec holds"}
	}

	return spec, nil
}

func specBodyOf(spec port.ChannelSpec) channelSpecBody {
	b := channelSpecBody{Kind: spec.Kind()}

	switch s := spec.(type) {
	case port.SlackChannel:
		b.AppTokenItem, b.BotTokenItem = s.AppToken, s.BotToken
	case port.TeamsChannel:
		b.AppID, b.TenantID, b.ClientSecretItem = s.AppID, s.TenantID, s.ClientSecret
	case port.MailboxChannel:
		b.LoginItem, b.Address, b.Folder = s.Login, s.Address, s.Folder
		b.IMAPHost, b.IMAPPort, b.SMTPHost, b.SMTPPort = s.IMAPHost, s.IMAPPort, s.SMTPHost, s.SMTPPort
	case port.XChannel:
		b.UserID, b.Username = s.UserID, s.Username
	}

	return b
}

func channelOf(c port.Channel) channelBody {
	return channelBody{
		ID: c.ID, Bot: c.Bot, Spec: specBodyOf(c.Spec), Enabled: c.Enabled, State: c.State, Problem: c.Problem,
		CreatedAt: c.CreatedAt.UTC(), UpdatedAt: c.UpdatedAt.UTC(),
	}
}

func readChannelInput(w nethttp.ResponseWriter, r *nethttp.Request) (port.ChannelInput, error) {
	var body channelInputBody
	if err := readJSON(w, r, &body); err != nil {
		return port.ChannelInput{}, err
	}

	spec, err := body.Spec.spec()

	return port.ChannelInput{Spec: spec, Enabled: body.Enabled}, err
}

func (h *handler) listChannels(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	channels, err := h.app.ListChannels(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := channelsBody{Channels: make([]channelBody, 0, len(channels))}
	for _, c := range channels {
		body.Channels = append(body.Channels, channelOf(c))
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) createChannel(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	in, err := readChannelInput(w, r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	c, err := h.app.CreateChannel(r.Context(), p, port.BotID(r.PathValue("id")), in)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, channelOf(c))
}

func (h *handler) updateChannel(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	in, err := readChannelInput(w, r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	c, err := h.app.UpdateChannel(r.Context(), p, port.ChannelID(r.PathValue("id")), in)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, channelOf(c))
}

func (h *handler) deleteChannel(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.DeleteChannel(r.Context(), p, port.ChannelID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

func (h *handler) testChannel(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	c, err := h.app.TestChannel(r.Context(), p, port.ChannelID(r.PathValue("id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, channelOf(c))
}

// receiveTeamsActivity takes an activity Bot Framework posts. It carries no
// session: the use case verifies its Authorization header.
func (h *handler) receiveTeamsActivity(w nethttp.ResponseWriter, r *nethttp.Request) {
	body, err := io.ReadAll(nethttp.MaxBytesReader(w, r.Body, maxActivityBody))
	if err != nil {
		if _, tooBig := errors.AsType[*nethttp.MaxBytesError](err); tooBig {
			err = &port.InvalidError{Field: "body", Reason: "must be at most 256 KiB"}
		}

		h.writeError(w, r, err)

		return
	}

	err = h.app.ReceiveTeamsActivity(r.Context(), port.ChannelID(r.PathValue("id")), r.Header.Get("Authorization"), body)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusOK)
}

// startXLink starts a link, whose return_to query parameter says how its
// redirect hands it back.
func (h *handler) startXLink(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	ret, err := returnParam(r, port.XReturnWeb)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	signIn, err := h.app.StartXLink(r.Context(), p, port.BotID(r.PathValue("id")), ret)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, xLinkBody{SignInURL: signIn})
}

// landXLink answers X's redirect of an X link, as landRedirect says: it
// links nothing.
func (h *handler) landXLink(w nethttp.ResponseWriter, r *nethttp.Request) {
	h.landRedirect(w, r, xLanding, func(ctx context.Context, state string, code port.Secret) (port.Secret, bool, error) {
		handoff, ret, err := h.app.LandXLink(ctx, state, code)

		return handoff.Secret, ret == port.XReturnApp, err
	})
}

// finishXLink completes a landed link with the handoff that the landing
// page gave the browser, which a signed-in client of the same device took
// over.
func (h *handler) finishXLink(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in xHandoffBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	c, err := h.app.FinishXLink(r.Context(), p, port.XHandoff(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, channelOf(c))
}
