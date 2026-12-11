package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/quotedprintable"
	"net"
	nethttp "net/http"
	netmail "net/mail"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	fakebf "gosuda.org/dalbang/internal/fake/botframework"
	"gosuda.org/dalbang/internal/fake/mailserver"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/fake/pipenet"
	"gosuda.org/dalbang/internal/fake/slackapi"
	"gosuda.org/dalbang/internal/fake/xapi"
	"gosuda.org/dalbang/internal/out/botframework"
	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/out/imap"
	"gosuda.org/dalbang/internal/out/slack"
	"gosuda.org/dalbang/internal/out/smtp"
	"gosuda.org/dalbang/internal/port"
)

// channelRig is serve's wiring in a synctest bubble, claimed, with one bot
// on a scripted model, whose channel adapters set chose.
type channelRig struct {
	api   *recordingAPI
	srv   *server
	ada   sessionBody
	bot   port.BotID
	model *model.Model
}

func newChannelRig(t *testing.T, set func(*app.Agent)) *channelRig {
	t.Helper()

	m := scripted()
	srv, _ := openInBubble(t, bubbleConfig(t), func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Model = m
		set(&ag)

		return ag, err
	})

	h := &recordingAPI{t: t, handler: srv.handler}
	ada := h.claim(srv)
	bot := decodeAnswer[botBody](t, h.send(post("/v1/bots", botSettingsBody{Name: "Dal", Model: scriptedModel, Instructions: "Help Ada."}).as(ada.AccessToken), nethttp.StatusCreated)).ID

	return &channelRig{api: h, srv: srv, ada: ada, bot: bot, model: m}
}

// item stores a vault item of ada's and returns its ID.
func (r *channelRig) item(body map[string]any) port.VaultItemID {
	r.api.t.Helper()

	return decodeAnswer[port.VaultItem](r.api.t, r.api.send(post("/v1/vault/items", body).as(r.ada.AccessToken), nethttp.StatusCreated)).ID
}

func secureItem(name, origin, value string) map[string]any {
	return map[string]any{"name": name, "kind": "secure_value", "origins": []string{origin}, "values": map[string]string{"value": value}}
}

// channelAnswer is the part of a channel answer the tests read.
type channelAnswer struct {
	ID    port.ChannelID    `json:"id"`
	State port.ChannelState `json:"state"`
}

// channel adds a channel of spec to the rig's bot and wants it ready.
func (r *channelRig) channel(spec map[string]any) port.ChannelID {
	r.api.t.Helper()

	body := map[string]any{"spec": spec, "enabled": true}
	c := decodeAnswer[channelAnswer](r.api.t, r.api.send(post("/v1/bots/"+string(r.bot)+"/channels", body).as(r.ada.AccessToken), nethttp.StatusCreated))

	if c.State != port.ChannelReady {
		r.api.t.Fatalf("the %s channel is %s, want ready", spec["kind"], c.State)
	}

	return c.ID
}

// answerOnce checks that one task started from a channel of kind and
// raised one reply card, allows the card, and checks the task finished.
func (r *channelRig) answerOnce(kind port.ChannelKind) {
	t := r.api.t
	t.Helper()
	synctest.Wait()

	started := storedPayloads[port.ChannelTaskStarted](t, r.srv, port.KindChannelTaskStarted)
	cards := storedPayloads[port.ApprovalCard](t, r.srv, port.KindApprovalRequested)

	if len(started) != 1 || started[0].Kind != kind || len(cards) != 1 || cards[0].Task != started[0].Task {
		t.Fatalf("tasks started %+v and cards %+v, want one %s task with one card", started, cards, kind)
	}

	r.api.send(post("/v1/approvals/"+string(cards[0].ID)+"/decision", decisionBody{Verdict: port.VerdictAllowOnce}).as(r.ada.AccessToken), nethttp.StatusNoContent)
	synctest.Wait()

	var end port.TaskState

	for _, c := range storedPayloads[port.TaskStateChanged](t, r.srv, port.KindTaskStateChanged) {
		if c.Task == started[0].Task {
			end = c.To
		}
	}

	if end != port.TaskDone {
		t.Errorf("the %s task ended %s, want done", kind, end)
	}
}

const channelReply = "The report is on its way."

// replyCall is the model's draft of the reply, then its last answer.
var replyCall = []model.Answer{model.Calls(model.Call("call-1", "reply_message", map[string]string{"text": channelReply})), model.Text("Answered.")}

// TestChannels_slackEndToEnd: a Slack direct message, delivered over Socket
// Mode by the in-process Slack, starts one task, and its reply reaches
// Slack in the message's thread once allowed.
func TestChannels_slackEndToEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		appToken, botToken := "xapp-1-"+rand.Text(), "xoxb-"+rand.Text()
		service := slackapi.New(appToken, botToken)
		network := pipenet.Serve(service)
		defer network.Close()

		r := newChannelRig(t, func(ag *app.Agent) { ag.Channels.Slack = slack.New(network.Transport()) })
		r.model.Script(replyCall...)
		r.channel(map[string]any{
			"kind":           "slack",
			"app_token_item": r.item(secureItem("Slack app", "https://slack.com", appToken)),
			"bot_token_item": r.item(secureItem("Slack bot", "https://slack.com", botToken)),
		})
		synctest.Wait()

		service.Queue("envelope-1", "events_api", json.RawMessage(`{
			"token": "verification", "team_id": "T123ABC456", "api_app_id": "A0PNCHHK2", "type": "event_callback",
			"event": {"type": "message", "channel": "D024BE91L", "user": "U2147483697", "text": "Where is the report?",
				"ts": "1355517523.000005", "event_ts": "1355517523.000005", "channel_type": "im"},
			"event_id": "Ev0PV52K21", "event_time": 1355517523}`))
		r.answerOnce(port.ChannelSlack)

		if posts := service.Posts(); len(posts) != 1 || posts[0].Text != channelReply || posts[0].Channel != "D024BE91L" {
			t.Errorf("Slack got posts %+v, want the reply in D024BE91L", posts)
		}
	})
}

// TestChannels_teamsEndToEnd: an activity Bot Framework signs and posts to
// the channel's endpoint starts one task, and its reply reaches the
// Connector service the activity came from once allowed.
func TestChannels_teamsEndToEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			appID  = "c9e8c047-2a74-40a2-b28a-b162d5f5327c"
			tenant = "72f988bf-86f1-41af-91ab-2d7cd011db47"
		)

		secret := rand.Text()

		service, err := fakebf.New(appID, tenant, secret)
		if err != nil {
			t.Fatal(err)
		}

		network := pipenet.Serve(service)
		defer network.Close()

		r := newChannelRig(t, func(ag *app.Agent) { ag.Channels.BotFramework = botframework.New(network.Transport()) })
		r.model.Script(replyCall...)
		id := r.channel(map[string]any{
			"kind": "teams", "app_id": appID, "tenant_id": tenant,
			"client_secret_item": r.item(secureItem("Teams", "https://login.microsoftonline.com", secret)),
		})

		activity := map[string]any{
			"type": "message", "id": "1485983408511", "serviceUrl": fakebf.ServiceURL, "channelId": "msteams",
			"from":         map[string]string{"id": "29:1XJKJMvc5GBtc2JwZq0oj8tHZmzrQgFmB39ATiQWA85gQtHieVkKilBZ9XHoq9j7Zaqt7CZ", "name": "Megan Bowen"},
			"conversation": map[string]string{"conversationType": "personal", "id": "a:17I0kl9EkpE1O9PH5TWrzrLNwnWWcfrU7QZjKR0WSfOpzbfcAg2IaydGElSo10tVr4C7Fc6"},
			"recipient":    map[string]string{"id": "28:" + appID, "name": "Dal"},
			"text":         "Where is the report?", "textFormat": "plain",
		}

		r.api.send(post("/v1/channels/"+string(id)+"/teams/activities", activity).as(service.Token(fakebf.ServiceURL)), nethttp.StatusOK)
		r.answerOnce(port.ChannelTeams)

		if replies := service.Replies(); len(replies) != 1 || replies[0].Text != channelReply || replies[0].ReplyToID != "1485983408511" {
			t.Errorf("the Connector got %+v, want the reply to activity 1485983408511", replies)
		}
	})
}

// TestChannels_mailboxEndToEnd: mail that reaches the mailbox after its
// first read starts one task, and its reply goes, once allowed, to the
// address its Reply-To names rather than its sender's. The IMAP and SMTP adapters reach the in-process mail server, as
// serve wires them: through the public-address-only dialer, which a test
// resolver points at the server, with the server's certificate verified.
func TestChannels_mailboxEndToEnd(t *testing.T) {
	// The server listens on sockets, which a synctest bubble does not count
	// as durable waits, so it is started outside the bubble.
	mail := mailserver.Start(t)

	synctest.Test(t, func(t *testing.T) {
		dialer := mailDialer(mail)
		r := newChannelRig(t, func(ag *app.Agent) {
			ag.Mail, ag.Channels.SMTP = imap.New(dialer, mail.Roots), smtp.New(dialer, mail.Roots)
		})
		r.model.Script(replyCall...)
		login := r.item(map[string]any{
			"name": "Bot mailbox", "kind": "login", "origins": []string{"https://" + mailserver.Host},
			"username": mail.Username, "values": map[string]string{"password": mail.Password},
		})
		r.channel(map[string]any{
			"kind": "mailbox", "login_item": login, "address": mail.Username, "folder": "INBOX",
			"imap_host": mailserver.Host, "imap_port": 993, "smtp_host": mailserver.Host, "smtp_port": 465,
		})
		synctest.Wait()

		mail.Deliver(t, "From: Carol <carol@example.com>\r\nReply-To: Tickets <Ticket-42@Example.com>\r\nTo: "+mail.Username+"\r\nSubject: Report\r\n"+
			"Message-ID: <r1@example.com>\r\nDate: Thu, 10 Dec 2026 09:00:00 +0000\r\n"+
			"Content-Type: text/plain; charset=utf-8\r\n\r\nWhere is it?\r\n")
		time.Sleep(5 * time.Minute)
		r.answerOnce(port.ChannelMailbox)

		sent := mail.Sent()
		// The reply goes to the Reply-To as written: its host may tell the
		// case of its local part apart (RFC 5321 2.4).
		if len(sent) != 1 || !slices.Equal(sent[0].To, []string{"Ticket-42@Example.com"}) {
			t.Fatalf("SMTP accepted %+v, want one reply to Ticket-42@Example.com, the Reply-To", sent)
		}

		msg, err := netmail.ReadMessage(strings.NewReader(sent[0].Data))
		if err != nil {
			t.Fatalf("the reply is no message: %v", err)
		}

		text, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
		if err != nil || strings.TrimSpace(string(text)) != channelReply || msg.Header.Get("In-Reply-To") != "<r1@example.com>" {
			t.Errorf("the reply says %q in reply to %q (%v), want %q to <r1@example.com>", text, msg.Header.Get("In-Reply-To"), err, channelReply)
		}
	})
}

// mailDialer is the public-address-only dialer, whose resolver answers a
// public address for the mail server's host and whose network connects the
// IMAP and SMTP ports to the server's listeners.
func mailDialer(mail *mailserver.Server) egress.Dialer {
	return egress.New(
		func(_ context.Context, host string) ([]netip.Addr, error) {
			if host != mailserver.Host {
				return nil, errors.New("unknown host")
			}

			return []netip.Addr{netip.MustParseAddr("203.0.113.25")}, nil
		},
		func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			to := map[uint16]string{993: mail.IMAPAddr(), 465: mail.SMTPAddr()}[addr.Port()]

			var d net.Dialer

			return d.DialContext(ctx, "tcp", to)
		},
	)
}

// TestChannels_xEndToEnd: a person links their X account through the
// callback; their post that mentions the deployment's account starts one
// task, and the confirmation alone is replied once allowed. The X adapter
// talks to the in-process X API over its wire format, trading the
// deployment account's refresh token, which the sealed token file keeps.
func TestChannels_xEndToEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := xapi.New()
		network := pipenet.Serve(api)
		defer network.Close()

		var cfg config

		r := newChannelRig(t, func(ag *app.Agent) { cfg = connectX(t, ag, api, network) })
		r.model.Script(model.Calls(model.Call("call-1", "confirm_post", map[string]string{})), model.Text("Answered."))

		ada := r.linkX(api)

		// The reader's first read only marks the timeline.
		synctest.Wait()

		mention := api.Mention(ada, "@dalbang_bot summarise https://example.com/paper")
		time.Sleep(time.Minute)
		r.answerOnce(port.ChannelX)

		replies := slices.DeleteFunc(api.Posts(), func(p xapi.Post) bool { return p.AuthorID != api.AccountID })
		if len(replies) != 1 || replies[0].Text != "Got it. Your bot is on it; its answers wait in dalbang." || replies[0].InReplyTo != mention {
			t.Errorf("the deployment's account posted %+v, want the confirmation in reply to post %s", replies, mention)
		}

		if stored, err := cfg.xTokenStore().PostingRefreshToken(t.Context()); err != nil || stored.Equal(cfg.X.refreshToken) {
			t.Errorf("the token file keeps the spent refresh token (%v), want the one X rotated it to", err)
		}
	})
}

// connectX gives ag the X adapter and the secrets for the scrubber that
// serve builds for a deployment account on api, over network, and returns
// the config that holds the account, whose data directory keeps its token
// file.
func connectX(t *testing.T, ag *app.Agent, api *xapi.Server, network *pipenet.Network) config {
	t.Helper()

	cfg := bubbleConfig(t)
	cfg.X = xAccount{AccountID: api.AccountID, ClientID: api.ClientID}
	cfg.X.clientSecret, cfg.X.bearerToken, cfg.X.refreshToken = port.NewSecret([]byte(api.ClientSecret)), port.NewSecret([]byte(api.BearerToken)), port.NewSecret([]byte(api.SignInAccount()))

	var err error
	if ag.Channels.X, ag.Channels.Secrets, err = cfg.xAdapter(network.Transport()); err != nil {
		t.Fatalf("the X adapter: %v", err)
	}

	ag.Channels.XRedirectURI = "https://dalbang.test/v1/x/oauth/callback"

	return cfg
}

// TestChannels_xTokensAreMasked: the tokens X gives the server while it runs,
// the refresh token a reply rotates it to and the access token the reply
// posts with, are masked in the mention that an X which echoes them delivers
// next, so neither reaches the events or the model.
func TestChannels_xTokensAreMasked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := xapi.New()
		network := pipenet.Serve(api)
		defer network.Close()

		var cfg config

		r := newChannelRig(t, func(ag *app.Agent) { cfg = connectX(t, ag, api, network) })
		r.model.Script(slices.Concat(replyAnswers(port.ConfirmPostTool, map[string]string{}), replyAnswers(port.ConfirmPostTool, map[string]string{}))...)
		ada := r.linkX(api)

		// The reader's first read only marks the timeline.
		synctest.Wait()

		api.Mention(ada, "@dalbang_bot first")
		time.Sleep(time.Minute)
		r.answerOnce(port.ChannelX)

		rotated, err := cfg.xTokenStore().PostingRefreshToken(t.Context())

		access := api.LiveAccessTokens()
		if err != nil || rotated.Equal(cfg.X.refreshToken) || len(access) != 1 {
			t.Fatalf("after a reply the token file holds the configured token (%v) or %d access tokens work, want X's new refresh token and the reply's access token", err, len(access))
		}

		given := map[string]string{"refresh token": reveal(rotated), "access token": access[0]}

		api.Mention(ada, string(echoed(given["refresh token"]+" "+given["access token"])))
		time.Sleep(time.Minute)
		synctest.Wait()

		sinks := map[string][]byte{"model requests": modelRequests(t, r.model), "events": eventBytes(t, r.srv)}
		if !bytes.Contains(sinks["model requests"], []byte("Yours:")) {
			t.Fatal("the model never read the mention that echoes the tokens")
		}

		for name, sink := range sinks {
			for what, token := range given {
				if form, ok := leakIn(sink, []byte(token)); ok {
					t.Errorf("the %s give the %s X gave away as %q", name, what, form)
				}
			}
		}
	})
}

// linkX links ada's X account, ada_lovelace on api, to the rig's bot
// through X's consent, the callback and her client's finish with the
// handoff the callback's page gave, wants the link's token revoked, and
// returns the account's X user ID.
func (r *channelRig) linkX(api *xapi.Server) string {
	t := r.api.t
	t.Helper()

	signIn := decodeAnswer[struct {
		URL string `json:"sign_in_url"`
	}](t, r.api.send(post("/v1/bots/"+string(r.bot)+"/x-link", nil).as(r.ada.AccessToken), nethttp.StatusOK)).URL

	u, err := url.Parse(signIn)
	if err != nil {
		t.Fatal(err)
	}

	q := u.Query()
	user := api.AddUser("ada_lovelace")
	code := api.Consent(user, q.Get("code_challenge"), q.Get("redirect_uri"), q.Get("scope"))
	page := r.api.send(get("/v1/x/oauth/callback?state="+url.QueryEscape(q.Get("state"))+"&code="+url.QueryEscape(code)), nethttp.StatusOK)

	state, handoff, ok := handoffIn(string(page))
	if !ok || len(api.Revoked()) != 1 || len(api.LiveAccessTokens()) != 0 {
		t.Fatalf("the callback page %s gives no handoff, or the link kept a token (%d revoked)", page, len(api.Revoked()))
	}

	linked := decodeAnswer[struct {
		Spec struct {
			Username string `json:"username"`
		} `json:"spec"`
	}](t, r.api.send(post("/v1/x/oauth/finish", map[string]string{"state": state, "handoff": handoff}).as(r.ada.AccessToken), nethttp.StatusOK))
	if linked.Spec.Username != "ada_lovelace" {
		t.Fatalf("the finish linked %+v, want ada_lovelace", linked)
	}

	return user
}
