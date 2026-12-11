package main

import (
	"encoding/json"
	nethttp "net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/pipenet"
	"gosuda.org/dalbang/internal/fake/xapi"
	"gosuda.org/dalbang/internal/out/x"
	"gosuda.org/dalbang/internal/port"
)

// How an X link returns, proved black-box as mcp_return_test.go proves an
// MCP sign-in's: each test runs serve's wiring against the in-process X
// API and uses the HTTP API alone, so no assertion depends on how a client
// or a page is built.

// xLinkRig is a channel rig whose X adapter talks to an in-process X API.
type xLinkRig struct {
	*channelRig
	x *xapi.Server
}

// newXLinkRig returns an xLinkRig. Make it inside a synctest bubble.
func newXLinkRig(t *testing.T) *xLinkRig {
	t.Helper()

	api := xapi.New()
	network := pipenet.Serve(api)
	t.Cleanup(network.Close)

	clientSecret, bearer, refresh := port.NewSecret([]byte(api.ClientSecret)), port.NewSecret([]byte(api.BearerToken)), port.NewSecret([]byte(api.SignInAccount()))
	tokens := xTokens{path: t.TempDir() + "/" + xTokensFile, identity: testVaultIdentity(t), initial: refresh}

	r := newChannelRig(t, func(ag *app.Agent) {
		ag.Channels.X = x.New(x.Config{AccountID: api.AccountID, ClientID: api.ClientID, ClientSecret: clientSecret, BearerToken: bearer, Tokens: tokens}, network.Transport())
		ag.Channels.XRedirectURI, ag.Channels.Secrets = "https://dalbang.test/v1/x/oauth/callback", []port.Secret{clientSecret, bearer, refresh}
	})

	return &xLinkRig{channelRig: r, x: api}
}

// start has bearer's client start a link to bot and returns X's sign-in URL.
func (r *xLinkRig) start(bearer string, bot port.BotID) *url.URL {
	r.api.t.Helper()

	signIn := decodeAnswer[struct {
		URL string `json:"sign_in_url"`
	}](r.api.t, r.api.send(post("/v1/bots/"+string(bot)+"/x-link", nil).as(bearer), nethttp.StatusOK)).URL

	u, err := url.Parse(signIn)
	if err != nil {
		r.api.t.Fatal(err)
	}

	return u
}

// consent is a person at X: signed in to X as username, they approve the
// link of signIn, and X sends their browser back to the callback with their
// code and the link's state, the address consent returns.
func (r *xLinkRig) consent(signIn *url.URL, username string) string {
	q := signIn.Query()
	code := r.x.Consent(r.x.AddUser(username), q.Get("code_challenge"), q.Get("redirect_uri"), q.Get("scope"))

	return "/v1/x/oauth/callback?state=" + url.QueryEscape(q.Get("state")) + "&code=" + url.QueryEscape(code)
}

// status sends req and returns the status and the body of the answer,
// whatever the status.
func (r *xLinkRig) status(req request) (int, string) {
	rec := httptest.NewRecorder()
	r.api.handler.ServeHTTP(rec, req.build(r.api.t, "http://dalbang.test"))

	return rec.Code, rec.Body.String()
}

// load is a browser with no session that opens address, and returns the
// page it gets.
func (r *xLinkRig) load(address string) string {
	_, page := r.status(get(address))

	return page
}

// clientFinish is a signed-in client of bearer's that finishes the link
// whose redirect address is back with the handoff the page it was given
// holds, and, when the page holds none, with what the address carries.
func (r *xLinkRig) clientFinish(bearer, back, page string) int {
	body := map[string]string{"state": stateOf(r.api.t, back)}
	if state, handoff, ok := handoffIn(page); ok {
		body = map[string]string{"state": state, "handoff": handoff}
	}

	status, _ := r.status(post("/v1/x/oauth/finish", body).as(bearer))

	return status
}

// stateOf returns the state that the redirect address back carries.
func stateOf(t *testing.T, back string) string {
	t.Helper()

	u, err := url.Parse(back)
	if err != nil {
		t.Fatal(err)
	}

	return u.Query().Get("state")
}

// linked returns the username of the X account that bearer's account
// linked, or "" for none.
func (r *xLinkRig) linked(bearer string) string {
	r.api.t.Helper()

	var list struct {
		Channels []struct {
			Spec map[string]any `json:"spec"`
		} `json:"channels"`
	}
	if err := json.Unmarshal(r.api.send(get("/v1/channels").as(bearer), nethttp.StatusOK), &list); err != nil {
		r.api.t.Fatal(err)
	}

	for _, c := range list.Channels {
		if c.Spec["kind"] == "x" {
			username, _ := c.Spec["username"].(string)

			return username
		}
	}

	return ""
}

// TestXLinkReturn_starterFinishesHerOwnLink is the control: ada links her
// own X account, the way a person does, and her bot has it. It reaches the
// component the other tests attack.
func TestXLinkReturn_starterFinishesHerOwnLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newXLinkRig(t)
		back := r.consent(r.start(r.ada.AccessToken, r.bot), "ada_lovelace")
		page := r.load(back)

		status := r.clientFinish(r.ada.AccessToken, back, page)

		reached(t)

		if got := r.linked(r.ada.AccessToken); status != nethttp.StatusOK || got != "ada_lovelace" {
			t.Errorf("ada's own link: finish %d, linked %q; want 200 and ada_lovelace", status, got)
		}
	})
}

// TestXLinkReturn_anAddressPassedOnLinksNothing is the exploit. Ada starts a
// link and leads vic to its sign-in URL. Vic approves at X, whose redirect
// sends his browser to the callback with his code and ada's state; his
// browser loads the address, and he passes it on to ada, who loads it again
// and finishes with her own session in every shape the address and her
// knowledge of the state allow. His X account must reach no bot of hers.
func TestXLinkReturn_anAddressPassedOnLinksNothing(t *testing.T) {
	shapes := map[string]func(back string) map[string]string{
		"the state alone": func(back string) map[string]string { return map[string]string{"state": stateOf(t, back)} },
		"the state and the code as the secret": func(back string) map[string]string {
			u, _ := url.Parse(back)

			return map[string]string{"state": stateOf(t, back), "handoff": u.Query().Get("code")}
		},
		"the state as the secret": func(back string) map[string]string {
			return map[string]string{"state": stateOf(t, back), "handoff": stateOf(t, back)}
		},
	}

	for name, shape := range shapes {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newXLinkRig(t)
				back := r.consent(r.start(r.ada.AccessToken, r.bot), "vic_tim")
				r.load(back)
				second := r.load(back)

				status, _ := r.status(post("/v1/x/oauth/finish", shape(back)).as(r.ada.AccessToken))
				secondStatus := r.clientFinish(r.ada.AccessToken, back, second)

				reached(t)

				if got := r.linked(r.ada.AccessToken); got != "" {
					t.Errorf("ada finished a link with %s (%d) and with the second load (%d): her bot has %q; want vic's X account on no bot of hers", name, status, secondStatus, got)
				}
			})
		})
	}
}

// TestXLinkReturn_anotherAccountsPostIsRefusedAndSpendsTheLink: bob, signed
// in as himself, posts everything the page and the address of ada's link
// gave him, as when ada led him to it; the server refuses it, and the link
// is spent, so ada's own post of the same links nothing either.
func TestXLinkReturn_anotherAccountsPostIsRefusedAndSpendsTheLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newXLinkRig(t)
		bob := r.member("bob@example.com")
		back := r.consent(r.start(r.ada.AccessToken, r.bot), "bob_x")
		page := r.load(back)

		bobStatus := r.clientFinish(bob.AccessToken, back, page)
		adaStatus := r.clientFinish(r.ada.AccessToken, back, page)

		reached(t)

		if got := r.linked(r.ada.AccessToken); bobStatus != nethttp.StatusNotFound || adaStatus == nethttp.StatusOK || got != "" {
			t.Errorf("bob's post %d, ada's %d afterwards, ada's bot has %q; want 404, a refusal and no X account", bobStatus, adaStatus, got)
		}
	})
}

// member invites a member and returns their session.
func (r *xLinkRig) member(email string) sessionBody {
	r.api.t.Helper()

	invite := decodeAnswer[inviteBody](r.api.t, r.api.send(post("/v1/invites", inviteRequestBody{Email: email, Role: "member"}).as(r.ada.AccessToken), nethttp.StatusCreated))
	acceptance := inviteAcceptanceBody{Code: invite.Code, Email: email, Name: "Bob", Password: r.api.t.Name() + email}

	return decodeAnswer[sessionBody](r.api.t, r.api.send(post("/v1/invites/accept", acceptance), nethttp.StatusCreated))
}
