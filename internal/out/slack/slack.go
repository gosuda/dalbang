// Package slack talks to Slack for one app: its Web API and its Socket
// Mode connection. It hides Slack's wire protocol: the methods it calls,
// the frames of Socket Mode, which of Slack's answers refuse a token, and
// which events are messages to the app's bot user.
package slack

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/port"
)

const (
	// apiBase is the one host a token goes to.
	apiBase = "https://slack.com/api/"
	// maxAnswerBytes caps what is read of a Web API answer; the three
	// methods used answer a few hundred bytes.
	maxAnswerBytes = 64 << 10
	// maxFrameBytes caps one Socket Mode frame. An event carries a message
	// of up to 40,000 characters with its blocks, past the 32 KiB that
	// coder/websocket reads by default.
	maxFrameBytes = 1 << 20
	callTimeout   = 30 * time.Second
	// A connection whose pong does not come back within pingTimeout is
	// dead, though no close reached us; a new one is opened.
	pingInterval = 30 * time.Second
	pingTimeout  = 10 * time.Second
	maxBackoff   = time.Minute
)

// refusals are the Web API errors that refuse the token itself, as the
// method pages of auth.test, apps.connections.open and chat.postMessage
// list them. Every other error is Slack failing to serve the call.
var refusals = map[string]bool{
	"invalid_auth": true, "not_authed": true, "account_inactive": true, "token_revoked": true,
	"token_expired": true, "not_allowed_token_type": true, "missing_scope": true,
	"no_permission": true, "team_access_not_granted": true, "access_denied": true,
}

// errFrame marks a Socket Mode frame that is malformed or of an unknown
// type. The connection that carried it ends unacknowledged, so the frames
// after it are read on a fresh connection, never out of step.
var errFrame = errors.New("slack socket mode: malformed or unknown frame")

// errLinkDisabled: the app's Socket Mode was turned off. It fails the
// channel though the connection opened, and a new connection is tried
// after a backoff, as after a failure, so it never spins.
var errLinkDisabled = errors.New("slack socket mode: the app's Socket Mode is off")

// Client is port.Slack.
type Client struct {
	transport http.RoundTripper
}

var _ port.Slack = (*Client)(nil)

// New returns a Client that reaches Slack through transport. It follows no
// redirect, so a token goes to no host but Slack's.
func New(transport http.RoundTripper) *Client {
	return &Client{transport: transport}
}

// answer is the part of a Web API answer the three methods use.
type answer struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
	URL   string `json:"url"`
	BotID string `json:"bot_id"`
}

// call posts form to method with token as its Bearer token. Neither the
// token nor Slack's answer appears in an error.
func (c *Client) call(ctx context.Context, method string, token port.Secret, form url.Values) (answer, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+method, strings.NewReader(form.Encode()))
	if err != nil {
		return answer{}, fmt.Errorf("slack %s: %w", method, err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_ = token.Use(func(v []byte) error {
		req.Header.Set("Authorization", "Bearer "+string(v))

		return nil
	})

	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return answer{}, fmt.Errorf("slack %s: %w: %w", method, port.ErrUnavailable, err)
	}

	defer func() { _ = resp.Body.Close() }()

	var a answer

	switch {
	case resp.StatusCode != http.StatusOK:
		return answer{}, fmt.Errorf("slack %s answered HTTP %d: %w", method, resp.StatusCode, port.ErrUnavailable)
	case json.NewDecoder(io.LimitReader(resp.Body, maxAnswerBytes)).Decode(&a) != nil:
		return answer{}, fmt.Errorf("slack %s answered no JSON: %w", method, port.ErrUnavailable)
	case !a.OK && refusals[a.Error]:
		return answer{}, fmt.Errorf("slack %s refused the token: %w", method, port.ErrChannelCredentials)
	case !a.OK:
		return answer{}, fmt.Errorf("slack %s failed: %w", method, port.ErrUnavailable)
	default:
		return a, nil
	}
}

// CheckSlack signs in with the bot token, which must be a bot's, and asks
// for a Socket Mode URL with the app token.
func (c *Client) CheckSlack(ctx context.Context, t port.SlackTokens) error {
	a, err := c.call(ctx, "auth.test", t.Bot, nil)
	if err != nil {
		return err
	}

	if a.BotID == "" {
		return fmt.Errorf("slack auth.test: the bot token signs in as no bot: %w", port.ErrChannelCredentials)
	}

	_, err = c.openURL(ctx, t.App)

	return err
}

// openURL returns a fresh Socket Mode URL, which must be wss at Slack.
func (c *Client) openURL(ctx context.Context, app port.Secret) (string, error) {
	a, err := c.call(ctx, "apps.connections.open", app, nil)
	if err != nil {
		return "", err
	}

	u, err := url.Parse(a.URL)
	if err != nil || u.Scheme != "wss" || (u.Hostname() != "slack.com" && !strings.HasSuffix(u.Hostname(), ".slack.com")) {
		return "", fmt.Errorf("slack apps.connections.open named no wss URL at slack.com: %w", port.ErrUnavailable)
	}

	return a.URL, nil
}

// PostSlack posts text to the conversation of to, in its thread when it
// names one.
func (c *Client) PostSlack(ctx context.Context, t port.SlackTokens, to port.ChannelAddress, text string) error {
	if err := to.Validate(port.ChannelSlack); err != nil {
		return fmt.Errorf("slack chat.postMessage: %w", err)
	}

	form := url.Values{"channel": {to.Conversation}, "text": {text}}
	if to.Thread != "" {
		form.Set("thread_ts", to.Thread)
	}

	_, err := c.call(ctx, "chat.postMessage", t.Bot, form)

	return err
}

// ListenSlack implements port.Slack. A connection that ends because Slack
// asked opens the next at once; one that fails waits a backoff that doubles
// from a second to a minute and starts over after a clean end. A connection
// that broke after its hello is no failure of the channel's yet: whether
// the next one opens is what status hears.
func (c *Client) ListenSlack(ctx context.Context, t port.SlackTokens, status func(context.Context, error), deliver func(context.Context, port.ChannelInbound) error) error {
	failures := 0

	for {
		opened, err := c.listenOnce(ctx, t, status, deliver)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}

		if errors.Is(err, port.ErrChannelCredentials) {
			return err
		}

		if err != nil && (!opened || errors.Is(err, errLinkDisabled)) {
			status(ctx, err)
		}

		failures = next(failures, err)

		if err := pause(ctx, backoff(failures)); err != nil {
			return err
		}
	}
}

// next counts the failed connections in a row after one that ended with
// err: a clean end starts the count over.
func next(failures int, err error) int {
	if err == nil {
		return 0
	}

	return failures + 1
}

// pause waits d, or until ctx ends with its cause.
func pause(ctx context.Context, d time.Duration) error {
	wait := time.NewTimer(d)
	defer wait.Stop()

	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-wait.C:
		return nil
	}
}

// backoff is the wait before the next connection after failures failed
// ones in a row.
func backoff(failures int) time.Duration {
	if failures == 0 {
		return 0
	}

	return min(time.Second<<min(failures-1, 6), maxBackoff)
}

// listenOnce holds one Socket Mode connection and reports its hello to
// status. It returns nil when Slack asked for a new connection, and an
// error when the connection failed; opened says whether the hello came.
func (c *Client) listenOnce(ctx context.Context, t port.SlackTokens, status func(context.Context, error), deliver func(context.Context, port.ChannelInbound) error) (opened bool, err error) {
	u, err := c.openURL(ctx, t.App)
	if err != nil {
		return false, err
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// The URL's ticket opens the connection, so a dial error, which quotes
	// it, is not passed on.
	conn, handshake, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: &http.Client{
		Transport:     c.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}})
	if err != nil {
		// On failure the body is a copy of what Slack sent.
		if handshake != nil {
			_ = handshake.Body.Close()
		}

		return false, fmt.Errorf("slack socket mode: the connection did not open: %w", port.ErrUnavailable)
	}

	defer func() { _ = conn.CloseNow() }()

	conn.SetReadLimit(maxFrameBytes)

	var pings sync.WaitGroup

	pings.Go(func() { keepAlive(ctx, conn, cancel) })
	defer func() {
		cancel(nil)
		pings.Wait()
	}()

	return serve(ctx, conn, status, deliver)
}

// serve reads conn's frames until it ends, as listenOnce returns.
func serve(ctx context.Context, conn *websocket.Conn, status func(context.Context, error), deliver func(context.Context, port.ChannelInbound) error) (opened bool, err error) {
	for {
		kind, data, err := conn.Read(ctx)

		switch {
		case err != nil:
			return opened, fmt.Errorf("slack socket mode: the connection broke: %w", errors.Join(port.ErrUnavailable, context.Cause(ctx)))
		case kind != websocket.MessageText:
			return opened, errFrame
		}

		hello, done, err := handle(ctx, conn, data, deliver)
		if hello && !opened {
			opened = true
			status(ctx, nil)
		}

		if done || err != nil {
			return opened, err
		}
	}
}

// keepAlive pings conn until ctx ends, and ends the connection with stop
// when a pong does not come back.
func keepAlive(ctx context.Context, conn *websocket.Conn, stop context.CancelCauseFunc) {
	tick := time.NewTicker(pingInterval)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}

		pctx, cancel := context.WithTimeout(ctx, pingTimeout)
		err := conn.Ping(pctx)

		cancel()

		if err != nil {
			stop(errors.New("slack socket mode: no pong"))

			return
		}
	}
}

// frame is a Socket Mode frame, as the Socket Mode guide shows them.
type frame struct {
	Type       string          `json:"type"`
	EnvelopeID string          `json:"envelope_id"`
	Reason     string          `json:"reason"`
	Payload    json.RawMessage `json:"payload"`
}

// handle acts on one frame. hello reports Slack's hello, which opens the
// connection, and done that Slack asked for a new connection.
func handle(ctx context.Context, conn *websocket.Conn, data []byte, deliver func(context.Context, port.ChannelInbound) error) (hello, done bool, err error) {
	var f frame
	if err := json.Unmarshal(data, &f); err != nil {
		return false, false, errFrame
	}

	switch f.Type {
	case "hello":
		return true, false, nil
	case "disconnect":
		done, err := disconnect(f.Reason)

		return false, done, err
	case "events_api", "interactive", "slash_commands":
		if f.EnvelopeID == "" {
			return false, false, errFrame
		}

		stored, err := store(ctx, f, deliver)
		if err != nil || !stored {
			return false, false, err
		}

		return false, false, ack(ctx, conn, f.EnvelopeID)
	default:
		return false, false, errFrame
	}
}

// disconnect reads a disconnect frame: a warning keeps the connection until
// the disconnect it announces, and every other reason ends it.
func disconnect(reason string) (done bool, err error) {
	switch reason {
	case "warning":
		return false, nil
	case "link_disabled":
		return true, errLinkDisabled
	default:
		return true, nil
	}
}

// store delivers the message an envelope carries, if any, and reports
// whether the envelope may be acknowledged: it carries none, or deliver
// stored it now or before. One deliver could not store stays
// unacknowledged, so Slack sends it again.
func store(ctx context.Context, f frame, deliver func(context.Context, port.ChannelInbound) error) (bool, error) {
	if f.Type != "events_api" {
		return true, nil
	}

	in, ok, err := messageOf(f.Payload)
	if err != nil || !ok {
		return err == nil, err
	}

	if err := deliver(ctx, in); err != nil && !errors.Is(err, port.ErrConflict) {
		return false, ctx.Err()
	}

	return true, nil
}

func ack(ctx context.Context, conn *websocket.Conn, envelopeID string) error {
	data, err := json.Marshal(struct {
		EnvelopeID string `json:"envelope_id"`
	}{envelopeID})
	if err != nil {
		return fmt.Errorf("slack socket mode: encode an ack: %w", err)
	}

	if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
		return fmt.Errorf("slack socket mode: ack: %w", errors.Join(port.ErrUnavailable, err))
	}

	return nil
}

// event is the part of an Events API event the channel reads.
type event struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	User        string `json:"user"`
	BotID       string `json:"bot_id"`
	Text        string `json:"text"`
	TS          string `json:"ts"`
	ThreadTS    string `json:"thread_ts"`
	Channel     string `json:"channel"`
	ChannelType string `json:"channel_type"`
}

// personSubtypes are the subtypes of a message a person posted: a plain
// one, one with a file, and a thread reply also sent to the conversation.
// Every other subtype is an edit, a deletion, a join or an app's post.
var personSubtypes = map[string]bool{"": true, "file_share": true, "thread_broadcast": true}

// replyThread reports whether e is a message to the bot user from a person,
// and the thread its reply goes to. Edits, deletions, joins and every
// app's own posts, the bot's replies among them, are none.
func (e *event) replyThread() (string, bool) {
	switch {
	case !personSubtypes[e.Subtype] || e.BotID != "":
		return "", false
	case e.Type == "app_mention":
		// A mention in a channel is answered in its thread.
		return cmp.Or(e.ThreadTS, e.TS), true
	case e.Type == "message" && e.ChannelType == "im":
		return e.ThreadTS, true
	default:
		return "", false
	}
}

// messageOf returns the message an events_api payload carries to the app's
// bot user: a mention of it, or a direct message to it, posted by a person.
func messageOf(payload json.RawMessage) (port.ChannelInbound, bool, error) {
	var p struct {
		Type  string `json:"type"`
		Event *event `json:"event"`
	}

	if err := json.Unmarshal(payload, &p); err != nil {
		return port.ChannelInbound{}, false, errFrame
	}

	if p.Type != "event_callback" {
		return port.ChannelInbound{}, false, nil
	}

	if p.Event == nil {
		return port.ChannelInbound{}, false, errFrame
	}

	e := p.Event

	thread, ok := e.replyThread()
	if !ok {
		return port.ChannelInbound{}, false, nil
	}

	in := port.ChannelInbound{
		// ts is unique within its conversation.
		ExternalID: e.Channel + "/" + e.TS,
		From:       port.ChannelSender(e.User),
		Text:       port.ChannelText(e.Text),
		ReplyTo:    port.ChannelAddress{Conversation: e.Channel, Thread: thread},
		ReceivedAt: time.Now(),
	}

	if e.User == "" || e.TS == "" || (port.ChannelMessage{ChannelInbound: in}).Check(port.ChannelSlack) != nil {
		return port.ChannelInbound{}, false, errFrame
	}

	return in, true, nil
}
