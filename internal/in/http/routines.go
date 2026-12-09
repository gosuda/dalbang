package http

import (
	"errors"
	"fmt"
	"io"
	nethttp "net/http"
	"strconv"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// maxWebhookBody caps the body a webhook's run gets.
const maxWebhookBody = 64 << 10

// The routines' bodies. A trigger is one object whose kind says which of
// its fields it has.
type (
	routineInputBody struct {
		Name         string        `json:"name"`
		Instructions string        `json:"instructions"`
		Paused       bool          `json:"paused"`
		Triggers     []triggerBody `json:"triggers"`
	}

	// triggerBody is a trigger as it comes in and goes out: the fields of
	// every kind, of which its kind uses some. Endpoint and CheckedAt only
	// go out.
	triggerBody struct {
		ID              port.TriggerID      `json:"id,omitempty"`
		Kind            port.TriggerKind    `json:"kind"`
		Syntax          port.ScheduleSyntax `json:"syntax,omitempty"`
		Rule            string              `json:"rule,omitempty"`
		TimeZone        string              `json:"time_zone,omitempty"`
		Endpoint        string              `json:"endpoint,omitempty"`
		URL             string              `json:"url,omitempty"`
		EveryMinutes    int                 `json:"every_minutes,omitempty"`
		Change          port.PageChange     `json:"change,omitempty"`
		Text            string              `json:"text,omitempty"`
		MailboxItem     port.VaultItemID    `json:"mailbox_item,omitempty"`
		Host            string              `json:"host,omitempty"`
		Port            int                 `json:"port,omitempty"`
		Folder          string              `json:"folder,omitempty"`
		From            string              `json:"from,omitempty"`
		SubjectContains string              `json:"subject_contains,omitempty"`
		CheckedAt       *time.Time          `json:"checked_at,omitempty"`
	}

	routineBody struct {
		ID           port.RoutineID  `json:"id"`
		Bot          port.BotID      `json:"bot_id"`
		Name         string          `json:"name"`
		Instructions string          `json:"instructions"`
		Triggers     []triggerBody   `json:"triggers"`
		Paused       port.PauseCause `json:"paused_by,omitempty"`
		CreatedAt    time.Time       `json:"created_at"`
		UpdatedAt    time.Time       `json:"updated_at"`
	}

	routinesBody struct {
		Routines []routineBody `json:"routines"`
	}

	webhookKeyBody struct {
		Trigger port.TriggerID `json:"trigger_id"`
		Key     string         `json:"key"`
	}

	routineWithKeysBody struct {
		Routine routineBody      `json:"routine"`
		Keys    []webhookKeyBody `json:"webhook_keys,omitempty"`
	}

	runBody struct {
		ID        port.RoutineRunID `json:"id"`
		Routine   port.RoutineID    `json:"routine_id"`
		Trigger   port.TriggerID    `json:"trigger_id,omitempty"`
		Test      bool              `json:"test,omitempty"`
		Task      port.TaskID       `json:"task_id,omitempty"`
		StartedAt time.Time         `json:"started_at"`
		EndedAt   *time.Time        `json:"ended_at,omitempty"`
		Outcome   port.RunOutcome   `json:"outcome"`
		Failure   *port.RunFailure  `json:"failure,omitempty"`
		Skip      port.RunSkip      `json:"skip,omitempty"`
	}

	runsBody struct {
		Runs []runBody `json:"runs"`
	}

	firedBody struct {
		Run     port.RoutineRunID `json:"run_id"`
		Outcome port.RunOutcome   `json:"outcome"`
		Skip    port.RunSkip      `json:"skip,omitempty"`
	}
)

func (h *handler) routineRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/v1/bots/{id}/routines", h.authenticated(h.listRoutines)},
		{nethttp.MethodPost, "/v1/bots/{id}/routines", h.authenticated(h.createRoutine)},
		{nethttp.MethodPut, "/v1/routines/{id}", h.authenticated(h.updateRoutine)},
		{nethttp.MethodDelete, "/v1/routines/{id}", h.authenticated(h.deleteRoutine)},
		{nethttp.MethodPost, "/v1/routines/{id}/test", h.authenticated(h.testRoutine)},
		{nethttp.MethodGet, "/v1/routines/{id}/runs", h.authenticated(h.routineRuns)},
		{nethttp.MethodPost, "/v1/hooks/{trigger_id}", h.fireWebhook},
	}
}

func (h *handler) listRoutines(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	routines, err := h.app.ListRoutines(r.Context(), p, port.BotID(r.PathValue("id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := routinesBody{Routines: make([]routineBody, 0, len(routines))}
	for _, rt := range routines {
		body.Routines = append(body.Routines, routineOut(rt))
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) createRoutine(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	in, err := readRoutineInput(w, r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	rt, keys, err := h.app.CreateRoutine(r.Context(), p, port.BotID(r.PathValue("id")), in)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, withKeys(rt, keys))
}

func (h *handler) updateRoutine(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	in, err := readRoutineInput(w, r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	rt, keys, err := h.app.UpdateRoutine(r.Context(), p, port.RoutineID(r.PathValue("id")), in)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, withKeys(rt, keys))
}

func (h *handler) deleteRoutine(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.DeleteRoutine(r.Context(), p, port.RoutineID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

func (h *handler) testRoutine(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	run, err := h.app.TestRoutine(r.Context(), p, port.RoutineID(r.PathValue("id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, runOut(run))
}

const (
	defaultRunsLimit = 20
	maxRunsLimit     = 100
)

func (h *handler) routineRuns(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	limit := defaultRunsLimit

	if raw := r.URL.Query()["limit"]; len(raw) > 0 {
		n, err := strconv.Atoi(raw[0])
		if err != nil || len(raw) > 1 || n < 1 || n > maxRunsLimit {
			h.writeError(w, r, &port.InvalidError{Field: "limit", Reason: fmt.Sprintf("must be one whole number from 1 to %d", maxRunsLimit)})

			return
		}

		limit = n
	}

	runs, err := h.app.RoutineHistory(r.Context(), p, port.RoutineID(r.PathValue("id")), limit)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := runsBody{Runs: make([]runBody, 0, len(runs))}
	for _, run := range runs {
		body.Runs = append(body.Runs, runOut(run))
	}

	writeJSON(w, nethttp.StatusOK, body)
}

// fireWebhook takes the trigger's key as a Bearer token and any body of at
// most maxWebhookBody bytes, which the app hands to the run as outside
// content.
func (h *handler) fireWebhook(w nethttp.ResponseWriter, r *nethttp.Request) {
	key, ok := bearerToken(r.Header)
	if !ok {
		h.writeError(w, r, port.ErrUnauthenticated)

		return
	}

	body, err := io.ReadAll(nethttp.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		if _, tooBig := errors.AsType[*nethttp.MaxBytesError](err); tooBig {
			err = &port.InvalidError{Field: "body", Reason: "must be at most 64 KiB"}
		}

		h.writeError(w, r, err)

		return
	}

	run, err := h.app.FireWebhook(r.Context(), port.TriggerID(r.PathValue("trigger_id")), key, body)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusAccepted, firedBody{Run: run.ID, Outcome: run.Outcome, Skip: run.Skip})
}

func readRoutineInput(w nethttp.ResponseWriter, r *nethttp.Request) (port.RoutineInput, error) {
	var body routineInputBody
	if err := readJSON(w, r, &body); err != nil {
		return port.RoutineInput{}, err
	}

	in := port.RoutineInput{Name: body.Name, Instructions: body.Instructions, Paused: body.Paused}

	for _, t := range body.Triggers {
		spec, err := t.spec()
		if err != nil {
			return port.RoutineInput{}, err
		}

		in.Triggers = append(in.Triggers, port.TriggerInput{ID: t.ID, Spec: spec})
	}

	return in, nil
}

// spec is the trigger t describes. A field of another kind than t's, or one
// that only goes out, is refused.
func (t triggerBody) spec() (port.TriggerSpec, error) {
	var (
		spec port.TriggerSpec
		rest triggerBody
	)

	switch t.Kind {
	case port.TriggerSchedule:
		spec = port.ScheduleTrigger{Syntax: t.Syntax, Rule: t.Rule, TimeZone: t.TimeZone}
		rest = t.without(func(b *triggerBody) { b.Syntax, b.Rule, b.TimeZone = "", "", "" })
	case port.TriggerWebhook:
		spec, rest = port.WebhookTrigger{}, t.without(func(*triggerBody) {})
	case port.TriggerPageWatch:
		spec = port.PageWatchTrigger{URL: t.URL, Every: time.Duration(t.EveryMinutes) * time.Minute, Change: t.Change, Text: t.Text}
		rest = t.without(func(b *triggerBody) { b.URL, b.EveryMinutes, b.Change, b.Text = "", 0, "", "" })
	case port.TriggerEmail:
		spec = port.EmailTrigger{Mailbox: t.MailboxItem, Host: t.Host, Port: t.Port, Folder: t.Folder, From: t.From, SubjectContains: t.SubjectContains}
		rest = t.without(func(b *triggerBody) {
			b.MailboxItem, b.Host, b.Port, b.Folder, b.From, b.SubjectContains = "", "", 0, "", "", ""
		})
	default:
		return nil, &port.InvalidError{Field: "trigger.kind", Reason: "must be schedule, webhook, page_watch or email"}
	}

	if rest != (triggerBody{}) {
		return nil, &port.InvalidError{Field: "trigger", Reason: fmt.Sprintf("holds a field that a %s trigger does not have", t.Kind)}
	}

	return spec, nil
}

// without returns t without its ID and kind, and with the fields drop
// clears cleared, so what is left is set only when t holds a field its kind
// lacks.
func (t triggerBody) without(drop func(*triggerBody)) triggerBody {
	t.ID, t.Kind = "", ""
	drop(&t)

	return t
}

func triggerOut(t port.Trigger) triggerBody {
	out := triggerBody{ID: t.ID, Kind: t.Spec.Kind()}

	switch s := t.Spec.(type) {
	case port.ScheduleTrigger:
		out.Syntax, out.Rule, out.TimeZone = s.Syntax, s.Rule, s.TimeZone
	case port.WebhookTrigger:
		out.Endpoint = "/v1/hooks/" + string(t.ID)
	case port.PageWatchTrigger:
		out.URL, out.EveryMinutes, out.Change, out.Text = s.URL, int(s.Every/time.Minute), s.Change, s.Text
		out.CheckedAt = checkedAt(t.Cursor)
	case port.EmailTrigger:
		out.MailboxItem, out.Host, out.Port, out.Folder, out.From, out.SubjectContains = s.Mailbox, s.Host, s.Port, s.Folder, s.From, s.SubjectContains
		out.CheckedAt = checkedAt(t.Cursor)
	}

	return out
}

func checkedAt(c port.TriggerCursor) *time.Time {
	if c.CheckedAt.IsZero() {
		return nil
	}

	at := c.CheckedAt.UTC()

	return &at
}

func routineOut(r port.Routine) routineBody {
	out := routineBody{
		ID: r.ID, Bot: r.Bot, Name: r.Name, Instructions: r.Instructions, Paused: r.Paused,
		Triggers: make([]triggerBody, 0, len(r.Triggers)), CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}

	for _, t := range r.Triggers {
		out.Triggers = append(out.Triggers, triggerOut(t))
	}

	return out
}

func withKeys(r port.Routine, keys []port.WebhookKey) routineWithKeysBody {
	out := routineWithKeysBody{Routine: routineOut(r)}

	for _, k := range keys {
		out.Keys = append(out.Keys, webhookKeyBody{Trigger: k.Trigger, Key: k.Key})
	}

	return out
}

func runOut(run port.RoutineRun) runBody {
	out := runBody{
		ID: run.ID, Routine: run.Routine, Trigger: run.Trigger, Test: run.Test, Task: run.Task,
		StartedAt: run.StartedAt.UTC(), Outcome: run.Outcome, Failure: run.Failure, Skip: run.Skip,
	}

	if !run.EndedAt.IsZero() {
		ended := run.EndedAt.UTC()
		out.EndedAt = &ended
	}

	return out
}
