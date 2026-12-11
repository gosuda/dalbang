package http

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"html/template"
	nethttp "net/http"

	"gosuda.org/dalbang/internal/port"
)

// landingRoute is how the landing route of one kind of sign-in answers:
// where its page hands the handoff to the client that started the sign-in,
// the BroadcastChannel that a web page posts it on, which the web client's
// pages of this origin listen on, and the host of the dalbang:// link that a
// native page opens, and the page that says the sign-in failed.
type landingRoute struct {
	channel, link string
	failed        landingPage
}

// landMCPSignIn answers the authorization server's redirect of an MCP
// sign-in, as landRedirect says.
func (h *handler) landMCPSignIn(w nethttp.ResponseWriter, r *nethttp.Request) {
	h.landRedirect(w, r, mcpLanding, func(ctx context.Context, state string, code port.Secret) (port.Secret, bool, error) {
		handoff, ret, err := h.app.LandMCPSignIn(ctx, state, code)

		return handoff.Secret, ret == port.MCPReturnApp, err
	})
}

// landRedirect answers an OAuth redirect of a sign-in of route's kind,
// which carries no session. land lands the sign-in, once, and answers the
// handoff secret and whether the sign-in returns to the app; the page gives
// the browser the handoff in its body alone, for a signed-in client of the
// same device to take over. It finishes nothing, and a second load of the
// same address finds nothing to land, so it gives no handoff; route's
// failed page answers every refusal. A HEAD request lands nothing: it would
// use the sign-in up for a page that no one reads.
func (h *handler) landRedirect(w nethttp.ResponseWriter, r *nethttp.Request, route landingRoute,
	land func(ctx context.Context, state string, code port.Secret) (port.Secret, bool, error),
) {
	if r.Method != nethttp.MethodGet {
		h.wrongMethod([]string{nethttp.MethodGet})(w, r)

		return
	}

	// RFC 6749, section 3.1: no parameter of a redirect comes twice.
	q := r.URL.Query()
	if q.Has("error") || len(q["state"]) != 1 || len(q["code"]) != 1 {
		writeLanding(w, nethttp.StatusBadRequest, route.failed)

		return
	}

	secret, app, err := land(r.Context(), q.Get("state"), port.NewSecret([]byte(q.Get("code"))))
	if err != nil {
		writeLanding(w, statusOf(h.errorBody(r.Context(), err, w.Header().Get(requestIDHeader)).Code), route.failed)

		return
	}

	writeLanding(w, nethttp.StatusOK, handedOver(route, q.Get("state"), secret, app))
}

// landingPage is a page of the landing route, which runs no script but the
// one that posts a web handoff, with the nonce its policy admits.
type landingPage struct {
	Title, Text string
	// Channel and Message are the BroadcastChannel and what the page posts
	// on it: the state and secret of a web handoff, as JSON text.
	Channel, Message string
	// Link, State and Secret are a native handoff's: the host of the
	// dalbang:// link the page opens the app with, and what the link holds.
	Link, State, Secret string
	Nonce               string
}

var (
	mcpLanding = landingRoute{
		channel: "dalbang-mcp-sign-in", link: "mcp-sign-in",
		failed: landingPage{Title: "Sign-in failed", Text: "The sign-in did not complete. Start it again from dalbang."},
	}
	xLanding = landingRoute{
		channel: "dalbang-x-link", link: "x-link",
		failed: landingPage{Title: "Link failed", Text: "Your X account was not linked. Start the link again from dalbang."},
	}
)

// handedOver is the page of route that hands over the handoff of state,
// with secret: to the native app when app says so, else to the web client.
func handedOver(route landingRoute, state string, secret port.Secret, app bool) landingPage {
	page := landingPage{Title: "Return to dalbang"}

	_ = secret.Use(func(secret []byte) error {
		if app {
			page.Text = "Open the dalbang app to finish the sign-in."
			page.Link, page.State, page.Secret = route.link, state, string(secret)

			return nil
		}

		// A marshal of two strings does not fail.
		message, _ := json.Marshal(map[string]string{"state": state, "handoff": string(secret)})
		page.Text = "dalbang finishes the sign-in in the window where you started it. You may close this window. If that window is closed, start the sign-in again."
		page.Channel, page.Message, page.Nonce = route.channel, string(message), rand.Text()

		return nil
	})

	return page
}

var landingTemplate = template.Must(template.New("landing").Parse(`<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<h1>{{.Title}}</h1>
<p>{{.Text}}</p>
{{- if .Secret}}
<p><a href="dalbang://{{.Link}}#state={{.State}}&amp;handoff={{.Secret}}">Open dalbang</a></p>
{{- end}}
{{- if .Message}}
<script nonce="{{.Nonce}}">new BroadcastChannel({{.Channel}}).postMessage({{.Message}})</script>
{{- end}}
</html>
`))

// writeLanding answers with page, which loads nothing, runs no script but its
// own, tells no other site where it came from and stays in no cache: its
// body holds a secret.
func writeLanding(w nethttp.ResponseWriter, status int, page landingPage) {
	policy := "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	if page.Nonce != "" {
		policy += "; script-src 'nonce-" + page.Nonce + "'"
	}

	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Content-Security-Policy", policy)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Cache-Control", "no-store")
	w.WriteHeader(status)

	_ = landingTemplate.Execute(w, page)
}
