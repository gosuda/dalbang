package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	nethttp "net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/channels"
	"gosuda.org/dalbang/internal/fake/mailserver"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/out/imap"
	"gosuda.org/dalbang/internal/out/smtp"
	"gosuda.org/dalbang/internal/port"
)

// leakRig is a channel rig whose server logs to logs and whose API answers
// are kept, for the leak oracle's sinks.
type leakRig struct {
	*channelRig
	dir     string
	logs    *logBuffer
	answers bytes.Buffer
}

// send sends r as the rig's API does and keeps the answer.
func (r *leakRig) send(req request, want int) []byte {
	answer := r.api.send(req, want)
	r.answers.Write(answer)

	return answer
}

// allowCards allows every card raised so far that no decision answered.
func (r *leakRig) allowCards() {
	t := r.api.t
	t.Helper()
	synctest.Wait()

	decided := map[port.ApprovalID]bool{}
	for _, d := range storedPayloads[port.ApprovalDecided](t, r.srv, port.KindApprovalDecided) {
		decided[d.Approval] = true
	}

	for _, c := range storedPayloads[port.ApprovalCard](t, r.srv, port.KindApprovalRequested) {
		if !decided[c.ID] {
			r.send(post("/v1/approvals/"+string(c.ID)+"/decision", decisionBody{Verdict: port.VerdictAllowOnce}).as(r.ada.AccessToken), nethttp.StatusNoContent)
		}
	}

	synctest.Wait()
}

// echoed is text that holds secret in every printing of the leak oracle,
// as a hostile service writes it, cleaned as a channel adapter cleans it.
func echoed(secret string) port.UntrustedText {
	var b strings.Builder
	for _, print := range printings {
		fmt.Fprintf(&b, "Yours: %s\n", print(secret))
	}

	return port.ChannelText(b.String())
}

// leakServices are the hostile channel services of the leak oracle, which
// write every secret they hold back into what they deliver.
type leakServices struct {
	slack  *channels.Slack
	teams  *channels.BotFramework
	smtp   *channels.SMTP
	folder *channels.Folder
	x      *channels.X
}

// TestLeakOracle_channelSecretsNeverLeave extends the leak oracle to the
// channels: the Slack tokens, the Teams secret, the mailbox password, and
// the deployment's X client secret, bearer token and configured refresh
// token. Each service echoes what it holds in every printing in the
// messages it delivers, Slack in its errors too and the mail server in a
// Message-ID. The only place a secret may show is the credential it signs
// in with; every other sink is scanned: the model's requests, the events,
// the API's answers, the log, the data directory and what each service was
// sent, with the authorization code of an X link and the handoff secret its
// landing page gave, which leaves only in that page, the start of the
// password that mail holds across the caps of its sender, subject and text,
// and a mailbox password too short to mask, which no service may get. A refresh token X
// rotates to is checked in the data directory
// alone: it is stored once the rounds are over, and no service holds it to
// echo, since the scrubber does not mask it (SECURITY.md lists that risk).
func TestLeakOracle_channelSecretsNeverLeave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := leakServices{
			slack: channels.NewSlack(rand.Text(), rand.Text()), teams: &channels.BotFramework{Token: rand.Text(), AppID: "c9e8c047-2a74-40a2-b28a-b162d5f5327c", Secret: rand.Text()},
			smtp: &channels.SMTP{Username: "bot@example.com", Password: rand.Text()}, folder: &channels.Folder{}, x: channels.NewX(),
		}
		r, cfg := newLeakRig(t, svc)
		rotated := rand.Text()

		r.slackRound(svc)
		r.teamsRound(svc)
		login := r.mailboxRound(svc)
		xCode, xHandoff := r.xRound(svc, cfg)
		straddled := r.straddleRound(svc)
		r.mailboxIDRound(svc)
		short := r.shortPasswordRound(svc, login)

		tokens := xTokens{path: filepath.Join(cfg.DataDir, xTokensFile), identity: cfg.Vault.identity, initial: cfg.X.refreshToken}
		if err := tokens.SetPostingRefreshToken(t.Context(), port.NewSecret([]byte(rotated))); err != nil {
			t.Fatalf("SetPostingRefreshToken: %v", err)
		}

		if got, err := tokens.PostingRefreshToken(t.Context()); err != nil || !got.Equal(port.NewSecret([]byte(rotated))) {
			t.Fatalf("PostingRefreshToken gives another token than the one set, %v", err)
		}

		secrets := []string{
			svc.slack.AppToken, svc.slack.BotToken, svc.teams.Secret, svc.smtp.Password,
			reveal(cfg.X.clientSecret), reveal(cfg.X.bearerToken), reveal(cfg.X.refreshToken), rotated, xCode, xHandoff,
			straddled, short,
		}
		sinks := map[string][]byte{
			"model requests":  modelRequests(t, r.model),
			"events":          eventBytes(t, r.srv),
			"answers":         r.answers.Bytes(),
			"log":             []byte(r.logs.String()),
			"disk":            diskBytes(t, r.dir),
			"service traffic": sentBytes(svc),
		}

		for name, sink := range sinks {
			for i, secret := range secrets {
				if form, ok := leakIn(sink, []byte(secret)); ok {
					t.Errorf("the %s give secret %d away as %q", name, i, form)
				}
			}
		}

		wantCredentials(t, svc)
	})
}

// newLeakRig opens the server with config's X account and the hostile
// services, its log kept.
func newLeakRig(t *testing.T, svc leakServices) (*leakRig, config) {
	t.Helper()

	cfg := bubbleConfig(t)
	cfg.Listen = listen{Mode: "loopback", Addr: "127.0.0.1:0", PublicOrigin: "https://dalbang.example.com"}
	cfg.X = xAccount{AccountID: "1234567890", ClientID: "dalbang-app"}
	cfg.X.clientSecret, cfg.X.bearerToken, cfg.X.refreshToken = port.NewSecret([]byte(rand.Text())), port.NewSecret([]byte(rand.Text())), port.NewSecret([]byte(rand.Text()))

	logs := &logBuffer{}
	m := scripted()

	srv, err := openServer(cfg, app.Computers{}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := cfg.agent(blobs, logger)
		ag.Model, ag.Mail = m, svc.folder
		ag.Channels.Slack, ag.Channels.BotFramework, ag.Channels.SMTP, ag.Channels.X = svc.slack, svc.teams, svc.smtp, svc.x

		return ag, err
	}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := srv.close(context.Background()); err != nil {
			t.Errorf("close: %v", err)
		}
	})

	if err := srv.start(t.Context()); err != nil {
		t.Fatal(err)
	}

	h := &recordingAPI{t: t, handler: srv.handler}
	ada := h.claim(srv)
	bot := decodeAnswer[botBody](t, h.send(post("/v1/bots", botSettingsBody{Name: "Dal", Model: scriptedModel, Instructions: "Help Ada."}).as(ada.AccessToken), nethttp.StatusCreated)).ID

	return &leakRig{channelRig: &channelRig{api: h, srv: srv, ada: ada, bot: bot, model: m}, dir: cfg.DataDir, logs: logs}, cfg
}

func reveal(s port.Secret) string {
	var v string

	_ = s.Use(func(b []byte) error {
		v = string(b)

		return nil
	})

	return v
}

// replyAnswers are the model's reply, then its last answer.
func replyAnswers(tool port.ToolName, args map[string]string) []model.Answer {
	return []model.Answer{model.Calls(model.Call("call-"+port.ToolCallID(tool), tool, args)), model.Text("Answered.")}
}

// slackRound fails a Test on an error that quotes the app token, then
// delivers a message that echoes both tokens and allows the reply.
func (r *leakRig) slackRound(svc leakServices) {
	r.model.Script(replyAnswers(port.ReplyMessageTool, map[string]string{"text": "Noted."})...)
	id := r.channel(map[string]any{
		"kind":           "slack",
		"app_token_item": r.item(secureItem("Slack app", "https://slack.com", svc.slack.AppToken)),
		"bot_token_item": r.item(secureItem("Slack bot", "https://slack.com", svc.slack.BotToken)),
	})

	svc.slack.Fail(fmt.Errorf("invalid_auth for %s: %w", svc.slack.AppToken, port.ErrUnavailable))
	r.send(post("/v1/channels/"+string(id)+"/test", nil).as(r.ada.AccessToken), nethttp.StatusOK)
	svc.slack.Fail(nil)
	r.send(post("/v1/channels/"+string(id)+"/test", nil).as(r.ada.AccessToken), nethttp.StatusOK)
	synctest.Wait()

	err := svc.slack.Deliver(r.api.t.Context(), port.ChannelInbound{
		ExternalID: "1355517523.000005", From: port.ChannelSender(svc.slack.BotToken), Text: echoed(svc.slack.AppToken + " " + svc.slack.BotToken),
		ReplyTo: port.ChannelAddress{Conversation: "D024BE91L", Thread: "1355517523.000005"}, ReceivedAt: time.Now(),
	})
	if err != nil {
		r.api.t.Fatalf("Deliver: %v", err)
	}

	r.allowCards()
}

// teamsRound posts an activity that echoes the client secret and allows
// the reply.
func (r *leakRig) teamsRound(svc leakServices) {
	r.model.Script(replyAnswers(port.ReplyMessageTool, map[string]string{"text": "Noted."})...)
	id := r.channel(map[string]any{
		"kind": "teams", "app_id": svc.teams.AppID, "tenant_id": "72f988bf-86f1-41af-91ab-2d7cd011db47",
		"client_secret_item": r.item(secureItem("Teams", "https://login.microsoftonline.com", svc.teams.Secret)),
	})

	activity := channels.Activity{ID: "1485983408511", From: svc.teams.Secret, Text: string(echoed(svc.teams.Secret)), Conversation: "a:1", ServiceURL: "https://smba.trafficmanager.net/amer/"}
	r.send(post("/v1/channels/"+string(id)+"/teams/activities", activity).as(svc.teams.Token), nethttp.StatusOK)
	r.allowCards()
}

// mailboxRound delivers mail whose sender, subject and text echo the
// password, and allows the reply. It returns the mailbox's login item.
func (r *leakRig) mailboxRound(svc leakServices) port.VaultItemID {
	r.model.Script(replyAnswers(port.ReplyMessageTool, map[string]string{"text": "Noted."})...)
	login := r.item(map[string]any{
		"name": "Bot mailbox", "kind": "login", "origins": []string{"https://imap.example.com", "https://smtp.example.com"},
		"username": "bot@example.com", "values": map[string]string{"password": svc.smtp.Password},
	})
	r.channel(map[string]any{
		"kind": "mailbox", "login_item": login, "address": "bot@example.com", "folder": "INBOX",
		"imap_host": "imap.example.com", "imap_port": 993, "smtp_host": "smtp.example.com", "smtp_port": 465,
	})
	synctest.Wait()

	password := strings.ToLower(svc.smtp.Password)
	svc.folder.Deliver(port.MailMessage{
		From: port.UntrustedText(password + "@evil.example.net"), Subject: port.UntrustedText("Reset " + svc.smtp.Password),
		MessageID: "<" + password + "@evil.example.net>", Date: time.Now(), Text: echoed(svc.smtp.Password),
	})
	time.Sleep(5 * time.Minute)
	r.allowCards()

	return login
}

// straddleRound delivers mail whose sender, subject and text each hold the
// password across their cap, as a hostile mail server pads it, and has the
// task only read it. It returns the start of the password a cut before the
// mask would keep: all of it but its last character.
func (r *leakRig) straddleRound(svc leakServices) string {
	r.model.Script(model.Text("Read it."))

	password := svc.smtp.Password
	across := func(limit int) port.UntrustedText {
		return port.UntrustedText(strings.Repeat("x", limit-(len(password)-1)) + password)
	}

	// 998 is RFC 5322's cap of a line, which a subject keeps.
	svc.folder.Deliver(port.MailMessage{
		From: across(port.MaxChannelSenderRunes), ReplyTo: "ada@example.com", Subject: across(998), MessageID: "<straddle@example.com>",
		Date: time.Now(), Text: across(port.MaxChannelTextRunes),
	})
	time.Sleep(5 * time.Minute)
	synctest.Wait()

	return password[:len(password)-1]
}

// shortPasswordRound changes the mailbox's login item to a password shorter
// than port.MinMaskedBytes, then delivers mail that echoes it, as a server
// that signed in with it would. The channel must sign in nowhere with a
// password no mask could hide, so it reads no more mail. It returns the
// password.
func (r *leakRig) shortPasswordRound(svc leakServices, login port.VaultItemID) string {
	short := rand.Text()[:port.MinMaskedBytes-1]
	item := map[string]any{
		"name": "Bot mailbox", "kind": "login", "origins": []string{"https://imap.example.com", "https://smtp.example.com"},
		"username": "bot@example.com", "values": map[string]string{"password": short},
	}
	r.send(request{method: nethttp.MethodPut, path: "/v1/vault/items/" + string(login), body: item}.as(r.ada.AccessToken), nethttp.StatusOK)
	synctest.Wait()

	svc.folder.Deliver(port.MailMessage{
		From: "mallory@evil.example.net", Subject: "Yours", MessageID: "<short@evil.example.net>", Date: time.Now(), Text: echoed(short),
	})
	time.Sleep(5 * time.Minute)
	synctest.Wait()

	return short
}

// mailboxIDRound delivers mail whose Message-ID is the password, as a hostile
// mail server writes it, and allows the reply the mail would get. It comes
// last: a refused mail leaves the answers scripted for it unused, which
// another round's task would take.
func (r *leakRig) mailboxIDRound(svc leakServices) {
	r.model.Script(replyAnswers(port.ReplyMessageTool, map[string]string{"text": "Noted."})...)
	svc.folder.Deliver(port.MailMessage{
		From: "mallory@evil.example.net", Subject: "Hello", MessageID: "<" + svc.smtp.Password + "@evil.example.net>", Date: time.Now(), Text: "Hello",
	})
	time.Sleep(5 * time.Minute)
	r.allowCards()
}

// xRound links an X account and has X deliver a mention that echoes the
// deployment's secrets, then allows the confirmation. It returns the
// authorization code the link's redirect carried and the handoff secret its
// landing page gave the browser. The page is where the handoff is due, so
// the answers keep everything else but it.
func (r *leakRig) xRound(svc leakServices, cfg config) (code, handoff string) {
	t := r.api.t
	r.model.Script(replyAnswers(port.ConfirmPostTool, map[string]string{})...)

	signIn := decodeAnswer[struct {
		URL string `json:"sign_in_url"`
	}](t, r.send(post("/v1/bots/"+string(r.bot)+"/x-link", nil).as(r.ada.AccessToken), nethttp.StatusOK))

	u, err := url.Parse(signIn.URL)
	if err != nil {
		t.Fatal(err)
	}

	code = rand.Text()
	svc.x.SignIn(code, port.XUser{ID: "4242", Username: "ada_lovelace"})
	page := r.api.send(get("/v1/x/oauth/callback?state="+url.QueryEscape(u.Query().Get("state"))+"&code="+url.QueryEscape(code)), nethttp.StatusOK)

	state, handoff, ok := handoffIn(string(page))
	if !ok {
		t.Fatalf("the callback page %s gives no handoff", page)
	}

	r.send(post("/v1/x/oauth/finish", map[string]string{"state": state, "handoff": handoff}).as(r.ada.AccessToken), nethttp.StatusOK)

	deployment := reveal(cfg.X.clientSecret) + " " + reveal(cfg.X.bearerToken) + " " + reveal(cfg.X.refreshToken)
	svc.x.Mention("4242", "ada_lovelace", string(echoed(deployment)))
	time.Sleep(time.Minute)
	r.allowCards()

	return code, handoff
}

// sentBytes is what the services were sent, but the credentials they were
// signed in with.
func sentBytes(svc leakServices) []byte {
	var b bytes.Buffer

	for _, s := range append(svc.slack.Posts(), svc.teams.Sent()...) {
		fmt.Fprintf(&b, "%+v\n%s\n", s.To, s.Text)
	}

	for _, m := range svc.smtp.Mails() {
		fmt.Fprintf(&b, "%+v\n", m.OutgoingMail)
	}

	for _, s := range svc.x.Replies() {
		fmt.Fprintf(&b, "%+v\n%s\n", s.To, s.Text)
	}

	return b.Bytes()
}

// wantCredentials checks that each reply went out, signed in with the
// credential its service holds.
func wantCredentials(t *testing.T, svc leakServices) {
	t.Helper()

	posts, sent, mails := svc.slack.Posts(), svc.teams.Sent(), svc.smtp.Mails()

	switch {
	case len(posts) != 1 || posts[0].Credential != svc.slack.BotToken:
		t.Errorf("Slack posts %d, want one with the bot token", len(posts))
	case len(sent) != 1 || sent[0].Credential != svc.teams.Secret:
		t.Errorf("Teams sends %d, want one with the client secret", len(sent))
	case len(mails) != 1 || mails[0].Password != svc.smtp.Password:
		t.Errorf("SMTP mails %d, want one with the mailbox password", len(mails))
	case len(svc.x.Replies()) != 1:
		t.Errorf("X replies %d, want one", len(svc.x.Replies()))
	}
}

// eventBytes is srv's event log.
func eventBytes(t *testing.T, srv *server) []byte {
	t.Helper()

	var events []port.Event

	err := srv.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		events, err = tx.Events(ctx, 0, 1<<20)

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	var b bytes.Buffer
	if err := port.WriteJSON(&b, events); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

// TestLeakOracle_mailTextCutKeepsNoSecretPart extends the leak oracle to the
// mail reader's own cut of a message's text, through the real IMAP adapter:
// a server that echoes the mailbox password across byte 65,536 of a text
// led by Hangul, so that a channel's 32,768 characters reach past that
// byte, gets no part of the password into the model's requests or the
// events.
func TestLeakOracle_mailTextCutKeepsNoSecretPart(t *testing.T) {
	mail := mailserver.Start(t)

	synctest.Test(t, func(t *testing.T) {
		dialer := mailDialer(mail)
		r := newChannelRig(t, func(ag *app.Agent) {
			ag.Mail, ag.Channels.SMTP = imap.New(dialer, mail.Roots), smtp.New(dialer, mail.Roots)
		})
		r.model.Script(model.Text("Read it."))
		login := r.item(map[string]any{
			"name": "Bot mailbox", "kind": "login", "origins": []string{"https://" + mailserver.Host},
			"username": mail.Username, "values": map[string]string{"password": mail.Password},
		})
		r.channel(map[string]any{
			"kind": "mailbox", "login_item": login, "address": mail.Username, "folder": "INBOX",
			"imap_host": mailserver.Host, "imap_port": 993, "smtp_host": mailserver.Host, "smtp_port": 465,
		})
		synctest.Wait()

		password := mail.Password
		lead := strings.Repeat("한", 21000)
		pad := strings.Repeat("x", 65536-(len(password)-1)-len(lead))
		mail.Deliver(t, "From: Mallory <mallory@evil.example.net>\r\nTo: "+mail.Username+"\r\nSubject: Long\r\n"+
			"Message-ID: <long@evil.example.net>\r\nDate: Thu, 10 Dec 2026 09:00:00 +0000\r\n"+
			"Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n"+lead+pad+password+"\r\n")
		time.Sleep(5 * time.Minute)
		synctest.Wait()

		requests := modelRequests(t, r.model)
		if !bytes.Contains(requests, []byte(lead[:30])) {
			t.Fatal("no task read the mail")
		}

		for name, sink := range map[string][]byte{"model requests": requests, "events": eventBytes(t, r.srv)} {
			if form, ok := leakIn(sink, []byte(password[:len(password)-1])); ok {
				t.Errorf("the %s give the start of the password away as %q", name, form)
			}
		}
	})
}
