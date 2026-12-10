package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	nethttp "net/http"
	"net/url"
	"os"
	"regexp"
	"testing"

	"gosuda.org/dalbang/internal/app"
	mcpout "gosuda.org/dalbang/internal/out/mcp"
	"gosuda.org/dalbang/internal/port"
)

// How an MCP sign-in returns, proved black-box: each test runs the server as
// serve wires it, with the redirect path it configures, against a hostile
// authorization server, and uses the HTTP API alone, so no assertion depends
// on how a client or a page is built. A test prints FIX_PROOF_REACHED just
// before its assertion, so a failure before that line is a setup failure, not
// a refused attack.

// reached marks that a test got as far as its assertion.
func reached(t *testing.T) {
	t.Helper()

	_, _ = fmt.Fprintln(os.Stdout, "FIX_PROOF_REACHED", t.Name())
}

// returnRig is the server, its hostile authorization server and ada, the
// owner of every server the test adds.
type returnRig struct {
	t       *testing.T
	s       *inProcess
	hostile *hostileMCP
	ada     sessionBody
	servers int
}

func newReturnRig(t *testing.T) *returnRig {
	t.Helper()

	hostile := newHostileMCP(t, func(s string) string { return s })
	s := startInProcess(t, t.TempDir(), app.Computers{}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		client := mcpout.New(hostile.Client().Transport, "test")
		ag.Model, ag.MCP.Client, ag.MCP.OAuth = scripted(), client, client

		return ag, err
	})
	_, ada := s.claim(t)

	return &returnRig{t: t, s: s, hostile: hostile, ada: ada}
}

// member invites a member and returns their session.
func (r *returnRig) member(email string) sessionBody {
	r.t.Helper()

	invite := decodeAnswer[inviteBody](r.t, r.s.expect(r.t, post("/v1/invites", inviteRequestBody{Email: email, Role: "member"}).as(r.ada.AccessToken), nethttp.StatusCreated))
	acceptance := inviteAcceptanceBody{Code: invite.Code, Email: email, Name: "Bob", Password: r.t.Name() + email}

	return decodeAnswer[sessionBody](r.t, r.s.expect(r.t, post("/v1/invites/accept", acceptance), nethttp.StatusCreated))
}

// signIn adds an OAuth server of ada's, which starts a sign-in, and returns
// the server's ID and the sign-in's URL.
func (r *returnRig) signIn() (port.MCPServerID, string) {
	r.t.Helper()

	r.servers++

	added := map[string]any{
		"name": fmt.Sprintf("oauth%d", r.servers), "enabled": true,
		"transport": map[string]string{"kind": "streamable_http", "url": hostileOrigin + "/oauth"}, "auth": map[string]string{"kind": "oauth"},
	}

	conn := decodeAnswer[struct {
		Server    struct{ ID port.MCPServerID } `json:"server"`
		SignInURL string                        `json:"sign_in_url"`
	}](r.t, r.s.expect(r.t, post("/v1/mcp-servers", added).as(r.ada.AccessToken), nethttp.StatusCreated))

	if conn.SignInURL == "" {
		r.t.Fatal("the OAuth server's connection has no sign-in URL")
	}

	return conn.Server.ID, conn.SignInURL
}

// approve is the person at the authorization server: see approveSignIn.
func (r *returnRig) approve(signInURL string) *url.URL {
	r.t.Helper()

	return approveSignIn(r.t, r.hostile, signInURL)
}

// load is a browser, with no session, that opens the redirect address on the
// server, and returns the page it gets.
func (r *returnRig) load(address *url.URL) string {
	r.t.Helper()

	return loadPage(r.t, r.s.base+address.RequestURI())
}

// approveSignIn is the person at the authorization server: their browser
// opens signInURL, and the authorization server sends it back to the
// redirect address, with the code of their authorization and the sign-in's
// state, which approveSignIn returns.
func approveSignIn(t *testing.T, hostile *hostileMCP, signInURL string) *url.URL {
	t.Helper()

	browser := hostile.Client()
	browser.CheckRedirect = func(*nethttp.Request, []*nethttp.Request) error { return nethttp.ErrUseLastResponse }

	req, err := nethttp.NewRequestWithContext(t.Context(), nethttp.MethodGet, signInURL, nethttp.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	back, err := resp.Location()
	if err != nil {
		t.Fatalf("the authorization server sent the browser nowhere: %v", err)
	}

	return back
}

// loadPage is a browser with no session that opens address, and returns the
// page it gets.
func loadPage(t *testing.T, address string) string {
	t.Helper()

	req, err := nethttp.NewRequestWithContext(t.Context(), nethttp.MethodGet, address, nethttp.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := nethttp.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	page, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return string(page)
}

// finish posts body to the finish route with the session of bearer, and
// returns the status.
func (r *returnRig) finish(bearer string, body any) int {
	r.t.Helper()

	resp, err := nethttp.DefaultClient.Do(post("/v1/mcp/oauth/finish", body).as(bearer).build(r.t, r.s.base))
	if err != nil {
		r.t.Fatal(err)
	}

	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	return resp.StatusCode
}

// clientFinish is a signed-in client of bearer's that finishes the sign-in
// whose redirect address is back with the handoff the page it was given
// holds, and, when the page holds none, with what the address carries.
func (r *returnRig) clientFinish(bearer string, back *url.URL, page string) int {
	r.t.Helper()

	if state, handoff, ok := handoffIn(page); ok {
		return r.finish(bearer, map[string]string{"state": state, "handoff": handoff})
	}

	return r.finish(bearer, map[string]string{"state": back.Query().Get("state"), "code": back.Query().Get("code")})
}

// ready reports whether ada's server id is Ready.
func (r *returnRig) ready(id port.MCPServerID) bool {
	r.t.Helper()

	list := decodeAnswer[struct {
		Servers []struct {
			ID    port.MCPServerID `json:"id"`
			State string           `json:"state"`
		} `json:"servers"`
	}](r.t, r.s.expect(r.t, get("/v1/mcp-servers").as(r.ada.AccessToken), nethttp.StatusOK))

	for _, server := range list.Servers {
		if server.ID == id {
			return server.State == "ready"
		}
	}

	r.t.Fatalf("ada has no server %s", id)

	return false
}

// tokensIssued is how many access tokens the authorization server issued.
func (r *returnRig) tokensIssued() int {
	r.hostile.mu.Lock()
	defer r.hostile.mu.Unlock()

	return len(r.hostile.access)
}

// postedHandoff finds the handoff a page posts on a BroadcastChannel.
var postedHandoff = regexp.MustCompile(`new BroadcastChannel\(".*"\)\.postMessage\((".*")\)</script>`)

// handoffIn returns the state and the secret that page posts as the handoff
// of a sign-in, and false for a page that posts none.
func handoffIn(page string) (state, handoff string, ok bool) {
	match := postedHandoff.FindStringSubmatch(page)
	if match == nil {
		return "", "", false
	}

	var message string
	if json.Unmarshal([]byte(match[1]), &message) != nil {
		return "", "", false
	}

	var posted map[string]string
	if json.Unmarshal([]byte(message), &posted) != nil {
		return "", "", false
	}

	return posted["state"], posted["handoff"], posted["state"] != "" && posted["handoff"] != ""
}

// TestMCPReturn_ownerFinishesHerOwnSignIn is the control: ada signs in to a
// server of her own, the way a person does, and the server is Ready. It
// reaches the component the other tests attack.
func TestMCPReturn_ownerFinishesHerOwnSignIn(t *testing.T) {
	r := newReturnRig(t)
	id, signInURL := r.signIn()
	back := r.approve(signInURL)
	page := r.load(back)

	status := r.clientFinish(r.ada.AccessToken, back, page)

	reached(t)

	if status != nethttp.StatusOK || !r.ready(id) || r.tokensIssued() == 0 {
		t.Errorf("ada's own sign-in: finish %d, ready %v, %d tokens issued; want 200, Ready and tokens", status, r.ready(id), r.tokensIssued())
	}
}

// TestMCPReturn_anAddressPassedOnFinishesNothing is the exploit. Ada starts a
// sign-in and leads vic to its URL. Vic approves at the authorization
// server, whose redirect sends his browser to the callback with his code and
// ada's state; his browser loads the address, and he passes it on to ada,
// who finishes the sign-in of her own server with her own session in every
// shape the address and her knowledge of the state allow. His authorization
// must reach no server of hers.
func TestMCPReturn_anAddressPassedOnFinishesNothing(t *testing.T) {
	shapes := map[string]func(back *url.URL) map[string]string{
		"the state and the code": func(b *url.URL) map[string]string {
			return map[string]string{"state": b.Query().Get("state"), "code": b.Query().Get("code")}
		},
		"the state and the code as the secret": func(b *url.URL) map[string]string {
			return map[string]string{"state": b.Query().Get("state"), "handoff": b.Query().Get("code")}
		},
		"the state alone": func(b *url.URL) map[string]string { return map[string]string{"state": b.Query().Get("state")} },
		"the state as the secret": func(b *url.URL) map[string]string {
			return map[string]string{"state": b.Query().Get("state"), "handoff": b.Query().Get("state")}
		},
	}

	for name, shape := range shapes {
		t.Run(name, func(t *testing.T) {
			r := newReturnRig(t)
			id, signInURL := r.signIn()
			back := r.approve(signInURL)
			r.load(back)

			status := r.finish(r.ada.AccessToken, shape(back))

			reached(t)

			if r.ready(id) || r.tokensIssued() != 0 {
				t.Errorf("ada finished a sign-in with %s (%d): her server is Ready: %v, %d tokens issued; want vic's authorization to reach no server of hers", name, status, r.ready(id), r.tokensIssued())
			}
		})
	}
}

// TestMCPReturn_aSecondLoadFinishesNothing is a variant of the exploit with
// another carrier: the address is loaded again, by a browser that has seen
// the first load's page or not, and ada finishes with her session whatever
// that second page gave her, or the address when it gave nothing.
func TestMCPReturn_aSecondLoadFinishesNothing(t *testing.T) {
	r := newReturnRig(t)
	id, signInURL := r.signIn()
	back := r.approve(signInURL)
	r.load(back)
	second := r.load(back)

	status := r.clientFinish(r.ada.AccessToken, back, second)

	reached(t)

	if r.ready(id) || r.tokensIssued() != 0 {
		t.Errorf("ada finished with the second load of the address (%d): her server is Ready: %v, %d tokens issued; want none", status, r.ready(id), r.tokensIssued())
	}
}

// TestMCPReturn_aSecondLoadGivesNoSecret: the first load of the redirect
// address gives the browser a secret to hand over, and the second, with the
// same state and code, gives none.
func TestMCPReturn_aSecondLoadGivesNoSecret(t *testing.T) {
	r := newReturnRig(t)
	_, signInURL := r.signIn()
	back := r.approve(signInURL)

	_, _, first := handoffIn(r.load(back))
	_, _, second := handoffIn(r.load(back))

	reached(t)

	if !first || second {
		t.Errorf("the first load gave a secret: %v, the second: %v; want one, then none", first, second)
	}
}

// TestMCPReturn_anotherAccountsPostIsRefusedAndSpendsTheSignIn: bob, signed in
// as himself, posts everything the page and the address of ada's sign-in
// gave him, as when ada led him to it; the server refuses it and does not
// exchange the code, and the sign-in is spent, so ada's own post of the same
// completes nothing either.
func TestMCPReturn_anotherAccountsPostIsRefusedAndSpendsTheSignIn(t *testing.T) {
	r := newReturnRig(t)
	bob := r.member("bob@example.com")
	id, signInURL := r.signIn()
	back := r.approve(signInURL)
	page := r.load(back)

	bobStatus := r.clientFinish(bob.AccessToken, back, page)
	adaStatus := r.clientFinish(r.ada.AccessToken, back, page)

	reached(t)

	if bobStatus != nethttp.StatusNotFound || adaStatus == nethttp.StatusOK || r.ready(id) || r.tokensIssued() != 0 {
		t.Errorf("bob's post %d, ada's %d afterwards, ready %v, %d tokens issued; want 404, a refusal, not Ready and no tokens", bobStatus, adaStatus, r.ready(id), r.tokensIssued())
	}
}
