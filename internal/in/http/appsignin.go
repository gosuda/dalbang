package http

import (
	"errors"
	"mime"
	nethttp "net/http"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// appClientID is the one client of dalbang's authorization server: its own
// apps, which hold no secret (RFC 8252 section 8.4).
const appClientID = "dalbang"

// maxTokenFormBytes bounds the token request, whose few parameters take
// well under a kilobyte.
const maxTokenFormBytes = 16 << 10

type (
	appCodeRequestBody struct {
		RedirectURI   port.AppRedirect   `json:"redirect_uri"`
		CodeChallenge port.CodeChallenge `json:"code_challenge"`
	}

	appCodeBody struct {
		Code string `json:"code"`
	}

	// tokenBody is a session in the access token response of RFC 6749
	// section 5.1, with the session's own expiries beside expires_in.
	tokenBody struct {
		AccessToken      string    `json:"access_token"`
		TokenType        string    `json:"token_type"`
		ExpiresIn        int64     `json:"expires_in"`
		RefreshToken     string    `json:"refresh_token"`
		AccessExpiresAt  time.Time `json:"access_expires_at"`
		RefreshExpiresAt time.Time `json:"refresh_expires_at"`
	}

	// oauthErrorBody is the error response of RFC 6749 section 5.2.
	oauthErrorBody struct {
		Error string `json:"error"`
	}
)

func (h *handler) appSignInRoutes() []route {
	return []route{
		{nethttp.MethodPost, "/v1/app-sign-in/codes", h.authenticated(h.authorizeApp)},
		{nethttp.MethodPost, "/v1/app-sign-in/token", h.exchangeAppCode},
	}
}

func (h *handler) authorizeApp(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in appCodeRequestBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	code, err := h.app.AuthorizeApp(r.Context(), p, port.AppAuthorization{Redirect: in.RedirectURI, Challenge: in.CodeChallenge})
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, appCodeBody{Code: code})
}

// exchangeAppCode is the token endpoint of RFC 6749 section 4.1.3 for the
// authorization code grant with PKCE: a form body in, the access token
// response or an OAuth error body out. It ignores parameters it does not
// know, as section 3.2 asks, and answers a parameter it knows given twice
// with invalid_request.
func (h *handler) exchangeAppCode(w nethttp.ResponseWriter, r *nethttp.Request) {
	form, ok := tokenForm(w, r)
	if status, code := grantError(form, ok); code != "" {
		writeOAuthError(w, status, code)

		return
	}

	s, err := h.app.ExchangeAppCode(r.Context(), port.AppCodeExchange{
		Code: form["code"], Verifier: port.CodeVerifier(form["code_verifier"]), Redirect: port.AppRedirect(form["redirect_uri"]),
	})

	switch {
	case errors.As(err, new(*port.InvalidError)):
		writeOAuthError(w, nethttp.StatusBadRequest, "invalid_request")
	case errors.Is(err, port.ErrUnauthenticated) || errors.Is(err, port.ErrExpired):
		writeOAuthError(w, nethttp.StatusBadRequest, "invalid_grant")
	case err != nil:
		h.writeError(w, r, err)
	default:
		w.Header().Set("Pragma", "no-cache")
		writeJSON(w, nethttp.StatusOK, tokenBody{
			AccessToken: s.AccessToken, TokenType: "Bearer", ExpiresIn: int64(time.Until(s.AccessExpiresAt).Round(time.Second) / time.Second),
			RefreshToken: s.RefreshToken, AccessExpiresAt: s.AccessExpiresAt, RefreshExpiresAt: s.RefreshExpiresAt,
		})
	}
}

// grantError is the OAuth error of a token request whose form is not one
// of the authorization code grant by the dalbang client, with its status,
// and an empty code for one that is.
func grantError(form map[string]string, ok bool) (int, string) {
	grant, client := form["grant_type"], form["client_id"]

	switch {
	case !ok || grant == "" || client == "":
		return nethttp.StatusBadRequest, "invalid_request"
	case grant != "authorization_code":
		return nethttp.StatusBadRequest, "unsupported_grant_type"
	case client != appClientID:
		return nethttp.StatusUnauthorized, "invalid_client"
	default:
		return 0, ""
	}
}

// tokenForm reads the form body of a token request, each parameter of the
// grant once, and reports false for a body that is not a form, is too long,
// or gives one of them twice.
func tokenForm(w nethttp.ResponseWriter, r *nethttp.Request) (map[string]string, bool) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		return nil, false
	}

	r.Body = nethttp.MaxBytesReader(w, r.Body, maxTokenFormBytes)
	if err := r.ParseForm(); err != nil {
		return nil, false
	}

	form := map[string]string{}

	for _, name := range []string{"grant_type", "client_id", "code", "redirect_uri", "code_verifier"} {
		values := r.PostForm[name]
		if len(values) > 1 {
			return nil, false
		}

		if len(values) == 1 {
			form[name] = values[0]
		}
	}

	return form, true
}

func writeOAuthError(w nethttp.ResponseWriter, status int, code string) {
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, oauthErrorBody{Error: code})
}
