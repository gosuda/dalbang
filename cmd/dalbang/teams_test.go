package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	nethttp "net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/idp"
	"gosuda.org/dalbang/internal/fake/model"
	httpin "gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/out/oidc"
	"gosuda.org/dalbang/internal/out/otel"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

// The wire shapes of the Teams section of docs/api.md.
type (
	teamBody struct {
		ID     port.TeamID     `json:"id"`
		Policy port.TeamPolicy `json:"policy"`
	}
	memberBody struct {
		Account port.AccountID `json:"account_id"`
		Email   string         `json:"email"`
		Role    port.TeamRole  `json:"role"`
	}
	membersBody struct {
		Members []memberBody `json:"members"`
	}
	memoryBody struct {
		Entries []struct {
			ID         port.MemoryEntryID `json:"id"`
			State      port.MemoryState   `json:"state"`
			ProposedBy port.AccountID     `json:"proposed_by"`
		} `json:"entries"`
	}
)

// TestTeam_twoMembersShareATeamBotUnderAPolicy is Wave 9's pass, on the
// server as serve wires it with SQLite: the instance admin makes a team and
// its OpenID Connect provider; Bo signs in through the provider, over the
// real adapter and its Discovery, keys and token endpoint, and arrives as a
// member; the owner sets a policy and shares a bot; Bo's chat proposes a
// memory entry that waits for the owner; Bo's computer starts under the
// policy, and a root command there raises a card. The operator's collector
// gets the team's audit events and, with Action Recording on, the tool calls,
// each carrying the team.
func TestTeam_twoMembersShareATeamBotUnderAPolicy(t *testing.T) {
	r := startTeamRun(t)
	r.formTeam(t)

	policy := port.DefaultTeamPolicy
	policy.Network = port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"example.com"}}
	policy.RootCommands, policy.ActionRecording = true, true
	r.s.expect(t, request{method: nethttp.MethodPut, path: "/v1/teams/" + string(r.team) + "/policy", bearer: r.ada.AccessToken, body: map[string]any{
		"name": "Research", "policy": policy,
	}}, nethttp.StatusOK)

	r.shareAndOpenChat(t)
	r.proposeMemory(t)

	r.s.change(t, r.bo, "wake", computerBody{State: "ready"})
	if got := running(t, r.host, r.boID).Spec().Policy; got.Network.Mode != policy.Network.Mode || !slices.Equal(got.Network.Rules, policy.Network.Rules) || !got.RootCommands {
		t.Errorf("Bo's computer started under %+v, want the team's %+v", got, policy)
	}

	r.m.Script(model.Calls(model.Call("call-root", "shell", map[string]any{"command": "id -u", "as_root": true})), model.Text("Not run."))
	task := r.s.post(t, r.bo, r.chat, "Who am I as root?")
	if card := r.events.card(t, task); card.Call != "call-root" || card.Review != nil {
		t.Errorf("the root command's card %+v, want one for call-root that Auto Review never saw", card)
	} else {
		r.s.decide(t, r.bo, card, port.VerdictDeny)
	}

	r.events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, task) })

	r.s.exported(t)
	wantTeamRecords(t, r.collector.bodies(), r.team,
		port.KindTeamCreated, port.KindTeamSSOChanged, port.KindTeamMemberAdded, port.KindTeamPolicyChanged,
		port.KindBotSharingChanged, port.KindToolCalled, port.KindApprovalDecided)

	sinks := map[string][]byte{"log": []byte(r.s.logs.String()), "events": storedEventBytes(t, r.s), "telemetry": r.collector.bodies()}
	for name, sink := range sinks {
		for _, secret := range r.signOnSecrets {
			if bytes.Contains(sink, []byte(secret)) {
				t.Errorf("the %s holds a secret of the sign-on: %q", name, secret)
			}
		}
	}
}

// teamRun is the server of TestTeam_twoMembersShareATeamBotUnderAPolicy,
// with its provider, collector and computers, and what the run has made.
type teamRun struct {
	s         *inProcess
	m         *model.Model
	host      *computer.Host
	provider  *idp.Provider
	collector *otlpCollector

	// signOnSecrets are the provider's client secret, and the verifier,
	// provider code and grant code of Bo's sign-in.
	signOnSecrets []string
	ada, bo       sessionBody
	boID          port.AccountID
	team          port.TeamID
	teamBot, chat port.BotID
	events        *botEvents
}

func startTeamRun(t *testing.T) *teamRun {
	t.Helper()

	r := &teamRun{m: scripted(), host: computer.NewHost(testDesktop(), nil), provider: idp.New(t), collector: startCollector(t)}
	r.s = startInProcess(t, t.TempDir(), app.Computers{Host: r.host, Screens: rfb.Dialer{}}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Model = r.m
		ag.Telemetry = otel.New(r.collector.endpoint, nil, nethttp.DefaultTransport, "test")
		ag.SSO = app.SSO{OIDC: oidc.New(r.provider.Client().Transport), RedirectURI: "https://dalbang.example/v1/sso/callback", WebReturn: "https://dalbang.example/"}

		return ag, err
	})

	return r
}

// formTeam claims the instance as Ada, makes her team with its provider,
// and signs Bo in through it, which must make him a member.
func (r *teamRun) formTeam(t *testing.T) {
	t.Helper()

	_, r.ada = r.s.claim(t)
	adaID := r.s.me(t, r.ada).ID
	r.team = decodeAnswer[teamBody](t, r.s.expect(t, post("/v1/teams", map[string]string{"name": "Research", "owner_id": string(adaID)}).as(r.ada.AccessToken), nethttp.StatusCreated)).ID
	secret := rand.Text()
	r.s.expect(t, request{method: nethttp.MethodPut, path: "/v1/teams/" + string(r.team) + "/sso", bearer: r.ada.AccessToken, body: map[string]string{
		"issuer": r.provider.Issuer(), "client_id": "dalbang", "client_secret": secret, "email_domain": "example.com",
	}}, nethttp.StatusOK)

	r.bo, r.signOnSecrets = r.s.signInThroughProvider(t, r.provider, secret, "bo@example.com")
	r.signOnSecrets = append(r.signOnSecrets, secret)
	r.boID = r.s.me(t, r.bo).ID
	members := decodeAnswer[membersBody](t, r.s.expect(t, get("/v1/teams/"+string(r.team)+"/members").as(r.ada.AccessToken), nethttp.StatusOK))

	if !slices.Contains(members.Members, memberBody{Account: r.boID, Email: "bo@example.com", Role: port.TeamMember}) {
		t.Fatalf("the team's members %+v, want Bo as a member after the sign-in", members.Members)
	}
}

// shareAndOpenChat shares a bot of Ada's and opens Bo's chat with it: 201
// the first time, 200 with the same chat after.
func (r *teamRun) shareAndOpenChat(t *testing.T) {
	t.Helper()

	r.teamBot = r.s.createBot(t, r.ada)
	r.s.expect(t, post("/v1/bots/"+string(r.teamBot)+"/share", map[string]bool{"shared": true}).as(r.ada.AccessToken), nethttp.StatusOK)
	r.chat = decodeAnswer[botBody](t, r.s.expect(t, post("/v1/team/bots/"+string(r.teamBot)+"/chat", nil).as(r.bo.AccessToken), nethttp.StatusCreated)).ID

	if again := decodeAnswer[botBody](t, r.s.expect(t, post("/v1/team/bots/"+string(r.teamBot)+"/chat", nil).as(r.bo.AccessToken), nethttp.StatusOK)).ID; again != r.chat {
		t.Fatalf("the second open answered %s, want the chat %s", again, r.chat)
	}

	r.events = watchBot(t, r.s, r.chat, r.bo)
}

// proposeMemory has Bo's chat remember a fact, which must wait as pending
// on the Team Bot until Ada approves it.
func (r *teamRun) proposeMemory(t *testing.T) {
	t.Helper()

	r.m.Script(model.Calls(model.Call("call-remember", "remember", map[string]string{"kind": "fact", "text": "Releases ship on Fridays."})), allowReview, model.Text("Proposed."))
	task := r.s.post(t, r.bo, r.chat, "Remember the release day")
	// A chat's remember only proposes: Ada's approval below is the allow
	// its tainted turn needs, so the call asks Bo nothing.
	r.events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, task) })

	memory := decodeAnswer[memoryBody](t, r.s.expect(t, get("/v1/bots/"+string(r.teamBot)+"/memory").as(r.ada.AccessToken), nethttp.StatusOK))
	if len(memory.Entries) != 1 || memory.Entries[0].State != port.MemoryPending || memory.Entries[0].ProposedBy != r.boID {
		t.Fatalf("the Team Bot's memory %+v, want one entry pending by Bo", memory.Entries)
	}

	r.s.expect(t, post("/v1/memory/"+string(memory.Entries[0].ID)+"/decision", map[string]string{"verdict": "approve"}).as(r.ada.AccessToken), nethttp.StatusOK)
}

// TestConfig_sso: with a public origin, single sign-on returns to the
// origin's callback and web client, and reaches public addresses only, so a
// provider on this host is refused; behind a proxy without one, the server
// has none.
func TestConfig_sso(t *testing.T) {
	var c config

	c.Listen = listen{Mode: httpin.ModeProxy, Addr: "127.0.0.1:8080"}
	if sso := c.sso(); sso != (app.SSO{}) {
		t.Errorf("sso behind a proxy without a public origin = %+v, want none", sso)
	}

	c.Listen.PublicOrigin = "https://dalbang.example.com"
	sso := c.sso()

	if sso.RedirectURI != "https://dalbang.example.com/v1/sso/callback" || sso.WebReturn != "https://dalbang.example.com/" || sso.OIDC == nil {
		t.Fatalf("sso with a public origin = %+v, want the origin's callback and web client", sso)
	}

	provider := idp.New(t)
	a := port.OIDCAuthorization{Client: port.OIDCClient{Issuer: provider.Issuer(), ClientID: "dalbang"}, State: "s", Nonce: "n", Verifier: rand.Text() + rand.Text()}

	if _, err := sso.OIDC.AuthURL(t.Context(), a); !errors.Is(err, egress.ErrRefused) {
		t.Errorf("Discovery of a provider on this host: %v, want egress.ErrRefused", err)
	}
}

// refusingCollector is an operator's collector that refuses every batch,
// so the export cursor never moves.
type refusingCollector struct{}

func (refusingCollector) ExportTelemetry(context.Context, []port.TelemetryRecord) error {
	return errors.New("the collector refuses the batch")
}

// TestRetention_waitsForTheExportServeRuns: in serve's wiring, the daily
// messages sweep of a team that keeps 30 days deletes a bot's old events
// when the server has no collector, and keeps every one the export has yet
// to send when it has one, however old.
func TestRetention_waitsForTheExportServeRuns(t *testing.T) {
	for _, tc := range []struct {
		name      string
		collector port.TelemetryExporter
		wantKept  bool
	}{
		{"no collector", nil, false},
		{"a collector that has read nothing", refusingCollector{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := scripted()
				srv, _ := openInBubble(t, bubbleConfig(t), func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
					ag, err := config{}.agent(blobs, logger)
					ag.Model, ag.Telemetry = m, tc.collector

					return ag, err
				})

				h := &recordingAPI{t: t, handler: srv.handler}
				ada := h.claim(srv)
				adaID := decodeAnswer[accountBody](t, h.send(get("/v1/me").as(ada.AccessToken), nethttp.StatusOK)).ID
				team := decodeAnswer[teamBody](t, h.send(post("/v1/teams", map[string]string{"name": "Research", "owner_id": string(adaID)}).as(ada.AccessToken), nethttp.StatusCreated)).ID

				policy := port.DefaultTeamPolicy
				policy.Retention.MessagesDays = 30
				h.send(request{method: nethttp.MethodPut, path: "/v1/teams/" + string(team) + "/policy", bearer: ada.AccessToken, body: map[string]any{"name": "Research", "policy": policy}}, nethttp.StatusOK)

				bot := decodeAnswer[botBody](t, h.send(post("/v1/bots", botSettingsBody{Name: "Dal", Model: scriptedModel, Instructions: "Help Ada."}).as(ada.AccessToken), nethttp.StatusCreated)).ID
				m.Script(model.Text("Noted."))
				h.send(post("/v1/bots/"+string(bot)+"/messages", map[string]string{"text": "Note this"}).as(ada.AccessToken), nethttp.StatusCreated)
				synctest.Wait()

				time.Sleep(32 * 24 * time.Hour)
				synctest.Wait()

				kept := slices.ContainsFunc(storedPayloads[port.MessagePosted](t, srv, port.KindMessagePosted), func(p port.MessagePosted) bool { return p.Text == "Note this" })
				if kept != tc.wantKept {
					t.Errorf("32 days on, the bot's message.posted event kept: %v, want %v", kept, tc.wantKept)
				}
			})
		})
	}
}

// card waits for the card task raises and returns it. It fails the test
// when the task ends first.
func (b *botEvents) card(t *testing.T, task port.TaskID) port.ApprovalCard {
	t.Helper()

	seen := b.until(t, func(e eventFrame) bool { return e.Kind == port.KindApprovalRequested || isTaskEnd(t, e, task) })
	if seen[len(seen)-1].Kind != port.KindApprovalRequested {
		t.Fatalf("task %s ended without a card", task)
	}

	return decodePayload[port.ApprovalCard](t, seen[len(seen)-1])
}

// decide sends verdict on card as session.
func (s *inProcess) decide(t *testing.T, session sessionBody, card port.ApprovalCard, verdict port.Verdict) {
	t.Helper()

	s.expect(t, post("/v1/approvals/"+string(card.ID)+"/decision", decisionBody{Verdict: verdict}).as(session.AccessToken), nethttp.StatusNoContent)
}

// signInThroughProvider signs email in as a browser does: a start with a
// fresh verifier's challenge, the person's sign-in at the provider, the
// provider's return to the callback, and the exchange of the grant. It
// returns the session, and the verifier, provider code and grant code.
func (s *inProcess) signInThroughProvider(t *testing.T, provider *idp.Provider, secret, email string) (sessionBody, []string) {
	t.Helper()

	verifier := rand.Text() + rand.Text()
	challenge := sha256.Sum256([]byte(verifier))
	start := map[string]string{"email": email, "client_challenge": base64.RawURLEncoding.EncodeToString(challenge[:]), "return_to": "web"}
	authURL := decodeAnswer[struct {
		URL string `json:"url"`
	}](t, s.expect(t, post("/v1/sso/start", start), nethttp.StatusOK)).URL

	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	code := provider.Authorize(t, authURL, secret, map[string]any{
		"iss": provider.Issuer(), "sub": "subject-" + email, "aud": "dalbang", "exp": now.Add(time.Hour).Unix(), "iat": now.Unix(),
		"nonce": u.Query().Get("nonce"), "email": email, "email_verified": true,
	})

	back := url.Values{"state": {u.Query().Get("state")}, "code": {code}}
	req, err := nethttp.NewRequestWithContext(t.Context(), nethttp.MethodGet, s.base+"/v1/sso/callback?"+back.Encode(), nethttp.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	browser := &nethttp.Client{CheckRedirect: func(*nethttp.Request, []*nethttp.Request) error { return nethttp.ErrUseLastResponse }}

	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	fragment, ok := strings.CutPrefix(resp.Header.Get("Location"), "https://dalbang.example/#")
	fields, err := url.ParseQuery(fragment)
	grant := fields.Get("sso_code")
	if resp.StatusCode != nethttp.StatusSeeOther || !ok || err != nil || grant == "" {
		t.Fatalf("the callback answered %d to %q, want 303 to the web client with a grant", resp.StatusCode, resp.Header.Get("Location"))
	}

	session := decodeAnswer[sessionBody](t, s.expect(t, post("/v1/sso/exchange", map[string]string{"code": grant, "verifier": verifier}), nethttp.StatusCreated))

	return session, []string{verifier, code, grant}
}

// wantTeamRecords decodes the OTLP bodies the collector got, which as
// concatenated protobuf messages read as one LogsData, with the
// OpenTelemetry project's generated types, and fails unless each kind came
// in a record that names team.
func wantTeamRecords(t *testing.T, bodies []byte, team port.TeamID, kinds ...port.EventKind) {
	t.Helper()

	var data logsv1.LogsData
	if err := proto.Unmarshal(bodies, &data); err != nil {
		t.Fatalf("the collector's bodies are not OTLP logs: %v", err)
	}

	got := map[port.EventKind]bool{}

	for _, rec := range otlpRecords(&data) {
		if slices.ContainsFunc(rec.GetAttributes(), func(a *commonv1.KeyValue) bool {
			return a.GetKey() == "dalbang.team.id" && a.GetValue().GetStringValue() == string(team)
		}) {
			got[port.EventKind(rec.GetEventName())] = true
		}
	}

	for _, k := range kinds {
		if !got[k] {
			t.Errorf("the collector got no %s record of team %s; it got %v", k, team, got)
		}
	}
}

// otlpRecords are data's records, in order.
func otlpRecords(data *logsv1.LogsData) []*logsv1.LogRecord {
	var out []*logsv1.LogRecord

	for _, rl := range data.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			out = append(out, sl.GetLogRecords()...)
		}
	}

	return out
}
