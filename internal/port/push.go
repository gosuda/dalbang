package port

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"time"
)

// PushKey is the server's VAPID key pair (RFC 8292): an ECDSA P-256 private
// key in PKCS #8 DER. Each server makes its own once and keeps it for good,
// since every browser subscription names its public half and a new key
// would orphan them all. Storage keeps it unsealed in the database file and
// its backups: whoever holds it can push only to endpoints they also hold,
// and the endpoints live in that same file.
type PushKey struct {
	PKCS8 []byte
}

// NewPushKey makes a fresh VAPID key pair from the system's random source.
func NewPushKey() (PushKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return PushKey{}, fmt.Errorf("make VAPID key: %w", err)
	}

	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return PushKey{}, fmt.Errorf("encode VAPID key: %w", err)
	}

	return PushKey{PKCS8: der}, nil
}

// Private returns the key, and fails unless PKCS8 holds an ECDSA P-256 key.
func (k PushKey) Private() (*ecdsa.PrivateKey, error) {
	parsed, err := x509.ParsePKCS8PrivateKey(k.PKCS8)
	if err != nil {
		return nil, fmt.Errorf("VAPID key: %w", err)
	}

	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("VAPID key: not an ECDSA P-256 key")
	}

	return key, nil
}

// Public returns the application server key a browser subscribes with: the
// uncompressed P-256 point, unpadded base64url.
func (k PushKey) Public() (string, error) {
	key, err := k.Private()
	if err != nil {
		return "", err
	}

	pub, err := key.PublicKey.ECDH()
	if err != nil {
		return "", fmt.Errorf("VAPID key: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(pub.Bytes()), nil
}

// PushSubscriptionID identifies one device's push subscription.
type PushSubscriptionID string

// PushSubscriptionInput is a browser's PushSubscription as its toJSON
// gives it: the push service's endpoint and the keys of RFC 8291, each
// unpadded base64url.
type PushSubscriptionInput struct {
	Endpoint string
	P256DH   string
	Auth     string
}

const (
	maxPushEndpointBytes = 2048
	pushAuthBytes        = 16
)

// Validate reports every invalid field; Classify shows the first.
func (in PushSubscriptionInput) Validate() error {
	_, _, err := in.keys()

	return errors.Join(checkPushEndpoint(in.Endpoint), err)
}

// keys decodes the two keys, and reports each that is invalid: p256dh must
// be a point on P-256 and auth 16 bytes.
func (in PushSubscriptionInput) keys() (point, auth []byte, err error) {
	var errs []error

	point, perr := base64.RawURLEncoding.DecodeString(in.P256DH)
	if perr == nil {
		_, perr = ecdh.P256().NewPublicKey(point)
	}
	if perr != nil {
		errs = append(errs, &InvalidError{Field: "keys.p256dh", Reason: "must be an uncompressed P-256 point, unpadded base64url"})
	}

	auth, aerr := base64.RawURLEncoding.DecodeString(in.Auth)
	if aerr != nil || len(auth) != pushAuthBytes {
		errs = append(errs, &InvalidError{Field: "keys.auth", Reason: fmt.Sprintf("must be %d bytes, unpadded base64url", pushAuthBytes)})
	}

	return point, auth, errors.Join(errs...)
}

// checkPushEndpoint accepts an absolute https URL with a host and no user or
// fragment. Whether its host has only public addresses is the push
// adapter's to check when it dials, since a name can resolve anywhere later.
func checkPushEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || len(endpoint) > maxPushEndpointBytes || u.Scheme != "https" || u.Hostname() == "" ||
		u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return &InvalidError{Field: "endpoint", Reason: fmt.Sprintf("must be an https URL with a host, of at most %d bytes", maxPushEndpointBytes)}
	}

	return nil
}

// Subscription returns in as the subscription id of session, made at at,
// and fails as Validate does.
func (in PushSubscriptionInput) Subscription(id PushSubscriptionID, session SessionID, at time.Time) (PushSubscription, error) {
	point, auth, err := in.keys()
	if err = errors.Join(checkPushEndpoint(in.Endpoint), err); err != nil {
		return PushSubscription{}, err
	}

	return PushSubscription{ID: id, Session: session, Endpoint: in.Endpoint, P256DH: point, Auth: auth, CreatedAt: at}, nil
}

// PushSubscription is one device's Web Push subscription. It belongs to the
// session that made it, not only to the account, so a device that signs out,
// or whose session is revoked or lapses, gets no more pushes: delivery skips
// and deletes the subscriptions of a session that is revoked or past its
// refresh expiry.
type PushSubscription struct {
	ID       PushSubscriptionID
	Session  SessionID
	Endpoint string
	// P256DH is the uncompressed P-256 point the browser made (65 bytes).
	P256DH []byte
	// Auth is the browser's authentication secret (16 bytes).
	Auth      []byte
	CreatedAt time.Time
}

// Check reports whether s names its ID and session and its other fields
// have the shapes PushSubscriptionInput accepts.
func (s PushSubscription) Check() error {
	if s.ID == "" || s.Session == "" {
		return errors.New("a push subscription names its ID and session")
	}

	return PushSubscriptionInput{
		Endpoint: s.Endpoint,
		P256DH:   base64.RawURLEncoding.EncodeToString(s.P256DH),
		Auth:     base64.RawURLEncoding.EncodeToString(s.Auth),
	}.Validate()
}

// MaxPushSubscriptions caps the subscriptions of one account, which bounds
// the pushes one escalation sends. The cap is the app's to apply.
const MaxPushSubscriptions = 20

// PushStore keeps the server's VAPID key and the devices' subscriptions.
// Each subscription names a stored session, and PutPushSubscription refuses
// one of a missing session, or one that fails Check, with a storage
// failure.
type PushStore interface {
	// PushKey returns the server's key, and fails with ErrNotFound before
	// the first CreatePushKey.
	PushKey(ctx context.Context) (PushKey, error)

	// CreatePushKey stores k as the server's key for good. A second fails
	// with ErrConflict; a key that fails Private fails with a storage
	// failure.
	CreatePushKey(ctx context.Context, k PushKey) error

	// PutPushSubscription stores s, first deleting any subscription with
	// s's endpoint, whoever's it was: a browser that subscribes again, as
	// after another account signs in on it, keeps its endpoint, and only
	// its latest session may receive. It fails with ErrConflict when
	// another endpoint's subscription has s.ID.
	PutPushSubscription(ctx context.Context, s PushSubscription) error

	// PushSubscriptions returns the subscriptions of every session of
	// account's, revoked or not, oldest first: by CreatedAt, then by ID's
	// byte order. An account with none, stored or not, has an empty list.
	PushSubscriptions(ctx context.Context, account AccountID) ([]PushSubscription, error)

	// DeletePushSubscription deletes subscription id.
	DeletePushSubscription(ctx context.Context, id PushSubscriptionID) error
}

// PushSubscriptions is how a device asks for and stops Web Push.
type PushSubscriptions interface {
	// SubscribePush stores in as the subscription of p's session, replacing
	// any earlier one with its endpoint. An account at
	// MaxPushSubscriptions fails with ErrConflict. A server that cannot
	// push, because it has no https origin, fails with ErrUnavailable.
	SubscribePush(ctx context.Context, p Principal, in PushSubscriptionInput) (PushSubscription, error)

	// UnsubscribePush deletes a subscription of p's account; one that is
	// not fails with ErrNotFound.
	UnsubscribePush(ctx context.Context, p Principal, id PushSubscriptionID) error
}

// PushUrgency is the Urgency header of RFC 8030 section 5.3.
type PushUrgency string

const (
	PushUrgencyNormal PushUrgency = "normal"
	PushUrgencyHigh   PushUrgency = "high"
)

// MaxPushPayload is the most plaintext one push carries: RFC 8291 allows a
// single record of 4096 bytes, of which its header takes 86, the AEAD tag 16
// and the padding delimiter 1.
const MaxPushPayload = 4096 - 86 - 16 - 1

// PushMessage is one push: the plaintext the service worker reads, how long
// the push service keeps it for an offline device, and its urgency.
type PushMessage struct {
	Payload []byte
	TTL     time.Duration
	Urgency PushUrgency
}

// Pusher sends Web Push messages (RFC 8030), encrypted to the subscription
// (RFC 8291, aes128gcm) and signed with the server's VAPID key (RFC 8292),
// implemented by internal/out/webpush. It dials only endpoints whose every
// address is public. A push service that answers 404 or 410 fails with an
// error wrapping ErrPushGone, after which the subscription is deleted; one
// that cannot be reached or answers 429 or 5xx, with one wrapping
// ErrUnavailable; a payload over MaxPushPayload with an *InvalidError.
type Pusher interface {
	Push(ctx context.Context, key PushKey, sub PushSubscription, msg PushMessage) error
}

// ErrPushGone: the push service no longer knows the subscription.
var ErrPushGone = errors.New("the push service no longer knows the subscription")

// NoticeEmail is the last rung of an escalation: a plain-text email to the
// account's own address. Its text was scrubbed of the owner's vault values
// before it got here.
type NoticeEmail struct {
	To      string
	Subject string
	Text    string
}

// NoticeMailer sends the server's own notification emails through the SMTP
// relay the operator configured, implemented by internal/out/noticemail. It
// is not the bot mailbox of the channels, which sends as a bot. A relay that
// cannot be reached, or refuses for now (4xx), fails with an error wrapping
// ErrUnavailable; one that refuses the message for good (5xx) fails with
// another error. SendNotice returns nil once the relay has accepted the
// message, whatever the relay answers after that.
type NoticeMailer interface {
	SendNotice(ctx context.Context, n NoticeEmail) error
}
