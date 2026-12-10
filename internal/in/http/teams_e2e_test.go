package http_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	nethttp "net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"filippo.io/age"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/dal"
	"gosuda.org/dalbang/internal/fake/channels"
	"gosuda.org/dalbang/internal/fake/disk"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/fake/speech"
	"gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/port"
)

var teamModel = port.ModelRef{Provider: port.ProviderXAI, ID: "grok-team"}

// org is the real app on a store behind the API, with two teams, A and
// B, each of an owner, a manager, a member and a second member, target;
// an account in no team, outside; the instance admin, root; and spare, an
// account in no team that a new team may take as its owner. Every person
// keeps a private bot and a private skill. Each team's owner shares a
// Team Bot, its member has a chat with it, and its member publishes a
// skill to it.
type org struct {
	t     *testing.T
	repo  port.Repo
	app   *app.App
	h     nethttp.Handler
	model *model.Model

	token    map[string]string
	account  map[string]port.AccountID
	team     map[string]port.TeamID
	ownBot   map[string]port.BotID
	ownSkill map[string]port.SkillID
	teamBot  map[string]port.BotID
	chat     map[string]port.BotID
	shared   map[string]port.SkillID
}

// discoveredIdP is a provider whose Discovery always answers, so setting a
// team's provider reaches the role check and storage; it signs nobody in.
type discoveredIdP struct{}

func (discoveredIdP) AuthURL(_ context.Context, a port.OIDCAuthorization) (string, error) {
	return a.Client.Issuer + "/authorize?state=" + a.State, nil
}

func (discoveredIdP) Exchange(context.Context, port.OIDCAuthorization, string) (port.OIDCClaims, error) {
	return port.OIDCClaims{}, port.ErrUnauthenticated
}

// ssoProviderBody is a valid provider for team A, with a fresh secret.
func (o *org) ssoProviderBody() string {
	return fmt.Sprintf(`{"issuer":"https://idp.example","client_id":"dalbang","client_secret":%q,"email_domain":"example.com"}`, rand.Text())
}

// newOrg builds the org on repo, team A with a sign-on provider. Make it inside a synctest bubble when
// repo is a memrepo.
func newOrg(t *testing.T, repo port.Repo) *org {
	t.Helper()

	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}

	o := &org{
		t: t, repo: repo, model: model.New(port.ModelCapabilities{}, teamModel),
		token: map[string]string{}, account: map[string]port.AccountID{}, team: map[string]port.TeamID{},
		ownBot: map[string]port.BotID{}, ownSkill: map[string]port.SkillID{}, teamBot: map[string]port.BotID{},
		chat: map[string]port.BotID{}, shared: map[string]port.SkillID{},
	}

	ag := app.Agent{
		Model: o.model, VaultIdentity: id, Speech: &speech.Speech{},
		SSO: app.SSO{
			OIDC: discoveredIdP{}, RedirectURI: "https://dalbang.example/v1/sso/callback", WebReturn: "https://dalbang.example/",
		},
		// Voice, Slack and X are on, so a route of theirs reaches its bot check,
		// the one that must answer a chat of another account as it answers no bot.
		Channels: app.Channels{
			Slack: channels.NewSlack(rand.Text(), rand.Text()), X: channels.NewX(), XRedirectURI: "https://dalbang.example/v1/x/oauth/callback",
		},
	}

	if o.app, err = app.New(o.repo, app.Computers{}, ag, &disk.Meter{}); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := o.app.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})

	if o.h, err = http.New(o.app, http.Config{}, testBuild, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	o.person("root", port.RoleAdmin)
	o.person("outside", port.RoleMember)
	o.person("spare", port.RoleMember)

	for _, team := range []string{"A", "B"} {
		o.buildTeam(team)
	}

	o.wantJSON("root", call{"PUT", "/v1/teams/" + string(o.team["A"]) + "/sso", o.ssoProviderBody()}, 200, nil)

	return o
}

// person stores an account with a session, as a sign-in would without
// argon2id's cost, and gives it a private bot and skill.
func (o *org) person(name string, role port.Role) {
	o.t.Helper()

	now := time.Now()
	acc := port.Account{ID: port.AccountID("acc-" + name), Email: name + "@example.com", Name: name, Role: role, CreatedAt: now}
	token := rand.Text()
	rec := port.SessionRecord{ID: port.SessionID("ses-" + name), AccountID: acc.ID, Current: port.SessionHashes{
		AccessHash: sha256.Sum256([]byte(token)), AccessExpiresAt: now.Add(24 * 365 * time.Hour),
		RefreshHash: sha256.Sum256([]byte(rand.Text())), RefreshExpiresAt: now.Add(24 * 365 * time.Hour),
	}}

	err := o.repo.Tx(o.t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.CreateAccount(ctx, acc, "$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHQ$c29tZWhhc2g"); err != nil {
			return err
		}

		return tx.CreateSession(ctx, rec)
	})
	if err != nil {
		o.t.Fatalf("person %s: %v", name, err)
	}

	o.token[name], o.account[name] = token, acc.ID

	var bot struct {
		ID port.BotID `json:"id"`
	}
	o.wantJSON(name, call{"POST", "/v1/bots", `{"name":"Own","model":{"provider":"xai","id":"grok-team"},"instructions":""}`}, 201, &bot)
	o.ownBot[name] = bot.ID

	var skill struct {
		ID port.SkillID `json:"id"`
	}
	o.wantJSON(name, call{"POST", "/v1/skills", `{"name":"notes","description":"Use for notes.","instructions":"Take notes.","files":[]}`}, 201, &skill)
	o.ownSkill[name] = skill.ID
}

// buildTeam creates team with its people, its Team Bot, its member's chat
// and its member's published skill, through the API.
func (o *org) buildTeam(team string) {
	o.t.Helper()

	owner, manager, member, target := "owner"+team, "manager"+team, "member"+team, "target"+team
	for _, name := range []string{owner, manager, member, target} {
		o.person(name, port.RoleMember)
	}

	var created struct {
		ID port.TeamID `json:"id"`
	}
	o.wantJSON("root", call{"POST", "/v1/teams", fmt.Sprintf(`{"name":"Team %s","owner_id":%q}`, team, o.account[owner])}, 201, &created)
	o.team[team] = created.ID

	for name, role := range map[string]port.TeamRole{manager: port.TeamManager, member: port.TeamMember, target: port.TeamMember} {
		o.wantJSON(name, call{"POST", "/v1/teams/join", fmt.Sprintf(`{"code":%q}`, o.invite(owner, role))}, 200, nil)
	}

	var bot struct {
		ID port.BotID `json:"id"`
	}
	o.wantJSON(owner, call{"POST", "/v1/bots", `{"name":"Helper","model":{"provider":"xai","id":"grok-team"},"instructions":"Help the team."}`}, 201, &bot)
	o.wantJSON(owner, call{"POST", "/v1/bots/" + string(bot.ID) + "/share", `{"shared":true}`}, 200, nil)
	o.teamBot[team] = bot.ID

	var chat struct {
		ID      port.BotID `json:"id"`
		TeamBot port.BotID `json:"team_bot_id"`
	}
	o.wantJSON(member, call{"POST", "/v1/team/bots/" + string(bot.ID) + "/chat", ""}, 201, &chat)
	o.chat[team] = chat.ID

	if chat.TeamBot != bot.ID {
		o.t.Fatalf("team %s: the chat answers team_bot_id %q, want %q", team, chat.TeamBot, bot.ID)
	}

	var skill struct {
		ID port.SkillID `json:"id"`
	}
	o.wantJSON(member, call{"POST", "/v1/skills", `{"name":"release","description":"Use to release.","instructions":"Tag it.","files":[]}`}, 201, &skill)
	o.wantJSON(member, call{"POST", "/v1/skills/" + string(skill.ID) + "/publish", fmt.Sprintf(`{"team_id":%q}`, created.ID)}, 200, nil)
	o.shared[team] = skill.ID
}

// invite returns the code of an invite by into its team as role.
func (o *org) invite(by string, role port.TeamRole) string {
	o.t.Helper()

	var inv struct {
		Code string `json:"code"`
	}
	o.wantJSON(by, call{"POST", "/v1/invites", fmt.Sprintf(`{"role":"member","team_role":%q}`, role)}, 201, &inv)

	return inv.Code
}

// do sends a request as name, or with no session for an empty name.
func (o *org) do(name, method, path, body string) (int, []byte) {
	o.t.Helper()

	return o.send(name, method, path, payload{contentType: "application/json", body: body})
}

// payload is a request body and its content type.
type payload struct{ contentType, body string }

// send is do with a body of any content type.
func (o *org) send(name, method, path string, p payload) (int, []byte) {
	o.t.Helper()

	r := httptest.NewRequestWithContext(o.t.Context(), method, path, strings.NewReader(p.body))
	if p.body != "" {
		r.Header.Set("Content-Type", p.contentType)
	}

	if name != "" {
		r.Header.Set("Authorization", "Bearer "+o.token[name])
	}

	rec := httptest.NewRecorder()
	o.h.ServeHTTP(rec, r)

	return rec.Code, rec.Body.Bytes()
}

// call is one request.
type call struct{ method, path, body string }

// wantJSON fails the test unless name's request c answers status, and
// decodes the answer into out when it is not nil.
func (o *org) wantJSON(name string, c call, status int, out any) {
	o.t.Helper()

	got, raw := o.do(name, c.method, c.path, c.body)
	if got != status {
		o.t.Fatalf("%s %s %s as %s: %d %s, want %d", c.method, c.path, c.body, name, got, raw, status)
	}

	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			o.t.Fatalf("%s %s: decode %s: %v", c.method, c.path, raw, err)
		}
	}
}

// codeOf is the error code an answer carries, "ok" for a 2xx.
func codeOf(status int, raw []byte) string {
	if status/100 == 2 {
		return "ok"
	}

	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &e)

	return e.Code
}

// errorOf is the code and message of an error answer, which two answers
// share when they say the same.
func errorOf(status int, raw []byte) string {
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &e)

	return fmt.Sprintf("%d %s: %s", status, e.Code, e.Message)
}

// The columns of the role table in docs/api.md, and the account of team A
// that stands in each.
var roleColumns = [5]string{"ownerA", "managerA", "memberA", "outside", "root"}

// roleTable is the role table of docs/api.md's Teams section, written out
// cell by cell as the oracle. A row naming two routes is two rows here.
var roleTable = []struct {
	route string
	cells [5]string
}{
	{"POST /v1/teams", [5]string{"-", "-", "-", "-", "yes"}},
	{"GET /v1/teams", [5]string{"-", "-", "-", "-", "yes"}},
	{"GET /v1/team", [5]string{"yes", "yes", "yes", "not_found", "not_found"}},
	{"PUT /v1/teams/{id}/policy", [5]string{"yes", "forbidden", "forbidden", "not_found", "not_found"}},
	{"GET /v1/teams/{id}/members", [5]string{"yes", "yes", "yes", "not_found", "not_found"}},
	{"PUT /v1/teams/{id}/members/{account_id}", [5]string{"yes", "members only", "forbidden", "not_found", "not_found"}},
	{"DELETE /v1/teams/{id}/members/{account_id}", [5]string{"yes", "members only, and itself", "itself", "not_found", "not_found"}},
	{"GET /v1/teams/{id}/audit", [5]string{"yes", "yes", "forbidden", "not_found", "not_found"}},
	{"POST /v1/teams/join", [5]string{"conflict", "conflict", "conflict", "yes", "yes"}},
	{"POST /v1/invites", [5]string{"yes", "yes", "forbidden", "forbidden", "forbidden"}},
	{"PUT /v1/teams/{id}/sso", [5]string{"forbidden", "forbidden", "forbidden", "forbidden", "yes"}},
	{"DELETE /v1/teams/{id}/sso", [5]string{"forbidden", "forbidden", "forbidden", "forbidden", "yes"}},
	{"POST /v1/bots/{id}/share", [5]string{"own bots", "own bots", "own bots", "not_found", "not_found"}},
	{"GET /v1/team/bots", [5]string{"yes", "yes", "yes", "not_found", "not_found"}},
	{"POST /v1/team/bots/{id}/chat", [5]string{"yes", "yes", "yes", "not_found", "not_found"}},
	{"GET /v1/team/skills", [5]string{"yes", "yes", "yes", "not_found", "not_found"}},
	{"POST /v1/skills/{id}/publish", [5]string{"yes", "yes", "yes", "not_found", "not_found"}},
}

// target is what a cell's request acts on: the route's usual object; for
// the member routes, team A's owner or the caller itself; for sharing,
// another account's bot.
type target string

const (
	usual   target = "usual"
	anOwner target = "owner"
	itself  target = "itself"
	others  target = "others"
)

// outcomes reads a cell of the docs' table: the answer each target gets.
func outcomes(cell string) map[target]string {
	switch cell {
	case "yes":
		return map[target]string{usual: "ok"}
	case "-":
		return map[target]string{usual: "forbidden"}
	case "members only":
		return map[target]string{usual: "ok", anOwner: "forbidden"}
	case "members only, and itself":
		return map[target]string{usual: "ok", anOwner: "forbidden", itself: "ok"}
	case "itself":
		return map[target]string{usual: "forbidden", itself: "ok"}
	case "own bots":
		return map[target]string{usual: "ok", others: "not_found"}
	default:
		return map[target]string{usual: cell}
	}
}

// request is the request caller sends on route at tg, against team A.
func (o *org) request(route, caller string, tg target) (string, string, string) {
	method, path, _ := strings.Cut(route, " ")
	member := o.account["targetA"]

	switch tg {
	case anOwner:
		member = o.account["ownerA"]
	case itself:
		member = o.account[caller]
	case usual, others:
	}

	bot := o.ownBot[caller]
	if tg == others {
		bot = o.ownBot["targetA"]
	}

	policy, err := json.Marshal(port.DefaultTeamPolicy)
	if err != nil {
		o.t.Fatal(err)
	}

	path = strings.NewReplacer(
		"{account_id}", string(member),
		"/v1/bots/{id}", "/v1/bots/"+string(bot),
		"/v1/team/bots/{id}", "/v1/team/bots/"+string(o.teamBot["A"]),
		"/v1/skills/{id}", "/v1/skills/"+string(o.ownSkill[caller]),
		"{id}", string(o.team["A"]),
	).Replace(path)

	body := map[string]string{
		"POST /v1/teams":                          fmt.Sprintf(`{"name":"New","owner_id":%q}`, o.account["spare"]),
		"PUT /v1/teams/{id}/policy":               fmt.Sprintf(`{"name":"Research","policy":%s}`, policy),
		"PUT /v1/teams/{id}/members/{account_id}": `{"role":"member"}`,
		"POST /v1/teams/join":                     fmt.Sprintf(`{"code":%q}`, o.invite("ownerA", port.TeamMember)),
		"POST /v1/invites":                        `{"role":"member","team_role":"member"}`,
		"POST /v1/bots/{id}/share":                `{"shared":true}`,
		"POST /v1/skills/{id}/publish":            fmt.Sprintf(`{"team_id":%q}`, o.team["A"]),
		"PUT /v1/teams/{id}/sso":                  fmt.Sprintf(`{"issuer":"https://idp.example","client_id":"dalbang","client_secret":%q,"email_domain":"example.com"}`, rand.Text()),
	}[route]

	return method, path, body
}

// TestTeamRoutes_answerAsTheRoleTableSays: every route of the Teams section
// answers each column of docs/api.md's role table as its cell says, each
// cell on a fresh org, since a cell's call may change it.
func TestTeamRoutes_answerAsTheRoleTableSays(t *testing.T) {
	for _, row := range roleTable {
		for i, caller := range roleColumns {
			for tg, want := range outcomes(row.cells[i]) {
				t.Run(fmt.Sprintf("%s/%s/%s", row.route, caller, tg), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						o := newOrg(t, memrepo.New())
						method, path, body := o.request(row.route, caller, tg)

						status, raw := o.do(caller, method, path, body)
						if got := codeOf(status, raw); got != want {
							t.Errorf("%s %s as %s: %d %s, want %s", method, path, caller, status, raw, want)
						}
					})
				})
			}
		}
	}
}

// TestSSOProvider_refusesBeforeReadingTheInput: a team's provider, as a
// new team, is the instance admin's alone, so every other caller is
// forbidden whatever it sends, as the role table says: an invalid
// provider, a body of the wrong types, of undocumented fields or of no
// JSON at all included.
func TestSSOProvider_refusesBeforeReadingTheInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())
		path := "/v1/teams/" + string(o.team["A"]) + "/sso"
		bodies := []string{`{"issuer":"http://idp.example?x=1","client_id":"","client_secret":"","email_domain":""}`, `{"issuer":1}`, `{"x":1}`, `not json`}

		for _, caller := range []string{"ownerA", "managerA", "memberA", "outside"} {
			for _, body := range bodies {
				o.wantForbidden(caller, "PUT", path, body)
				o.wantForbidden(caller, "POST", "/v1/teams", body)
			}
		}

		if status, raw := o.do("root", "PUT", path, `{"issuer":"http://idp.example","client_id":"","client_secret":"","email_domain":""}`); codeOf(status, raw) != "invalid" {
			t.Errorf("an invalid provider from the admin: %d %s, want invalid", status, raw)
		}
	})
}

// wantForbidden fails the test unless caller's call answers forbidden.
func (o *org) wantForbidden(caller, method, path, body string) {
	o.t.Helper()

	if status, raw := o.do(caller, method, path, body); codeOf(status, raw) != "forbidden" {
		o.t.Errorf("%s %s from %s with %s: %d %s, want forbidden", method, path, caller, body, status, raw)
	}
}

// TestRouteAccess_agreesWithTheRoleTable: each route of the docs' role
// table has a row in the route table, and one the route table gives to a
// team's roles, which TestTeamRoutes_neverReachAnotherTeam calls from
// outside the team, answers not_found to no team and to the admin in the
// docs; every route that takes a session answers 401 without one. What
// each role gets of a route is TestTeamRoutes_answerAsTheRoleTableSays's
// to check, against the use cases themselves.
func TestRouteAccess_agreesWithTheRoleTable(t *testing.T) {
	rows := http.RouteAccess()

	for _, row := range roleTable {
		access, ok := rows[row.route]
		if !ok {
			t.Errorf("%s has no row in the route table", row.route)

			continue
		}

		if access.Who != "team" {
			continue
		}

		if row.cells[3] != "not_found" || row.cells[4] != "not_found" {
			t.Errorf("%s: a team route answers %q to no team and %q to the admin, want not_found", row.route, row.cells[3], row.cells[4])
		}
	}

	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())

		for route, access := range rows {
			if access.Who == "key" || access.Who == "socket" {
				continue
			}

			method, path, _ := strings.Cut(route, " ")
			path = strings.NewReplacer("{id}", "x", "{account_id}", "x", "{ref}", "x", "{trigger_id}", "x").Replace(path)

			status, raw := o.do("", method, path, "")
			if (access.Who == "anyone") == (status == nethttp.StatusUnauthorized) {
				t.Errorf("%s without a session: %d %s, but its row says %s", route, status, raw, access.Who)
			}
		}
	})
}

// bodyOf is a valid request body of route, so a call reaches its use case
// rather than failing on its input; empty for a route that takes none.
func (o *org) bodyOf(route string) string {
	o.t.Helper()

	policy, err := json.Marshal(port.DefaultTeamPolicy)
	if err != nil {
		o.t.Fatal(err)
	}

	return map[string]string{
		"PUT /v1/teams/{id}/policy":               fmt.Sprintf(`{"name":"Taken","policy":%s}`, policy),
		"PUT /v1/teams/{id}/members/{account_id}": `{"role":"member"}`,
		"PUT /v1/bots/{id}":                       `{"name":"Mine","model":{"provider":"xai","id":"grok-team"},"instructions":""}`,
		"POST /v1/bots/{id}/messages":             `{"text":"What did they ask you?"}`,
		"POST /v1/bots/{id}/channels":             `{"spec":{"kind":"slack","app_token_item":"item-app","bot_token_item":"item-bot"},"enabled":true}`,
		"POST /v1/bots/{id}/voice-memos":          string(speech.Say("What did they ask you?")),
		"POST /v1/bots/{id}/routines":             `{"name":"Spy","instructions":"Report.","paused":true,"triggers":[{"kind":"webhook"}]}`,
		"POST /v1/bots/{id}/share":                `{"shared":true}`,
		"POST /v1/skills/{id}/publish":            `{"team_id":""}`,
	}[route]
}

// contentTypeOf is the content type of route's request body: JSON, but for
// a voice memo's audio.
func contentTypeOf(route string) string {
	if route == "POST /v1/bots/{id}/voice-memos" {
		return "audio/pcm"
	}

	return "application/json"
}

// idsOfA are the IDs of team A's objects that the first parameter of path
// can name, by the path before it. A route this does not know fails the
// test, so a new route cannot escape it.
func (o *org) idsOfA(route, path string) []string {
	o.t.Helper()

	switch {
	case strings.HasPrefix(path, "/v1/teams/{id}"):
		return []string{string(o.team["A"])}
	case strings.HasPrefix(path, "/v1/bots/{id}"), strings.HasPrefix(path, "/v1/team/bots/{id}"):
		return []string{string(o.teamBot["A"]), string(o.chat["A"]), string(o.ownBot["memberA"])}
	case strings.HasPrefix(path, "/v1/skills/{id}"):
		return []string{string(o.shared["A"]), string(o.ownSkill["memberA"])}
	default:
		o.t.Errorf("%s names an object of a kind this test does not know: add team A's", route)

		return nil
	}
}

// wantUnknown fails the test unless caller's call on path with id answers
// not_found, exactly as with an ID nobody has.
func (o *org) wantUnknown(caller, route, path, id string) {
	o.t.Helper()

	method, _, _ := strings.Cut(route, " ")
	body := payload{contentType: contentTypeOf(route), body: o.bodyOf(route)}
	status, raw := o.send(caller, method, strings.Replace(path, "{id}", id, 1), body)
	uStatus, uRaw := o.send(caller, method, strings.Replace(path, "{id}", rand.Text(), 1), body)

	if status != nethttp.StatusNotFound || errorOf(status, raw) != errorOf(uStatus, uRaw) {
		o.t.Errorf("%s on %s as %s: %s, on an unknown ID %s; want the same not_found", route, id, caller, errorOf(status, raw), errorOf(uStatus, uRaw))
	}
}

// TestTeamRoutes_neverReachAnotherTeam: no member of team B, whatever its
// role, nor the account in no team, nor the instance admin, reaches team
// A's team, members, Team Bot, chat, skills or audit log through any team
// route that names an ID: each such call answers exactly as the same call
// with an unknown ID, not_found. Publishing to A answers as publishing to
// an unknown team, and the routes that name no ID show none of A's IDs.
func TestTeamRoutes_neverReachAnotherTeam(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())

		for _, caller := range []string{"ownerB", "managerB", "memberB", "outside", "root"} {
			for route, access := range http.RouteAccess() {
				_, path, _ := strings.Cut(route, " ")
				if access.Who != "team" || !strings.Contains(path, "{id}") {
					continue
				}

				path = strings.ReplaceAll(path, "{account_id}", string(o.account["targetA"]))
				for _, id := range o.idsOfA(route, path) {
					o.wantUnknown(caller, route, path, id)
				}
			}

			o.wantNoTeamA(caller)
		}
	})
}

// wantNoTeamA checks that caller can neither publish its skill to team A
// nor see any of A's IDs on the routes that name none.
func (o *org) wantNoTeamA(caller string) {
	o.t.Helper()

	publish := "/v1/skills/" + string(o.ownSkill[caller]) + "/publish"
	status, raw := o.do(caller, "POST", publish, fmt.Sprintf(`{"team_id":%q}`, o.team["A"]))
	uStatus, uRaw := o.do(caller, "POST", publish, fmt.Sprintf(`{"team_id":%q}`, rand.Text()))

	if status != nethttp.StatusNotFound || errorOf(status, raw) != errorOf(uStatus, uRaw) {
		o.t.Errorf("%s publishing to team A: %s, to an unknown team %s", caller, errorOf(status, raw), errorOf(uStatus, uRaw))
	}

	var seen strings.Builder
	for _, path := range []string{"/v1/team", "/v1/team/bots", "/v1/team/skills"} {
		_, raw := o.do(caller, "GET", path, "")
		seen.Write(raw)
	}

	for _, id := range []string{string(o.team["A"]), string(o.teamBot["A"]), string(o.chat["A"]), string(o.shared["A"])} {
		if strings.Contains(seen.String(), id) {
			o.t.Errorf("%s sees team A's %s", caller, id)
		}
	}
}

// TestChat_privateToItsOwner: a chat's transcript, events, memory, routines
// and cards are its owner's alone, and a Team Bot's its owner's: on every
// bot route, the Team Bot's owner gets for a member's chat, and the member
// for the Team Bot, what each gets for an unknown bot, and neither can
// watch the other's.
func TestChat_privateToItsOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())

		for route, access := range http.RouteAccess() {
			_, path, _ := strings.Cut(route, " ")
			if access.Who == "socket" || !strings.HasPrefix(path, "/v1/bots/{id}") {
				continue
			}

			o.wantUnknown("ownerA", route, path, string(o.chat["A"]))
			o.wantUnknown("memberA", route, path, string(o.teamBot["A"]))
		}

		for name, bot := range map[string]port.BotID{"ownerA": o.chat["A"], "memberA": o.teamBot["A"]} {
			p, err := o.app.Authenticate(t.Context(), o.token[name])
			if err != nil {
				t.Fatal(err)
			}

			err = o.app.WatchBot(t.Context(), p, port.BotCursor{Bot: bot}, func(port.Event) error { return nil })
			if code, _ := port.Classify(err); code != port.CodeNotFound {
				t.Errorf("%s watching %s: %v, want not_found", name, bot, err)
			}
		}
	})
}

// TestTeamBot_avatarReachesItsMembers: a Team Bot's avatar becomes its
// chats', those open when it changes and those opened after, and each
// chat's owner fetches it as any avatar of its bots, while an account
// outside the team still cannot.
func TestTeamBot_avatarReachesItsMembers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := memrepo.New()
		o := newOrg(t, repo)
		png := []byte("\x89PNG\r\n\x1a\n" + rand.Text())

		ref, err := repo.PutBlob(t.Context(), png)
		if err != nil {
			t.Fatal(err)
		}

		err = repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error { return tx.KeepImage(ctx, o.account["ownerA"], ref) })
		if err != nil {
			t.Fatal(err)
		}

		settings := fmt.Sprintf(`{"name":"Helper","avatar":%q,"model":{"provider":"xai","id":"grok-team"},"instructions":"Help the team."}`, ref)
		o.wantJSON("ownerA", call{"PUT", "/v1/bots/" + string(o.teamBot["A"]), settings}, 200, nil)
		o.wantJSON("targetA", call{"POST", "/v1/team/bots/" + string(o.teamBot["A"]) + "/chat", ""}, 201, nil)

		for name, want := range map[string]int{"memberA": 200, "targetA": 200, "outside": 404, "memberB": 404} {
			if status, _ := o.do(name, "GET", "/v1/images/"+string(ref), ""); status != want {
				t.Errorf("%s fetching the Team Bot's avatar: %d, want %d", name, status, want)
			}
		}
	})
}

// TestTeams_onSQLite: on the SQLite store, whose triggers back every
// sharing rule, unsharing a Team Bot archives the chat, sharing it again
// brings the chat back, a member who shares a skill and keeps a chat
// leaves, and the last owner's refused leave keeps its Team Bot shared.
func TestTeams_onSQLite(t *testing.T) {
	repo, err := dal.Open(filepath.Join(t.TempDir(), "dalbang.db"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = repo.Close() })

	if err := repo.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	o := newOrg(t, repo)
	teamBot, chat := "/v1/bots/"+string(o.teamBot["A"]), string(o.chat["A"])

	o.wantJSON("ownerA", call{"POST", teamBot + "/share", `{"shared":false}`}, 200, nil)
	o.wantChat("memberA", chat, port.BotArchived)
	o.wantJSON("ownerA", call{"POST", teamBot + "/share", `{"shared":true}`}, 200, nil)
	var reopened struct {
		ID string `json:"id"`
	}
	o.wantJSON("memberA", call{"POST", "/v1/team/bots/" + string(o.teamBot["A"]) + "/chat", ""}, 200, &reopened)

	if reopened.ID != chat {
		t.Errorf("the reopened chat is %s, want the archived one, %s", reopened.ID, chat)
	}

	o.wantChat("memberA", chat, port.BotActive)

	o.wantJSON("memberA", call{"DELETE", "/v1/teams/" + string(o.team["A"]) + "/members/" + string(o.account["memberA"]), ""}, 204, nil)
	o.wantChat("memberA", chat, port.BotArchived)

	if status, raw := o.do("ownerA", "DELETE", "/v1/teams/"+string(o.team["A"])+"/members/"+string(o.account["ownerA"]), ""); status != nethttp.StatusConflict {
		t.Errorf("the last owner's leave: %d %s, want 409", status, raw)
	}

	var shared struct {
		Team port.TeamID `json:"team_id"`
	}
	o.wantJSON("ownerA", call{"POST", teamBot + "/share", `{"shared":true}`}, 200, &shared)

	if shared.Team != o.team["A"] {
		t.Errorf("after the refused leave the Team Bot is shared with %q, want team A", shared.Team)
	}
}

// listedBot is a bot as GET /v1/bots lists it.
type listedBot struct {
	ID     string         `json:"id"`
	Status port.BotStatus `json:"status"`
}

// wantChat fails the test unless name's bot list shows chat with status:
// an archived chat keeps its history, so it is listed too.
func (o *org) wantChat(name, chat string, status port.BotStatus) {
	o.t.Helper()

	var bots struct {
		Bots []listedBot `json:"bots"`
	}
	o.wantJSON(name, call{"GET", "/v1/bots", ""}, 200, &bots)

	i := slices.IndexFunc(bots.Bots, func(b listedBot) bool { return b.ID == chat })

	switch {
	case i < 0:
		o.t.Errorf("%s's bots %+v lack the chat %s, want it %s", name, bots.Bots, chat, status)
	case bots.Bots[i].Status != status:
		o.t.Errorf("%s's chat is %s, want %s", name, bots.Bots[i].Status, status)
	}
}

// TestTeamBot_twoMembersShareOne: over the API, a member opens a chat with
// the owner's Team Bot, its turn proposes a memory entry, which waits as
// pending on the Team Bot for the owner, who approves it; the member's
// chat then reads it, and the member never reads the Team Bot's memory.
func TestTeamBot_twoMembersShareOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())
		teamBot := string(o.teamBot["A"])

		var again struct {
			ID port.BotID `json:"id"`
		}
		o.wantJSON("memberA", call{"POST", "/v1/team/bots/" + teamBot + "/chat", ""}, 200, &again)

		if again.ID != o.chat["A"] {
			t.Fatalf("the second open answered %s, want the chat %s", again.ID, o.chat["A"])
		}

		remember := model.Call("call-1", "remember", map[string]string{"kind": "fact", "text": "Releases ship on Fridays."})
		// The remember call is a write of an untainted turn, which Auto
		// Review, asked of the same model, allows.
		allow := model.Text(`{"verdict":"allow","reason":"Ordinary work for the task."}`)
		o.model.Script(model.Calls(remember), allow, model.Text("Proposed."))
		o.wantJSON("memberA", call{"POST", "/v1/bots/" + string(again.ID) + "/messages", `{"text":"Remember the release day"}`}, 201, nil)
		synctest.Wait()

		var memory struct {
			Entries []struct {
				ID         port.MemoryEntryID `json:"id"`
				State      port.MemoryState   `json:"state"`
				ProposedBy port.AccountID     `json:"proposed_by"`
			} `json:"entries"`
		}
		o.wantJSON("ownerA", call{"GET", "/v1/bots/" + teamBot + "/memory", ""}, 200, &memory)

		if len(memory.Entries) != 1 || memory.Entries[0].State != port.MemoryPending || memory.Entries[0].ProposedBy != o.account["memberA"] {
			t.Fatalf("the Team Bot's memory %+v, want one pending entry by memberA", memory.Entries)
		}

		if status, _ := o.do("memberA", "GET", "/v1/bots/"+teamBot+"/memory", ""); status != nethttp.StatusNotFound {
			t.Errorf("the member reading the Team Bot's memory: %d, want 404", status)
		}

		o.wantJSON("ownerA", call{"POST", "/v1/memory/" + string(memory.Entries[0].ID) + "/decision", `{"verdict":"approve"}`}, 200, nil)

		o.model.Script(model.Text("Fridays."))
		o.wantJSON("memberA", call{"POST", "/v1/bots/" + string(again.ID) + "/messages", `{"text":"When do we ship?"}`}, 201, nil)
		synctest.Wait()

		reqs := o.model.Requests()
		if last := reqs[len(reqs)-1]; !strings.Contains(last.Instructions, "Releases ship on Fridays.") || !strings.HasPrefix(last.Instructions, "Help the team.") {
			t.Errorf("the chat's turn after the approval read %q, want the Team Bot's instructions and the entry", last.Instructions)
		}

		var bots struct {
			Bots []struct {
				ID port.BotID `json:"id"`
			} `json:"bots"`
		}
		o.wantJSON("memberA", call{"GET", "/v1/team/bots", ""}, 200, &bots)

		if !slices.ContainsFunc(bots.Bots, func(b struct {
			ID port.BotID `json:"id"`
		},
		) bool {
			return b.ID == o.teamBot["A"]
		}) {
			t.Errorf("team bots %+v lack the Team Bot", bots.Bots)
		}
	})
}

// TestTeamAnswers_listRulesAsAList: a team's network rules are a list in
// every answer, empty for none, as the answer to GET /v1/team gives them:
// the answers to creating a team and to setting a policy without rules
// too, and the policy that change logs on the audit log.
func TestTeamAnswers_listRulesAsAList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())
		created := fmt.Sprintf(`{"name":"New","owner_id":%q}`, o.account["spare"])
		policy := `{"name":"Research","policy":{"network":{"mode":"allow_all"},"retention":{}}}`

		for _, c := range []struct{ caller, method, path, body string }{
			{"root", "POST", "/v1/teams", created},
			{"ownerA", "PUT", "/v1/teams/" + string(o.team["A"]) + "/policy", policy},
			{"ownerA", "GET", "/v1/team", ""},
			{"ownerA", "GET", "/v1/teams/" + string(o.team["A"]) + "/audit?limit=200", ""},
		} {
			status, raw := o.do(c.caller, c.method, c.path, c.body)
			if status >= 300 || !strings.Contains(string(raw), `"rules":[]`) || strings.Contains(string(raw), `"rules":null`) {
				t.Errorf("%s %s: %d %s, want the rules as []", c.method, c.path, status, raw)
			}
		}
	})
}

// TestMemberRole_refusesAnEmptyRole: a role change names a role; one
// without answers invalid to a caller that may change the role, and
// forbidden, as any change, to one that may not.
func TestMemberRole_refusesAnEmptyRole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())
		path := "/v1/teams/" + string(o.team["A"]) + "/members/" + string(o.account["targetA"])

		for _, c := range []struct{ caller, body, want string }{
			{"ownerA", `{}`, "invalid"},
			{"ownerA", `{"role":""}`, "invalid"},
			{"managerA", `{"role":""}`, "invalid"},
			{"memberA", `{"role":""}`, "forbidden"},
		} {
			if status, raw := o.do(c.caller, "PUT", path, c.body); codeOf(status, raw) != c.want {
				t.Errorf("%s sends %s: %d %s, want %s", c.caller, c.body, status, raw, c.want)
			}
		}
	})
}

// TestPublishSkill_outsideATeamIsNotFound: the role table answers
// not_found to an account in no team on every publish, taking a skill
// back included, as for a skill it does not have.
func TestPublishSkill_outsideATeamIsNotFound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())

		status, raw := o.do("outside", "POST", "/v1/skills/"+string(o.ownSkill["outside"])+"/publish", `{"team_id":""}`)
		if codeOf(status, raw) != "not_found" {
			t.Errorf("taking back a skill outside a team: %d %s, want not_found", status, raw)
		}
	})
}
