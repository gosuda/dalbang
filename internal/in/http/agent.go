package http

import (
	"bytes"
	"context"
	"encoding/json"
	nethttp "net/http"
	"strconv"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// maxEventsMessageBytes admits the auth message, the only one a client
// sends on an events socket.
const maxEventsMessageBytes = 4 << 10

// imageCacheControl lets a client keep an image for a year: a ref names the
// same bytes forever. private keeps shared caches from serving one account's
// image to another.
const imageCacheControl = "private, max-age=31536000, immutable"

type eventFrame struct {
	Type        string          `json:"type"`
	Seq         int64           `json:"seq"`
	ID          port.EventID    `json:"id"`
	Kind        port.EventKind  `json:"kind"`
	KindVersion int             `json:"kind_version"`
	Time        time.Time       `json:"time"`
	Payload     json.RawMessage `json:"payload"`
}

func (h *handler) agentRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/v1/models", h.authenticated(h.listModels)},
		{nethttp.MethodGet, "/v1/bots", h.authenticated(h.listBots)},
		{nethttp.MethodPost, "/v1/bots", h.authenticated(h.createBot)},
		{nethttp.MethodPut, "/v1/bots/{id}", h.authenticated(h.updateBot)},
		{nethttp.MethodPost, "/v1/bots/{id}/archive", h.authenticated(h.archiveBot)},
		{nethttp.MethodPost, "/v1/bots/{id}/messages", h.authenticated(h.postMessage)},
		{nethttp.MethodGet, "/v1/bots/{id}/events", h.watchBot},
		{nethttp.MethodPost, "/v1/tasks/{id}/stop", h.authenticated(h.stopTask)},
		{nethttp.MethodPost, "/v1/approvals/{id}/decision", h.authenticated(h.decideApproval)},
		{nethttp.MethodGet, "/v1/rules", h.authenticated(h.listRules)},
		{nethttp.MethodPost, "/v1/rules", h.authenticated(h.createRule)},
		{nethttp.MethodPut, "/v1/rules/{id}", h.authenticated(h.updateRule)},
		{nethttp.MethodDelete, "/v1/rules/{id}", h.authenticated(h.deleteRule)},
		{nethttp.MethodGet, "/v1/images/{ref}", h.authenticated(h.image)},
	}
}

func (h *handler) listModels(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	offers, err := h.app.ListModels(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := modelsBody{Models: make([]modelOfferBody, 0, len(offers))}
	for _, o := range offers {
		body.Models = append(body.Models, modelOfferBody{
			Model:      o.Model,
			ImageInput: o.ImageInput,
			Computer:   o.Computer,
			Search:     searchBody(o.Search),
		})
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) listBots(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	bots, err := h.app.ListBots(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := botsBody{Bots: make([]botBody, 0, len(bots))}
	for _, b := range bots {
		body.Bots = append(body.Bots, botBody(b))
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) createBot(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in botSettingsBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	b, err := h.app.CreateBot(r.Context(), p, port.BotSettings(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, botBody(b))
}

func (h *handler) updateBot(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in botSettingsBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	b, err := h.app.UpdateBot(r.Context(), p, port.BotID(r.PathValue("id")), port.BotSettings(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, botBody(b))
}

func (h *handler) archiveBot(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	b, err := h.app.ArchiveBot(r.Context(), p, port.BotID(r.PathValue("id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, botBody(b))
}

func (h *handler) postMessage(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in chatMessageBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	task, err := h.app.PostMessage(r.Context(), p, port.BotID(r.PathValue("id")), port.ChatMessage(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, postedBody{Task: task})
}

func (h *handler) stopTask(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.StopTask(r.Context(), p, port.TaskID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

func (h *handler) decideApproval(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in decisionBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	err := h.app.DecideApproval(r.Context(), p, port.ApprovalID(r.PathValue("id")), port.ApprovalDecision(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

// image answers with a PNG image of the caller's bots, with the byte ranges
// ServeContent serves.
func (h *handler) image(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	data, err := h.app.Image(r.Context(), p, port.BlobRef(r.PathValue("ref")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	header := w.Header()
	header.Set("Content-Type", "image/png")
	header.Set("Cache-Control", imageCacheControl)
	header.Set("X-Content-Type-Options", "nosniff")

	nethttp.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

// watchBot serves GET /v1/bots/{id}/events: the events of the caller's bot,
// live, over a WebSocket. The handshake, the auth message, the session-bound
// lifetime, the pings and the error frames and closes are those of
// viewScreen. Its wire format:
//
// # Handshake
//
// The query parameter after, a whole number, resumes the stream: only
// events whose seq is greater are sent. Absent, it is 0 and every event of
// the bot is sent. Any other value is refused before the upgrade with 400
// and code invalid, field after.
//
// # Server to client
//
// Each event is a text frame:
//
//	{"type":"event","seq":42,"id":"...","kind":"message.posted","kind_version":1,
//	 "time":"2026-12-08T09:30:00Z","payload":{"task_id":"...","from":"assistant","text":"..."}}
//
// in seq order: first those already logged, then each new one as it commits.
// A client keeps the last seq it got and reconnects with it as after. payload
// is decoded by kind and kind_version together.
//
// A bot that is not the caller's, or does not exist, gets an error frame
// with code not_found and a close with status 1008.
//
// # Client to server
//
// Nothing after the auth message: any text or binary message gets an error
// frame with code invalid, field frame, and a close. Pongs are fine. An auth message longer than 4 KiB closes
// the socket with status 1009.
func (h *handler) watchBot(w nethttp.ResponseWriter, r *nethttp.Request) {
	after, err := afterParam(r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	s, ok := h.openSocket(w, r, maxEventsMessageBytes)
	if !ok {
		return
	}
	defer func() { _ = s.conn.CloseNow() }()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var wg sync.WaitGroup
	defer wg.Wait()

	wg.Go(func() {
		defer cancel()

		s.keepAlive(ctx)
	})
	wg.Go(func() {
		defer cancel()

		s.refuseInput(ctx)
	})

	err = h.app.WatchBot(ctx, s.principal, port.BotCursor{Bot: port.BotID(r.PathValue("id")), After: after}, func(e port.Event) error {
		return s.writeJSON(ctx, eventFrame{
			Type:        "event",
			Seq:         e.Seq,
			ID:          e.ID,
			Kind:        e.Kind,
			KindVersion: e.KindVersion,
			Time:        e.Time,
			Payload:     e.Payload,
		})
	})

	// A watch that ended with ctx found the socket ended already: whoever
	// ended ctx ended the socket first.
	s.end(ctx, "", err)
	cancel()
}

// afterParam reads the after query parameter of an events socket.
func afterParam(r *nethttp.Request) (int64, error) {
	values := r.URL.Query()["after"]
	if len(values) == 0 {
		return 0, nil
	}

	after, err := strconv.ParseInt(values[0], 10, 64)
	if len(values) > 1 || err != nil || after < 0 {
		return 0, &port.InvalidError{Field: "after", Reason: "must be one whole number of 0 or more"}
	}

	return after, nil
}

// refuseInput reads the socket, which lets pongs in, and ends it at the
// first frame: a client sends nothing after its auth message.
func (s *apiSocket) refuseInput(ctx context.Context) {
	if _, _, err := s.conn.Read(ctx); err != nil {
		s.end(ctx, "", errGone)

		return
	}

	s.end(ctx, "", &port.InvalidError{Field: "frame", Reason: "must not follow the auth message"})
}
