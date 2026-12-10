// Package http serves port.App over HTTP: the /v1 JSON API with its version
// handshake, bearer authentication and error contract, the live screen and
// each bot's events over WebSockets, the liveness and readiness probes, the
// web client on every other path, and the listeners that keep plain HTTP on
// loopback or get certificates through ACME.
package http

import (
	"crypto/rand"
	"log/slog"
	nethttp "net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// apiVersion is the version of the /v1 wire contract. A client names the
// version it speaks in the Dalbang-Api header, and one it does not match is
// told to update.
const apiVersion = 1

const requestIDHeader = "X-Request-Id"

type handler struct {
	app port.App
	// publicOrigin is the one origin whose pages may open a WebSocket;
	// empty, none may.
	publicOrigin string
	// trusted are the proxies whose X-Forwarded-For counts.
	trusted []netip.Prefix
	version string
	// site answers GET and HEAD on the paths no route and no /v1/ path
	// takes: the web client, served from the API's own origin.
	site   nethttp.Handler
	logger *slog.Logger
}

type route struct {
	method, path string
	serve        nethttp.HandlerFunc
}

// Build is what the binary brings to the API besides the use cases.
type Build struct {
	// Version is the build version of the server, which GET /v1/version
	// reports.
	Version string
	// Site is the web client, which answers GET and HEAD on every path
	// outside /v1/ that no route takes.
	Site nethttp.Handler
}

// New returns the handler of the API and of b's site. The WebSockets admit
// browser pages of cfg's public origin only, and New fails on a
// PublicOrigin that Validate refuses.
func New(app port.App, cfg Config, b Build, logger *slog.Logger) (nethttp.Handler, error) {
	h, err := newHandler(app, cfg, b, logger)
	if err != nil {
		return nil, err
	}

	routes := slices.Concat(h.appRoutes(), h.agentRoutes(), h.vaultRoutes(), h.fileRoutes(), h.memoryRoutes(), h.routineRoutes(),
		h.skillRoutes(), h.pageRoutes(), h.mcpRoutes(), h.voiceRoutes(), h.channelRoutes(), h.ssoRoutes(), h.teamRoutes(), h.teamBotRoutes(),
		h.appSignInRoutes(), h.emailRoutes(), h.attentionRoutes(), h.pushRoutes())
	if err := checkAccess(routes); err != nil {
		return nil, err
	}

	return h.serve(routes), nil
}

func newHandler(app port.App, cfg Config, b Build, logger *slog.Logger) (*handler, error) {
	origin, err := cfg.Origin()
	if err != nil {
		return nil, err
	}

	trusted, err := cfg.proxies()
	if err != nil {
		return nil, err
	}

	return &handler{app: app, publicOrigin: origin, trusted: trusted, version: b.Version, site: b.Site, logger: logger}, nil
}

func (h *handler) appRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/healthz", h.health},
		{nethttp.MethodGet, "/readyz", h.ready},
		{nethttp.MethodGet, "/v1/version", h.versionInfo},
		{nethttp.MethodPost, "/v1/setup", h.setup},
		{nethttp.MethodPost, "/v1/sessions", h.signIn},
		{nethttp.MethodPost, "/v1/sessions/refresh", h.refresh},
		{nethttp.MethodDelete, "/v1/sessions/current", h.authenticated(h.signOut)},
		{nethttp.MethodGet, "/v1/me", h.authenticated(h.me)},
		{nethttp.MethodPost, "/v1/invites", h.authenticated(h.createInvite)},
		{nethttp.MethodPost, "/v1/invites/accept", h.acceptInvite},
		{nethttp.MethodGet, "/v1/computer", h.authenticated(h.computer(h.app.ComputerStatus))},
		{nethttp.MethodPost, "/v1/computer/wake", h.authenticated(h.computer(h.app.WakeComputer))},
		{nethttp.MethodPost, "/v1/computer/hibernate", h.authenticated(h.computer(h.app.HibernateComputer))},
		{nethttp.MethodPost, "/v1/computer/reset", h.authenticated(h.computer(h.app.ResetComputer))},
		{nethttp.MethodPost, "/v1/computer/recover", h.authenticated(h.computer(h.app.RecoverComputer))},
		{nethttp.MethodGet, "/v1/computer/screen", h.viewScreen},
		{nethttp.MethodGet, "/v1/usage", h.authenticated(h.usage)},
		{nethttp.MethodGet, "/v1/server", h.server},
		{nethttp.MethodGet, "/v1/server/status", h.authenticated(h.serverStatus)},
	}
}

// serve routes each request to its route. A path served with other methods
// answers with the error contract and an Allow header that lists them. A
// /v1/ path no route serves answers not_found, and any other path goes to
// the site.
func (h *handler) serve(routes []route) nethttp.Handler {
	mux := nethttp.NewServeMux()
	methods := map[string][]string{}

	for _, route := range routes {
		mux.Handle(route.method+" "+route.path, route.serve)
		methods[route.path] = append(methods[route.path], route.method)
	}

	for path, allowed := range methods {
		mux.Handle(path, h.wrongMethod(allowed))
	}

	mux.HandleFunc("/", h.unrouted)

	return h.observe(h.checkAPIVersion(mux))
}

// observe gives each request a random ID, returned in X-Request-Id, and logs
// one line per request. The line holds no header, body or token: only what
// identifies the request and how it ended.
func (h *handler) observe(next nethttp.Handler) nethttp.Handler {
	return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		start := time.Now()
		id := rand.Text()
		w.Header().Set(requestIDHeader, id)

		sw := &statusWriter{ResponseWriter: w, status: nethttp.StatusOK}
		next.ServeHTTP(sw, r)

		h.logger.LogAttrs(r.Context(), slog.LevelInfo, "request",
			slog.String("method", r.Method),
			slog.String("route", r.Pattern),
			slog.Int("status", sw.status),
			slog.Duration("duration", time.Since(start)),
			slog.String("request_id", id),
		)
	})
}

type statusWriter struct {
	nethttp.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the connection beneath, to move
// its deadlines or hijack it.
func (w *statusWriter) Unwrap() nethttp.ResponseWriter { return w.ResponseWriter }

// checkAPIVersion runs before routing, so a client too old for a route that
// no longer exists still learns that it must update.
func (h *handler) checkAPIVersion(next nethttp.Handler) nethttp.Handler {
	want := strconv.Itoa(apiVersion)

	return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if got := r.Header.Values("Dalbang-Api"); strings.HasPrefix(r.URL.Path, "/v1/") &&
			(len(got) > 1 || len(got) == 1 && got[0] != want) {
			h.writeError(w, r, &port.InvalidError{
				Field:  "api",
				Reason: "must be " + want + ", the API version of this server; update the client",
			})

			return
		}

		next.ServeHTTP(w, r)
	})
}

// unrouted answers the paths no route takes. The API owns /v1/, so a
// client never mistakes a page of the site for an API answer.
func (h *handler) unrouted(w nethttp.ResponseWriter, r *nethttp.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/v1/"):
		h.writeError(w, r, port.ErrNotFound)
	case r.Method != nethttp.MethodGet && r.Method != nethttp.MethodHead:
		h.wrongMethod([]string{nethttp.MethodGet, nethttp.MethodHead})(w, r)
	default:
		h.site.ServeHTTP(w, r)
	}
}

func (h *handler) wrongMethod(allowed []string) nethttp.HandlerFunc {
	return func(w nethttp.ResponseWriter, r *nethttp.Request) {
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		h.writeError(w, r, &port.InvalidError{Field: "method", Reason: "must be " + strings.Join(allowed, " or ")})
	}
}

func (h *handler) authenticated(serve func(nethttp.ResponseWriter, *nethttp.Request, port.Principal)) nethttp.HandlerFunc {
	return func(w nethttp.ResponseWriter, r *nethttp.Request) {
		token, ok := bearerToken(r.Header)
		if !ok {
			h.writeError(w, r, port.ErrUnauthenticated)

			return
		}

		p, err := h.app.Authenticate(r.Context(), token)
		if err != nil {
			h.writeError(w, r, err)

			return
		}

		serve(w, r, p)
	}
}

// bearerToken reads the one Authorization header as RFC 6750 says: the
// scheme ignores letter case and the token follows one or more spaces.
func bearerToken(header nethttp.Header) (string, bool) {
	values := header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}

	scheme, token, ok := strings.Cut(values[0], " ")
	token = strings.TrimLeft(token, " ")

	return token, ok && strings.EqualFold(scheme, "Bearer") && token != ""
}

func (h *handler) health(w nethttp.ResponseWriter, _ *nethttp.Request) {
	writeJSON(w, nethttp.StatusOK, statusBody{Status: "ok"})
}

func (h *handler) ready(w nethttp.ResponseWriter, r *nethttp.Request) {
	if err := h.app.Ready(r.Context()); err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, statusBody{Status: "ok"})
}

func (h *handler) versionInfo(w nethttp.ResponseWriter, _ *nethttp.Request) {
	writeJSON(w, nethttp.StatusOK, versionBody{Server: h.version, API: apiVersion})
}

func (h *handler) setup(w nethttp.ResponseWriter, r *nethttp.Request) {
	var in setupBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	s, err := h.app.Setup(r.Context(), port.SetupClaim(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, sessionBody(s))
}

func (h *handler) signIn(w nethttp.ResponseWriter, r *nethttp.Request) {
	var in credentialsBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	s, err := h.app.SignIn(r.Context(), port.Credentials(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, sessionBody(s))
}

func (h *handler) refresh(w nethttp.ResponseWriter, r *nethttp.Request) {
	var in refreshBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	s, err := h.app.Refresh(r.Context(), in.RefreshToken)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, sessionBody(s))
}

func (h *handler) signOut(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.SignOut(r.Context(), p); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

func (h *handler) me(w nethttp.ResponseWriter, _ *nethttp.Request, p port.Principal) {
	writeJSON(w, nethttp.StatusOK, accountBodyOf(p.Account))
}

func (h *handler) createInvite(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	var in inviteRequestBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	inv, err := h.app.CreateInvite(r.Context(), p, port.InviteRequest(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, inviteBody(inv))
}

func (h *handler) acceptInvite(w nethttp.ResponseWriter, r *nethttp.Request) {
	var in inviteAcceptanceBody
	if err := readJSON(w, r, &in); err != nil {
		h.writeError(w, r, err)

		return
	}

	s, err := h.app.AcceptInvite(r.Context(), port.InviteAcceptance(in))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusCreated, sessionBody(s))
}

func (h *handler) usage(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	s, err := h.app.UsageSummary(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, usageBody(s))
}

func (h *handler) server(w nethttp.ResponseWriter, r *nethttp.Request) {
	claimed, err := h.app.SetupClaimed(r.Context())
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, serverBody{SetupClaimed: claimed})
}

func (h *handler) serverStatus(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	s, err := h.app.ServerStatus(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, serverStatusBody(s))
}
