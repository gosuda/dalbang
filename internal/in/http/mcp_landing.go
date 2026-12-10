package http

import (
	"crypto/rand"
	"encoding/json"
	"html/template"
	nethttp "net/http"

	"gosuda.org/dalbang/internal/port"
)

// mcpChannel is the BroadcastChannel that the landing page of a web sign-in
// posts its handoff on, and that the web client's pages of this origin listen
// on.
const mcpChannel = "dalbang-mcp-sign-in"

// landMCPSignIn answers the authorization server's redirect, which carries no
// session: it lands the sign-in, once, and gives the browser the handoff in
// the body of the page alone, to hand to a signed-in client of the same
// device. It finishes nothing, and a second load of the same address finds no
// sign-in to land, so it gives no handoff. A HEAD request lands nothing: it
// would use the sign-in up for a page that no one reads.
func (h *handler) landMCPSignIn(w nethttp.ResponseWriter, r *nethttp.Request) {
	if r.Method != nethttp.MethodGet {
		h.wrongMethod([]string{nethttp.MethodGet})(w, r)

		return
	}

	// RFC 6749, section 3.1: no parameter of a redirect comes twice.
	q := r.URL.Query()
	if q.Has("error") || len(q["state"]) != 1 || len(q["code"]) != 1 {
		writeLanding(w, nethttp.StatusBadRequest, failedLanding)

		return
	}

	handoff, ret, err := h.app.LandMCPSignIn(r.Context(), q.Get("state"), port.NewSecret([]byte(q.Get("code"))))
	if err != nil {
		writeLanding(w, statusOf(h.errorBody(r.Context(), err, w.Header().Get(requestIDHeader)).Code), failedLanding)

		return
	}

	writeLanding(w, nethttp.StatusOK, handedOver(handoff, ret))
}

// landingPage is a page of the landing route, which runs no script but the
// one that posts a web handoff, with the nonce its policy admits.
type landingPage struct {
	Title, Text string
	// Channel and Message are the BroadcastChannel and what the page posts
	// on it: the state and secret of a web handoff, as JSON text.
	Channel, Message string
	// State and Secret are a native handoff's, which the page links the app
	// with.
	State, Secret string
	Nonce         string
}

var failedLanding = landingPage{Title: "Sign-in failed", Text: "The sign-in did not complete. Start it again from dalbang."}

// handedOver is the page that hands handoff over as ret says.
func handedOver(handoff port.MCPHandoff, ret port.MCPReturn) landingPage {
	page := landingPage{Title: "Return to dalbang"}

	_ = handoff.Secret.Use(func(secret []byte) error {
		if ret == port.MCPReturnApp {
			page.Text = "Open the dalbang app to finish the sign-in."
			page.State, page.Secret = handoff.State, string(secret)

			return nil
		}

		// A marshal of two strings does not fail.
		message, _ := json.Marshal(map[string]string{"state": handoff.State, "handoff": string(secret)})
		page.Text = "dalbang finishes the sign-in in the window where you started it. You may close this window. If that window is closed, start the sign-in again."
		page.Channel, page.Message, page.Nonce = mcpChannel, string(message), rand.Text()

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
<p><a href="dalbang://mcp-sign-in#state={{.State}}&amp;handoff={{.Secret}}">Open dalbang</a></p>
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
