package port_test

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestPushKey_public: the application server key is the uncompressed P-256
// point of the private key, unpadded base64url, as PushManager.subscribe
// takes it; the oracle is the point's bytes at the end of the key's X.509
// SubjectPublicKeyInfo.
func TestPushKey_public(t *testing.T) {
	k, err := port.NewPushKey()
	if err != nil {
		t.Fatal(err)
	}

	parsed, err := x509.ParsePKCS8PrivateKey(k.PKCS8)
	if err != nil {
		t.Fatal(err)
	}

	spki, err := x509.MarshalPKIXPublicKey(parsed.(*ecdsa.PrivateKey).Public())
	if err != nil {
		t.Fatal(err)
	}

	got, err := k.Public()
	if err != nil {
		t.Fatal(err)
	}

	if want := base64.RawURLEncoding.EncodeToString(spki[len(spki)-65:]); got != want {
		t.Errorf("public key = %q, want %q", got, want)
	}
}

// TestPushKey_private: only an ECDSA P-256 key is a VAPID key.
func TestPushKey_private(t *testing.T) {
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	for name, key := range map[string]any{"P-384": p384, "Ed25519": edKey} {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := (port.PushKey{PKCS8: der}).Private(); err == nil {
			t.Errorf("a %s key passes as a VAPID key", name)
		}
	}
}

// browserSubscription returns a subscription as a browser's toJSON gives
// it.
func browserSubscription(t *testing.T) port.PushSubscriptionInput {
	t.Helper()

	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}

	return port.PushSubscriptionInput{
		Endpoint: "https://fcm.googleapis.com/fcm/send/abc:def",
		P256DH:   base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(auth),
	}
}

// TestPushSubscriptionInput_validate: an https endpoint with a host, a
// point on P-256 and a 16-byte secret; anything else names its field.
func TestPushSubscriptionInput_validate(t *testing.T) {
	ok := browserSubscription(t)
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}

	offCurve := make([]byte, 65)
	offCurve[0] = 4

	cases := []struct {
		field string
		spoil func(*port.PushSubscriptionInput)
	}{
		{"endpoint", func(in *port.PushSubscriptionInput) { in.Endpoint = "http://push.example.com/x" }},
		{"endpoint", func(in *port.PushSubscriptionInput) { in.Endpoint = "https://user@push.example.com/x" }},
		{"endpoint", func(in *port.PushSubscriptionInput) {
			in.Endpoint = "https://push.example.com/" + strings.Repeat("x", 2048)
		}},
		{"endpoint", func(in *port.PushSubscriptionInput) { in.Endpoint = "https:///x" }},
		{"keys.p256dh", func(in *port.PushSubscriptionInput) { in.P256DH = base64.RawURLEncoding.EncodeToString(offCurve) }},
		{"keys.p256dh", func(in *port.PushSubscriptionInput) { in.P256DH += "=" }},
		{"keys.auth", func(in *port.PushSubscriptionInput) { in.Auth = base64.RawURLEncoding.EncodeToString(make([]byte, 15)) }},
	}
	for i, c := range cases {
		in := ok
		c.spoil(&in)

		if inv, isInvalid := errors.AsType[*port.InvalidError](in.Validate()); !isInvalid || inv.Field != c.field {
			t.Errorf("case %d: %v, want an *InvalidError for %s", i, in.Validate(), c.field)
		}

		if _, err := in.Subscription("push-1", "ses-1", time.Now()); err == nil {
			t.Errorf("case %d: Subscription accepts what Validate refuses", i)
		}
	}
}

// TestPushSubscriptionInput_subscription: the keys arrive decoded, and the
// subscription passes Check.
func TestPushSubscriptionInput_subscription(t *testing.T) {
	in := browserSubscription(t)

	s, err := in.Subscription("push-1", "ses-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}

	if base64.RawURLEncoding.EncodeToString(s.P256DH) != in.P256DH || base64.RawURLEncoding.EncodeToString(s.Auth) != in.Auth {
		t.Error("the keys do not decode to what the browser sent")
	}

	if err := s.Check(); err != nil {
		t.Errorf("Check: %v", err)
	}

	s.Session = ""
	if s.Check() == nil {
		t.Error("a subscription without its session passes Check")
	}
}
