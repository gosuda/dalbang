package http

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// maxBodyBytes caps a request body. Every body the API takes is a few
// short strings, so the cap only bounds what a hostile client can make the
// server read.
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
		Email string    `json:"email"`
		Role  port.Role `json:"role"`
	}

	inviteAcceptanceBody struct {
		Code     string `json:"code"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		Password string `json:"password"`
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
	}

	versionBody struct {
		Server string `json:"server"`
		API    int    `json:"api"`
	}

	statusBody struct {
		Status string `json:"status"`
	}

	computerStatusBody struct {
		State   port.ComputerState    `json:"state"`
		Since   time.Time             `json:"since,omitzero"`
		Detail  port.StatusDetail     `json:"detail,omitempty"`
		Failure *port.ComputerFailure `json:"failure,omitempty"`
	}

	errorBody struct {
		Code      port.Code `json:"code"`
		Message   string    `json:"message"`
		Field     string    `json:"field,omitempty"`
		RequestID string    `json:"request_id"`
	}
)

// writeError answers with the error contract. The code and message come
// from port.Classify alone, so text wrapped around a port error stays in the
// server log; a server-side failure is logged with the request ID that the
// client sees.
func (h *handler) writeError(w nethttp.ResponseWriter, r *nethttp.Request, err error) {
	code, message := port.Classify(err)
	body := errorBody{Code: code, Message: message, RequestID: w.Header().Get(requestIDHeader)}

	if invalid, ok := errors.AsType[*port.InvalidError](err); ok && code == port.CodeInvalid {
		body.Field = invalid.Field
	}

	status := statusOf(code)
	if status >= nethttp.StatusInternalServerError {
		h.logger.LogAttrs(r.Context(), slog.LevelError, "request failed",
			slog.String("request_id", body.RequestID),
			slog.Any("error", err),
		)
	}

	if status == nethttp.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}

	writeJSON(w, status, body)
}

func statusOf(code port.Code) int {
	switch code {
	case port.CodeNotFound:
		return nethttp.StatusNotFound
	case port.CodeConflict, port.CodeSetupClaimed:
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
// section 5.1). An error from Encode means the client is gone.
func writeJSON(w nethttp.ResponseWriter, status int, body any) {
	header := w.Header()
	header.Set("Content-Type", "application/json")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)

	_ = json.NewEncoder(w).Encode(body)
}

// readJSON decodes the body of r into dst. It takes one JSON object, at most
// maxBodyBytes long, with no field that dst lacks.
func readJSON(w nethttp.ResponseWriter, r *nethttp.Request, dst any) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return &port.InvalidError{Field: "content_type", Reason: "must be application/json"}
	}

	dec := json.NewDecoder(nethttp.MaxBytesReader(w, r.Body, maxBodyBytes))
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
	if _, ok := errors.AsType[*nethttp.MaxBytesError](err); ok {
		return &port.InvalidError{Field: "body", Reason: "must be at most 1 MiB"}
	}

	if typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && typeErr.Field != "" {
		return &port.InvalidError{Field: typeErr.Field, Reason: "has the wrong JSON type"}
	}

	return &port.InvalidError{Field: "body", Reason: "must be one JSON object with only the documented fields"}
}
