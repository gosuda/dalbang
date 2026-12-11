package slack_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/pipenet"
	"gosuda.org/dalbang/internal/fake/slackapi"
	"gosuda.org/dalbang/internal/out/slack"
	"gosuda.org/dalbang/internal/port"
)

// rig is one app's Slack on an in-memory network and a client of it, with
// tokens made for the test.
type rig struct {
	slack    *slackapi.Server
	network  *pipenet.Network
	client   *slack.Client
	tokens   port.SlackTokens
	app, bot string
}

// newRig must run inside the synctest bubble of its test.
func newRig(t *testing.T) *rig {
	t.Helper()

	r := &rig{app: "xapp-1-" + rand.Text(), bot: "xoxb-" + rand.Text()}
	r.slack = slackapi.New(r.app, r.bot)
	r.network = pipenet.Serve(r.slack)
	r.client = slack.New(r.network.Transport())
	r.tokens = port.SlackTokens{App: port.NewSecret([]byte(r.app)), Bot: port.NewSecret([]byte(r.bot))}

	t.Cleanup(func() {
		r.network.Close()
		r.slack.Close()
	})

	return r
}

// inbox records what ListenSlack delivers and answers with the errors it
// is given, one per delivery, then nil.
type inbox struct {
	mu sync.Mutex
	// +checklocks:mu
	got []port.ChannelInbound
	// +checklocks:mu
	failWith []error
	// +checklocks:mu
	statuses []error
}

func (b *inbox) status(_ context.Context, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.statuses = append(b.statuses, err)
}

// heard returns what status heard, in order.
func (b *inbox) heard() []error {
	b.mu.Lock()
	defer b.mu.Unlock()

	return slices.Clone(b.statuses)
}

func (b *inbox) deliver(_ context.Context, in port.ChannelInbound) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.got = append(b.got, in)

	if len(b.failWith) == 0 {
		return nil
	}

	err := b.failWith[0]
	b.failWith = b.failWith[1:]

	return err
}

func (b *inbox) delivered() []port.ChannelInbound {
	b.mu.Lock()
	defer b.mu.Unlock()

	return slices.Clone(b.got)
}

// listen runs ListenSlack until the test ends.
func (r *rig) listen(t *testing.T, b *inbox) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())

	var listening sync.WaitGroup

	listening.Go(func() { _ = r.client.ListenSlack(ctx, r.tokens, b.status, b.deliver) })

	t.Cleanup(func() {
		cancel()
		listening.Wait()
	})
}

// sendFrames sends the recorded frames named as they are.
func sendFrames(t *testing.T, s *slackapi.Server, names ...string) {
	t.Helper()

	for _, name := range names {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}

		s.Send(data)
	}
}

// envelopeOf reads a recorded envelope frame.
func envelopeOf(t *testing.T, name string) (id, kind string, payload json.RawMessage) {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}

	var f struct {
		EnvelopeID string          `json:"envelope_id"`
		Type       string          `json:"type"`
		Payload    json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("%s: %v", name, err)
	}

	return f.EnvelopeID, f.Type, f.Payload
}

// TestListenSlack_acksOnlyWhatWasStored: an envelope is acknowledged only
// once deliver stored its message or found it stored before; one that
// deliver could not store stays unacknowledged and comes again.
func TestListenSlack_acksOnlyWhatWasStored(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
		acked   bool
	}{
		{"store failed", errors.New("the store is down"), false},
		{"channel full", port.ErrRateLimited, false},
		{"stored before", fmt.Errorf("message m1: %w", port.ErrConflict), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				b := &inbox{failWith: []error{tc.failure}}
				r.listen(t, b)

				id, kind, payload := envelopeOf(t, "events_api_app_mention.json")
				synctest.Wait()
				r.slack.Queue(id, kind, payload)
				synctest.Wait()

				if got := len(b.delivered()); got != 1 {
					t.Fatalf("delivered %d times, want 1", got)
				}

				if acked := slices.Contains(r.slack.Acks(), id); acked != tc.acked {
					t.Fatalf("acked = %v after deliver returned %v, want %v", acked, tc.failure, tc.acked)
				}

				if tc.acked {
					return
				}

				// Slack delivers an unacknowledged envelope again, here on
				// the connection that a refresh opens.
				r.slack.Disconnect("refresh_requested")
				synctest.Wait()

				got := b.delivered()
				if len(got) != 2 || got[1].ExternalID != got[0].ExternalID {
					t.Fatalf("after a refresh delivered %+v, want the same message twice", got)
				}

				if acks := r.slack.Acks(); !slices.Equal(acks, []string{id}) {
					t.Fatalf("acks = %v, want %v once the second delivery stored it", acks, id)
				}
			})
		})
	}
}

// TestListenSlack_badFrameEndsTheConnection: a frame that is not JSON, of
// an unknown type, or an envelope without its ID ends the connection that
// carried it unacknowledged, and the next opens after the backoff, which
// doubles from a second and starts over when Slack ends a connection.
func TestListenSlack_badFrameEndsTheConnection(t *testing.T) {
	for _, bad := range []string{`not json`, `{"type":"surprise"}`, `{"type":"events_api","payload":{}}`, `{"type":"events_api","envelope_id":"e1","payload":{"type":"event_callback","event":{"type":"app_mention","user":"U1","text":"hi","ts":"1.2","channel":"C 1"}}}`} {
		t.Run(bad, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				b := &inbox{}
				r.listen(t, b)
				synctest.Wait()

				connections := func(want int) {
					t.Helper()
					synctest.Wait()

					if got := r.slack.Connections(); got != want {
						t.Fatalf("%d connections, want %d", got, want)
					}
				}

				r.slack.Send([]byte(bad))
				connections(1)
				time.Sleep(time.Second - time.Nanosecond)
				connections(1)
				time.Sleep(time.Nanosecond)
				connections(2)

				r.slack.Send([]byte(bad))
				time.Sleep(2*time.Second - time.Nanosecond)
				connections(2)
				time.Sleep(time.Nanosecond)
				connections(3)

				r.slack.Disconnect("refresh_requested")
				connections(4)

				if len(r.slack.Acks()) != 0 || len(b.delivered()) != 0 {
					t.Fatalf("a bad frame was acked %v or delivered %v", r.slack.Acks(), b.delivered())
				}
			})
		})
	}
}

// TestListenSlack_reconnectsAfterSilence: a connection whose pong does not
// come back is dead though no close arrived, and a new one opens.
func TestListenSlack_reconnectsAfterSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.listen(t, &inbox{})
		synctest.Wait()

		// The hung network holds the idle HTTP connection too, so the
		// first call for a new URL times out before a fresh one opens.
		r.network.Hang()
		time.Sleep(2 * time.Minute)
		synctest.Wait()

		if got := r.slack.Connections(); got != 2 {
			t.Fatalf("%d connections two minutes after the network hung, want 2", got)
		}
	})
}

// TestListenSlack_linkDisabledWaits: when Slack ends a connection because
// the app's Socket Mode is off, the next waits the backoff, so a refusal
// repeated on every connection never spins.
func TestListenSlack_linkDisabledWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.listen(t, &inbox{})
		synctest.Wait()

		r.slack.Disconnect("link_disabled")
		synctest.Wait()

		if got := r.slack.Connections(); got != 1 {
			t.Fatalf("%d connections at once after link_disabled, want 1", got)
		}

		time.Sleep(time.Second)
		synctest.Wait()

		if got := r.slack.Connections(); got != 2 {
			t.Fatalf("%d connections a second after link_disabled, want 2", got)
		}
	})
}

// TestListenSlack_reportsWhatOpens: status hears each connection's hello,
// and a failure only when the app's Socket Mode is off or no connection
// opens: a connection that broke after its hello and opened again at once
// is no failure of the channel's.
func TestListenSlack_reportsWhatOpens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		b := &inbox{}
		r.listen(t, b)
		synctest.Wait()

		r.slack.Close()
		time.Sleep(time.Second)
		synctest.Wait()

		if got := b.heard(); len(got) != 2 || got[0] != nil || got[1] != nil {
			t.Fatalf("status heard %v after a connection broke and one opened again, want two hellos", got)
		}

		r.slack.Disconnect("link_disabled")
		synctest.Wait()

		if got := b.heard(); len(got) != 3 || got[2] == nil {
			t.Fatalf("status heard %v after link_disabled, want a failure last", got)
		}

		time.Sleep(time.Minute)
		synctest.Wait()

		if got := b.heard(); got[len(got)-1] != nil {
			t.Fatalf("status heard %v once a connection opened again, want a hello last", got)
		}
	})
}

// TestSlack_refusedTokens: a token Slack refuses fails with
// ErrChannelCredentials, ListenSlack returns on it, and no error quotes
// the token, though the server's answer does.
func TestSlack_refusedTokens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		wrongApp, wrongBot := "xapp-1-"+rand.Text(), "xoxb-"+rand.Text()
		bad := port.SlackTokens{App: port.NewSecret([]byte(wrongApp)), Bot: port.NewSecret([]byte(wrongBot))}
		appOnly := port.SlackTokens{App: bad.App, Bot: r.tokens.Bot}
		to := port.ChannelAddress{Conversation: "C123ABC456"}

		errs := map[string]error{
			"CheckSlack, bot token": r.client.CheckSlack(t.Context(), bad),
			"CheckSlack, app token": r.client.CheckSlack(t.Context(), appOnly),
			"PostSlack":             r.client.PostSlack(t.Context(), bad, to, "hi"),
			"ListenSlack":           r.client.ListenSlack(t.Context(), appOnly, (&inbox{}).status, (&inbox{}).deliver),
		}

		for name, err := range errs {
			if !errors.Is(err, port.ErrChannelCredentials) {
				t.Errorf("%s: %v, want ErrChannelCredentials", name, err)

				continue
			}

			for _, secret := range []string{wrongApp, wrongBot, r.app, r.bot} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("%s: the error %q quotes a token", name, err)
				}
			}
		}

		if err := r.client.CheckSlack(t.Context(), r.tokens); err != nil {
			t.Errorf("CheckSlack with the app's tokens: %v", err)
		}

		for _, req := range r.slack.Requests() {
			if req.Authorization != "" && req.Host != "slack.com" {
				t.Errorf("a token went to %s%s", req.Host, req.Path)
			}
		}
	})
}

// TestPostSlack_postsToTheThread: a reply goes to its conversation, in its
// thread when the address names one.
func TestPostSlack_postsToTheThread(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)

		for _, to := range []port.ChannelAddress{{Conversation: "C123ABC456", Thread: "1515449522.000016"}, {Conversation: "D024BE91L"}} {
			if err := r.client.PostSlack(t.Context(), r.tokens, to, "line one\nline two"); err != nil {
				t.Fatalf("PostSlack to %+v: %v", to, err)
			}
		}

		want := []slackapi.Post{
			{Channel: "C123ABC456", Text: "line one\nline two", ThreadTS: "1515449522.000016"},
			{Channel: "D024BE91L", Text: "line one\nline two"},
		}
		if got := r.slack.Posts(); !slices.Equal(got, want) {
			t.Fatalf("posts = %+v, want %+v", got, want)
		}

		if err := r.client.PostSlack(t.Context(), r.tokens, port.ChannelAddress{Conversation: "C1\r\nX: y"}, "hi"); err == nil {
			t.Fatal("PostSlack took an address of two lines")
		}
	})
}

// TestListenSlack_cleansText: a message with control characters and past
// the cap arrives cleaned and whole, for the server to mask before it cuts
// it.
func TestListenSlack_cleansText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		b := &inbox{}
		r.listen(t, b)
		synctest.Wait()

		text := "first\r\nsecond\x00" + strings.Repeat("x", port.MaxChannelTextRunes)
		payload, err := json.Marshal(map[string]any{"type": "event_callback", "event": map[string]any{
			"type": "message", "channel_type": "im", "channel": "D024BE91L", "user": "U2147483697", "text": text, "ts": "1355517523.000005",
		}})
		if err != nil {
			t.Fatal(err)
		}

		r.slack.Queue("e1", "events_api", payload)
		synctest.Wait()

		got := b.delivered()
		if len(got) != 1 {
			t.Fatalf("delivered %d messages, want 1", len(got))
		}

		if err := got[0].Check(port.ChannelSlack); err != nil {
			t.Fatal(err)
		}

		if want := "first\nsecond " + strings.Repeat("x", port.MaxChannelTextRunes); string(got[0].Text) != want {
			t.Fatalf("text %.20q of %d bytes, want %.20q of %d", got[0].Text, len(got[0].Text), want, len(want))
		}
	})
}

// TestCheckSlack_refusesWhatIsNotSlack: a bot token that signs in as no
// bot is refused, and a Socket Mode URL that is not wss at slack.com is
// not followed.
func TestCheckSlack_refusesWhatIsNotSlack(t *testing.T) {
	for _, tc := range []struct {
		name, authTest, open string
		want                 error
	}{
		{"a user token as the bot's", `{"ok":true,"user_id":"U1","user":"ann"}`, `{"ok":true,"url":"wss://wss-primary.slack.com/link/?ticket=1"}`, port.ErrChannelCredentials},
		{"a URL at another host", `{"ok":true,"bot_id":"B1"}`, `{"ok":true,"url":"wss://slack.com.example.net/link/?ticket=1"}`, port.ErrUnavailable},
		{"a URL that is not wss", `{"ok":true,"bot_id":"B1"}`, `{"ok":true,"url":"ws://wss-primary.slack.com/link/?ticket=1"}`, port.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				answers := map[string]string{"/api/auth.test": tc.authTest, "/api/apps.connections.open": tc.open}
				network := pipenet.Serve(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					_, _ = w.Write([]byte(answers[req.URL.Path]))
				}))
				defer network.Close()

				tokens := port.SlackTokens{App: port.NewSecret([]byte("xapp-1-" + rand.Text())), Bot: port.NewSecret([]byte("xoxb-" + rand.Text()))}
				if err := slack.New(network.Transport()).CheckSlack(t.Context(), tokens); !errors.Is(err, tc.want) {
					t.Fatalf("CheckSlack: %v, want %v", err, tc.want)
				}
			})
		})
	}
}

// TestListenSlack_recordedFrames: every recorded frame is read; the
// messages to the bot user arrive as inbound messages that pass
// ChannelMessage.Check, every other envelope is acknowledged and dropped,
// and hello and a disconnect warning keep the connection.
func TestListenSlack_recordedFrames(t *testing.T) {
	wantDelivered := map[string]port.ChannelInbound{
		"events_api_app_mention.json": {
			ExternalID: "C123ABC456/1515449522.000016", From: "U123ABC456", Text: "What is the hour of the pearl, <@U0LAN0Z89>?",
			ReplyTo: port.ChannelAddress{Conversation: "C123ABC456", Thread: "1515449522.000016"},
		},
		"events_api_app_mention_recorded.json": {
			ExternalID: "redacted/1610927831.000200", From: "redacted", Text: "<@U01JKSB8T7Y> test",
			ReplyTo: port.ChannelAddress{Conversation: "redacted", Thread: "1610927831.000200"},
		},
		"events_api_message_im.json": {
			ExternalID: "D024BE91L/1355517523.000005", From: "U2147483697", Text: "Hello hello can you hear me?",
			ReplyTo: port.ChannelAddress{Conversation: "D024BE91L"},
		},
		"events_api_file_share_im.json": {
			ExternalID: "D0L4B9P0Q/1529342088.000086", From: "U123ABC456", Text: "We got one!",
			ReplyTo: port.ChannelAddress{Conversation: "D0L4B9P0Q"},
		},
		"events_api_thread_broadcast_im.json": {
			ExternalID: "D0L4B9P0Q/1673464745.620769", From: "U123ABC456", Text: "broadcasting this reply",
			ReplyTo: port.ChannelAddress{Conversation: "D0L4B9P0Q", Thread: "1673464730.703009"},
		},
	}
	dropped := []string{"events_api_message_channel.json", "events_api_bot_message_im.json", "events_api_own_reply_im.json", "events_api_message_changed_im.json", "slash_commands.json"}

	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		b := &inbox{}
		r.listen(t, b)
		synctest.Wait()

		sendFrames(t, r.slack, "hello.json", "disconnect_warning.json")

		var ids []string

		for _, name := range append(slices.Sorted(maps.Keys(wantDelivered)), dropped...) {
			id, kind, payload := envelopeOf(t, name)
			ids = append(ids, id)
			r.slack.Queue(id, kind, payload)
			synctest.Wait()
		}

		if got := r.slack.Connections(); got != 1 {
			t.Fatalf("%d connections, want the first kept", got)
		}

		if acks := r.slack.Acks(); !slices.Equal(acks, ids) {
			t.Fatalf("acks = %v, want every envelope %v", acks, ids)
		}

		checkDelivered(t, b.delivered(), wantDelivered)
	})
}

// checkDelivered checks that got holds the messages of want, in the order
// of their fixtures' names, each one storage keeps.
func checkDelivered(t *testing.T, got []port.ChannelInbound, want map[string]port.ChannelInbound) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("delivered %d messages, want %d: %+v", len(got), len(want), got)
	}

	for i, name := range slices.Sorted(maps.Keys(want)) {
		in := got[i]

		if err := (port.ChannelMessage{ChannelInbound: in}).Check(port.ChannelSlack); err != nil {
			t.Errorf("%s: %v", name, err)
		}

		if in.ReceivedAt.IsZero() {
			t.Errorf("%s: no receive time", name)
		}

		in.ReceivedAt = time.Time{}
		if in != want[name] {
			t.Errorf("%s: delivered %+v, want %+v", name, in, want[name])
		}
	}
}
