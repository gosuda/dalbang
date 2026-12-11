package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// maxBodyBytes caps a request body. Every body the API takes but a skill's
// is a few short strings, so the cap only bounds what a hostile client can
// make the server read.
const maxBodyBytes = 1 << 20

// The request bodies have the fields of their port types in the same order,
// so a conversion carries them over and a changed port type fails to
// compile here until the wire format follows.
type (
	setupBody struct {
		Token    string `json:"token"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}

	credentialsBody struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}

	refreshBody struct {
		RefreshToken string `json:"refresh_token"`
	}

	inviteRequestBody struct {
		Email    string        `json:"email"`
		Role     port.Role     `json:"role"`
		TeamRole port.TeamRole `json:"team_role"`
	}

	inviteAcceptanceBody struct {
		Code     string `json:"code"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}

	botSettingsBody struct {
		Name         string        `json:"name"`
		Avatar       port.BlobRef  `json:"avatar"`
		Model        port.ModelRef `json:"model"`
		Instructions string        `json:"instructions"`
	}

	chatMessageBody struct {
		Text string `json:"text"`
	}

	decisionBody struct {
		Verdict port.Verdict    `json:"verdict"`
		Scope   *port.RuleScope `json:"scope"`
	}

	ruleInputBody struct {
		Kind  port.RuleKind  `json:"kind"`
		Scope port.RuleScope `json:"scope"`
	}
)

type (
	sessionBody struct {
		AccessToken      string    `json:"access_token"`
		AccessExpiresAt  time.Time `json:"access_expires_at"`
		RefreshToken     string    `json:"refresh_token"`
		RefreshExpiresAt time.Time `json:"refresh_expires_at"`
	}

	accountBody struct {
		ID        port.AccountID `json:"id"`
		Email     string         `json:"email"`
		Name      string         `json:"name"`
		Role      port.Role      `json:"role"`
		CreatedAt time.Time      `json:"created_at"`
	}

	inviteBody struct {
		ID        port.InviteID  `json:"id"`
		Code      string         `json:"code"`
		Email     string         `json:"email,omitempty"`
		Role      port.Role      `json:"role"`
		ExpiresAt time.Time      `json:"expires_at"`
		CreatedBy port.AccountID `json:"created_by"`
		Team      port.TeamID    `json:"team_id,omitempty"`
		TeamRole  port.TeamRole  `json:"team_role,omitempty"`
	}

	versionBody struct {
		Server string `json:"server"`
		API    int    `json:"api"`
	}

	statusBody struct {
		Status string `json:"status"`
	}

	usageBody struct {
		From    time.Time        `json:"from"`
		To      time.Time        `json:"to"`
		Tokens  port.TokenUsage  `json:"tokens"`
		Budget  port.TokenBudget `json:"budget"`
		Reached bool             `json:"reached"`
	}

	serverBody struct {
		SetupClaimed bool `json:"setup_claimed"`
	}

	serverStatusBody struct {
		Voice    port.Availability `json:"voice"`
		Realtime port.Availability `json:"realtime"`
		Disk     port.DiskState    `json:"disk"`
		Push     port.Availability `json:"push"`
		PushKey  string            `json:"push_key,omitempty"`
		Email    port.EmailState   `json:"email"`
	}

	computerStatusBody struct {
		State   port.ComputerState    `json:"state"`
		Since   time.Time             `json:"since,omitzero"`
		Detail  port.StatusDetail     `json:"detail,omitempty"`
		Failure *port.ComputerFailure `json:"failure,omitempty"`
	}

	botBody struct {
		ID           port.BotID     `json:"id"`
		Owner        port.AccountID `json:"owner"`
		Name         string         `json:"name"`
		Avatar       port.BlobRef   `json:"avatar,omitempty"`
		Model        port.ModelRef  `json:"model"`
		Instructions string         `json:"instructions"`
		Status       port.BotStatus `json:"status"`
		CreatedAt    time.Time      `json:"created_at"`
		Team         port.TeamID    `json:"team_id,omitempty"`
		TeamBot      port.BotID     `json:"team_bot_id,omitempty"`
		// ReadOutside is the server's own taint state, which no answer shows.
		ReadOutside bool `json:"-"`
	}

	botsBody struct {
		Bots []botBody `json:"bots"`
	}

	searchBody struct {
		Web bool `json:"web"`
		X   bool `json:"x"`
	}

	modelOfferBody struct {
		Model      port.ModelRef `json:"model"`
		ImageInput bool          `json:"image_input"`
		Computer   bool          `json:"computer"`
		Search     searchBody    `json:"search"`
	}

	modelsBody struct {
		Models []modelOfferBody `json:"models"`
	}

	postedBody struct {
		Task port.TaskID `json:"task_id"`
	}

	ruleBody struct {
		ID      port.RuleID    `json:"id"`
		Kind    port.RuleKind  `json:"kind"`
		Scope   port.RuleScope `json:"scope"`
		Builtin bool           `json:"builtin,omitempty"`
	}

	rulesBody struct {
		Rules []ruleBody `json:"rules"`
	}

	errorBody struct {
		Code      port.Code `json:"code"`
		Message   string    `json:"message"`
		Field     string    `json:"field,omitempty"`
		RequestID string    `json:"request_id"`
	}
)

// accountBodyOf is the wire form of a, without a.EmailConfirmed: GET
// /v1/server/status tells each client what the server does about its email.
func accountBodyOf(a port.Account) accountBody {
	return accountBody{ID: a.ID, Email: a.Email, Name: a.Name, Role: a.Role, CreatedAt: a.CreatedAt}
}

// writeError answers with the error contract.
func (h *handler) writeError(w nethttp.ResponseWriter, r *nethttp.Request, err error) {
	body := h.errorBody(r.Context(), err, w.Header().Get(requestIDHeader))

	status := statusOf(body.Code)
	if status == nethttp.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}

	writeJSON(w, status, body)
}

// errorBody is err as the error contract shows it. The code and message come
// from port.Classify alone, so text wrapped around a port error stays in the
// server log; a server-side failure is logged with the request ID that the
// client sees.
func (h *handler) errorBody(ctx context.Context, err error, requestID string) errorBody {
	code, message := port.Classify(err)
	body := errorBody{Code: code, Message: message, RequestID: requestID}

	if invalid, ok := errors.AsType[*port.InvalidError](err); ok && code == port.CodeInvalid {
		body.Field = invalid.Field
	}

	if statusOf(code) >= nethttp.StatusInternalServerError {
		h.logger.LogAttrs(ctx, slog.LevelError, "request failed",
			slog.String("request_id", requestID),
			slog.Any("error", err),
		)
	}

	return body
}

func statusOf(code port.Code) int {
	switch code {
	case port.CodeNotFound:
		return nethttp.StatusNotFound
	case port.CodeConflict, port.CodeSetupClaimed, port.CodeSSODomain:
		return nethttp.StatusConflict
	case port.CodeUnauthenticated:
		return nethttp.StatusUnauthorized
	case port.CodeForbidden:
		return nethttp.StatusForbidden
	case port.CodeInvalid:
		return nethttp.StatusBadRequest
	case port.CodeExpired:
		return nethttp.StatusGone
	case port.CodeRateLimited:
		return nethttp.StatusTooManyRequests
	case port.CodeUnavailable:
		return nethttp.StatusServiceUnavailable
	default:
		return nethttp.StatusInternalServerError
	}
}

// writeJSON sends body with the headers every JSON answer needs. Cache-Control
// is no-store because answers carry tokens and account data (RFC 6749,
// section 5.1). An error from WriteJSON means the client is gone.
func writeJSON(w nethttp.ResponseWriter, status int, body any) {
	header := w.Header()
	header.Set("Content-Type", "application/json")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)

	_ = port.WriteJSON(w, body)
}

// readJSON decodes the body of r into dst. It takes one JSON object, at most
// maxBodyBytes long, with no field that dst lacks.
func readJSON(w nethttp.ResponseWriter, r *nethttp.Request, dst any) error {
	return readJSONUpTo(w, r, dst, maxBodyBytes)
}

// readJSONUpTo is readJSON for a body of at most limit bytes.
func readJSONUpTo(w nethttp.ResponseWriter, r *nethttp.Request, dst any, limit int64) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return &port.InvalidError{Field: "content_type", Reason: "must be application/json"}
	}

	return decodeObject(nethttp.MaxBytesReader(w, r.Body, limit), dst)
}

// decodeObject decodes the one JSON object that r holds into dst. The object
// may name only fields that dst has.
func decodeObject(r io.Reader, dst any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		return bodyError(err)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return bodyError(err)
	}

	return nil
}

// bodyError turns a decoding failure into the field a client must fix. A
// nil err means data followed the object.
func bodyError(err error) error {
	if tooLong, ok := errors.AsType[*nethttp.MaxBytesError](err); ok {
		return &port.InvalidError{Field: "body", Reason: fmt.Sprintf("must be at most %d MiB", tooLong.Limit>>20)}
	}

	if typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && typeErr.Field != "" {
		return &port.InvalidError{Field: typeErr.Field, Reason: "has the wrong JSON type"}
	}

	return &port.InvalidError{Field: "body", Reason: "must be one JSON object with only the documented fields"}
}
