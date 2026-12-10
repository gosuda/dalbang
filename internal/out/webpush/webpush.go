// Package webpush sends Web Push messages (RFC 8030) to the push services
// that browsers subscribe through: each message encrypted to its
// subscription with aes128gcm (RFC 8291) and signed with the server's VAPID
// key (RFC 8292). It hides the wire format, the cryptography and the push
// services' answers, and reaches push services at public addresses only.
package webpush

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/port"
)

// requestTimeout bounds one push, the connection included. A push service
// answers at once, since it only queues the message.
const requestTimeout = 30 * time.Second

// The idle connections a Client keeps for its next pushes. Push services
// are hosts that subscribers name, so without a bound each new host would
// keep its connections, and their file descriptors, for as long as it
// leaves them open.
const (
	maxIdleConns    = 32
	idleConnTimeout = 90 * time.Second
)

// Client sends pushes signed as one server.
type Client struct {
	// transport makes each request as it is, following no redirect.
	transport http.RoundTripper
	// subject is the server's https origin, the VAPID "sub" claim by which
	// a push service's operator can reach the sender.
	subject string
}

var _ port.Pusher = (*Client)(nil)

// Transport returns the HTTP transport of a Client that reaches public
// addresses only, through d, and never a proxy, whose connection the
// address checks would not guard.
func Transport(d egress.Dialer) *http.Transport {
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            d.DialContext,
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    requestTimeout,
		MaxResponseHeaderBytes: 64 << 10,
		MaxIdleConns:           maxIdleConns,
		IdleConnTimeout:        idleConnTimeout,
	}
}

// New returns a Client that sends with base, which decides where a request
// may go, and names subject, the server's https origin, in every VAPID
// token. It refuses a subject that is not an https origin.
func New(base http.RoundTripper, subject string) (*Client, error) {
	u, err := url.Parse(subject)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.String() != u.Scheme+"://"+u.Host {
		return nil, fmt.Errorf("web push: the VAPID subject %q is not an https origin", subject)
	}

	return &Client{transport: base, subject: subject}, nil
}

// Push encrypts msg to sub, signs the request with key and posts it to
// sub's endpoint, as port.Pusher says.
func (c *Client) Push(ctx context.Context, key port.PushKey, sub port.PushSubscription, msg port.PushMessage) error {
	if err := checkMessage(msg); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	req, err := c.request(ctx, key, sub, msg)
	if err != nil {
		return fmt.Errorf("web push to subscription %s: %w", sub.ID, err)
	}

	resp, err := c.transport.RoundTrip(req)

	switch {
	case errors.Is(err, egress.ErrRefused):
		return fmt.Errorf("web push to subscription %s: %w", sub.ID, err)
	case err != nil:
		return fmt.Errorf("web push to subscription %s: %w: %w", sub.ID, port.ErrUnavailable, err)
	}

	// The answer's body says nothing the status does not; it is read only
	// so the connection can serve the next push.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()

	return answerError(sub.ID, resp.StatusCode)
}

// request is the POST of msg to sub's endpoint: its payload encrypted to
// sub, and the headers of RFC 8030 and RFC 8292.
func (c *Client) request(ctx context.Context, key port.PushKey, sub port.PushSubscription, msg port.PushMessage) (*http.Request, error) {
	endpoint, err := url.Parse(sub.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" {
		return nil, errors.New("the subscription has no https endpoint")
	}

	body, err := seal(msg.Payload, receiver{public: sub.P256DH, auth: sub.Auth})
	if err != nil {
		return nil, err
	}

	auth, err := vapidAuthorization(key, endpoint.Scheme+"://"+endpoint.Host, c.subject, time.Now())
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.FormatInt(int64(msg.TTL/time.Second), 10))
	req.Header.Set("Urgency", string(msg.Urgency))

	return req, nil
}

// checkMessage refuses a message the push services would not carry as
// sent: a payload over port.MaxPushPayload, a TTL that is negative or not
// whole seconds, or an urgency RFC 8030 does not name.
func checkMessage(msg port.PushMessage) error {
	switch {
	case len(msg.Payload) > port.MaxPushPayload:
		return &port.InvalidError{Field: "payload", Reason: fmt.Sprintf("must be at most %d bytes", port.MaxPushPayload)}
	case msg.TTL < 0 || msg.TTL%time.Second != 0:
		return &port.InvalidError{Field: "ttl", Reason: "must be whole seconds, zero or more"}
	case msg.Urgency != port.PushUrgencyNormal && msg.Urgency != port.PushUrgencyHigh:
		return &port.InvalidError{Field: "urgency", Reason: "must be normal or high"}
	default:
		return nil
	}
}

// answerError reads a push service's status as port.Pusher says: 2xx took
// the message, 404 and 410 forgot the subscription, 429 and 5xx are an
// outage, and any other answer refused this message.
func answerError(id port.PushSubscriptionID, status int) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusNotFound || status == http.StatusGone:
		return fmt.Errorf("web push to subscription %s: status %d: %w", id, status, port.ErrPushGone)
	case status == http.StatusTooManyRequests || status >= 500:
		return fmt.Errorf("web push to subscription %s: status %d: %w", id, status, port.ErrUnavailable)
	default:
		return fmt.Errorf("web push to subscription %s: the push service refused the message with status %d", id, status)
	}
}
