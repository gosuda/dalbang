package main

import (
	"crypto/rand"
	"encoding/json"
	"log/slog"
	nethttp "net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	fakebf "gosuda.org/dalbang/internal/fake/botframework"
	"gosuda.org/dalbang/internal/fake/channels"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/fake/pipenet"
	"gosuda.org/dalbang/internal/fake/slackapi"
	"gosuda.org/dalbang/internal/out/botframework"
	"gosuda.org/dalbang/internal/out/slack"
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
// first read starts one task, and its reply goes to the sender once
// allowed.
func TestChannels_mailboxEndToEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		folder, sender := &channels.Folder{}, &channels.SMTP{Username: "bot@example.com", Password: rand.Text()}

		r := newChannelRig(t, func(ag *app.Agent) { ag.Mail, ag.Channels.SMTP = folder, sender })
		r.model.Script(replyCall...)
		login := r.item(map[string]any{
			"name": "Bot mailbox", "kind": "login", "origins": []string{"https://imap.example.com", "https://smtp.example.com"},
			"username": "bot@example.com", "values": map[string]string{"password": sender.Password},
		})
		r.channel(map[string]any{
			"kind": "mailbox", "login_item": login, "address": "bot@example.com", "folder": "INBOX",
			"imap_host": "imap.example.com", "imap_port": 993, "smtp_host": "smtp.example.com", "smtp_port": 465,
		})
		synctest.Wait()

		folder.Deliver(port.MailMessage{From: "carol@example.com", Subject: "Report", MessageID: "<r1@example.com>", Date: time.Now(), Text: "Where is it?"})
		time.Sleep(5 * time.Minute)
		r.answerOnce(port.ChannelMailbox)

		if mails := sender.Mails(); len(mails) != 1 || mails[0].To != "carol@example.com" || mails[0].Text != channelReply || mails[0].InReplyTo != "<r1@example.com>" {
			t.Errorf("SMTP sent %+v, want the reply to carol@example.com", mails)
		}
	})
}

// TestChannels_xEndToEnd: a person links their X account through the
// callback; their post that mentions the deployment's account starts one
// task, and the confirmation alone is replied once allowed.
func TestChannels_xEndToEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := channels.NewX()

		r := newChannelRig(t, func(ag *app.Agent) {
			ag.Channels.X, ag.Channels.XRedirectURI = x, "https://dalbang.test/v1/x/oauth/callback"
		})
		r.model.Script(model.Calls(model.Call("call-1", "confirm_post", map[string]string{})), model.Text("Answered."))

		signIn := decodeAnswer[struct {
			URL string `json:"sign_in_url"`
		}](t, r.api.send(post("/v1/bots/"+string(r.bot)+"/x-link", nil).as(r.ada.AccessToken), nethttp.StatusOK)).URL

		u, err := url.Parse(signIn)
		if err != nil {
			t.Fatal(err)
		}

		x.SignIn("code-1", port.XUser{ID: "4242", Username: "ada_lovelace"})
		page := r.api.send(get("/v1/x/oauth/callback?state="+url.QueryEscape(u.Query().Get("state"))+"&code=code-1"), nethttp.StatusOK)

		if !strings.Contains(string(page), "@ada_lovelace") {
			t.Fatalf("the callback page %s does not name the linked account", page)
		}

		post := x.Mention("4242", "ada_lovelace", "@dalbang summarise https://example.com/paper")
		time.Sleep(time.Minute)
		r.answerOnce(port.ChannelX)

		if replies := x.Replies(); len(replies) != 1 || replies[0].Text != "Got it. Your bot is on it; its answers wait in dalbang." || replies[0].To.Conversation != post {
			t.Errorf("X got replies %+v, want the confirmation to post %s", replies, post)
		}
	})
}
