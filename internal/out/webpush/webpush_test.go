package webpush_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/out/webpush"
	"gosuda.org/dalbang/internal/port"
)

const subject = "https://dalbang.example.org"

// publicAddr is what the test resolver answers: a public address, which the
// test network then connects to the in-process push service.
var publicAddr = netip.MustParseAddr("203.0.113.7")

// browser is the user agent side of one subscription: the keys it made and
// gave the server.
type browser struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newBrowser(t *testing.T) browser {
	t.Helper()

	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	auth := make([]byte, 16)
	_, _ = rand.Read(auth)

	return browser{key: key, auth: auth}
}

// received is one request the push service took.
type received struct {
	path   string
	header http.Header
	body   []byte
}

// pushService is an in-process push service behind TLS that records what
// it receives and answers with status.
type pushService struct {
	srv *httptest.Server
	// open counts the connections the client holds open to it.
	open atomic.Int64

	mu sync.Mutex
	// +checklocks:mu
	status int
	// +checklocks:mu
	got []received
}

func newPushService(t *testing.T) *pushService {
	t.Helper()

	p := &pushService{status: http.StatusCreated}
	p.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		p.mu.Lock()
		p.got = append(p.got, received{path: r.URL.Path, header: r.Header.Clone(), body: body})
		status := p.status
		p.mu.Unlock()

		w.WriteHeader(status)
	}))
	p.srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			p.open.Add(1)
		case http.StateClosed, http.StateHijacked:
			p.open.Add(-1)
		default:
		}
	}
	p.srv.StartTLS()
	t.Cleanup(p.srv.Close)

	return p
}

func (p *pushService) answer(status int) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.status = status
}

func (p *pushService) requests() []received {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]received(nil), p.got...)
}

// client returns a webpush client whose resolver answers resolveTo for
// every name and whose network reaches the push service, trusting its
// certificate.
func (p *pushService) client(t *testing.T, resolveTo netip.Addr) *webpush.Client {
	t.Helper()

	listener := p.srv.Listener.Addr().String()
	d := egress.New(
		func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{resolveTo}, nil },
		func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", listener)
		})

	roots := x509.NewCertPool()
	roots.AddCert(p.srv.Certificate())

	tr := webpush.Transport(d)
	tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}

	c, err := webpush.New(tr, subject)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return c
}

func newKey(t *testing.T) port.PushKey {
	t.Helper()

	k, err := port.NewPushKey()
	if err != nil {
		t.Fatalf("NewPushKey: %v", err)
	}

	return k
}

// subscription returns b's subscription at the push service's test host,
// example.com, which its certificate names.
func subscription(b browser) port.PushSubscription {
	return port.PushSubscription{
		ID: "sub-1", Session: "session-1", Endpoint: "https://example.com/push/" + rand.Text(),
		P256DH: b.key.PublicKey().Bytes(), Auth: b.auth, CreatedAt: time.Now(),
	}
}

func message(payload string) port.PushMessage {
	return port.PushMessage{Payload: []byte(payload), TTL: 30 * time.Minute, Urgency: port.PushUrgencyHigh}
}

func TestPush_deliversWhatTheBrowserDecrypts(t *testing.T) {
	p := newPushService(t)
	b := newBrowser(t)
	key := newKey(t)
	sub := subscription(b)
	payload := `{"title":"Scout needs your approval: 보내기"}`

	if err := p.client(t, publicAddr).Push(t.Context(), key, sub, message(payload)); err != nil {
		t.Fatalf("Push: %v", err)
	}

	got := p.requests()
	if len(got) != 1 {
		t.Fatalf("the push service took %d requests, want 1", len(got))
	}

	r := got[0]
	if !strings.HasSuffix(sub.Endpoint, r.path) {
		t.Errorf("posted to %s, want the endpoint's path", r.path)
	}

	for name, want := range map[string]string{"Content-Encoding": "aes128gcm", "TTL": "1800", "Urgency": "high"} {
		if v := r.header.Get(name); v != want {
			t.Errorf("header %s is %q, want %q", name, v, want)
		}
	}

	checkVAPID(t, r.header.Get("Authorization"), key, "https://example.com")

	plain, err := decrypt(r.body, b.key, b.auth)
	if err != nil {
		t.Fatalf("decrypt the push: %v", err)
	}

	if string(plain) != payload {
		t.Errorf("the browser read %q, want %q", plain, payload)
	}
}

// TestPush_keepsBoundedIdleConnections: pushes to more push service hosts
// than a Client keeps idle connections for leave no more than that many
// open, however long the hosts would keep them.
func TestPush_keepsBoundedIdleConnections(t *testing.T) {
	p := newPushService(t)
	b := newBrowser(t)
	c := p.client(t, publicAddr)
	key := newKey(t)

	for port := range webpush.MaxIdleConns + 8 {
		sub := subscription(b)
		sub.Endpoint = fmt.Sprintf("https://example.com:%d/push/%s", 1024+port, rand.Text())

		if err := c.Push(t.Context(), key, sub, message("{}")); err != nil {
			t.Fatalf("Push: %v", err)
		}
	}

	deadline := time.Now().Add(5 * time.Second)
	for p.open.Load() > webpush.MaxIdleConns && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	if open := p.open.Load(); open > webpush.MaxIdleConns {
		t.Errorf("%d connections stay open after the pushes, want at most %d", open, webpush.MaxIdleConns)
	}
}

func TestPush_freshKeyAndSaltEachTime(t *testing.T) {
	p := newPushService(t)
	b := newBrowser(t)
	c := p.client(t, publicAddr)
	key, sub := newKey(t), subscription(b)

	for range 2 {
		if err := c.Push(t.Context(), key, sub, message("same")); err != nil {
			t.Fatalf("Push: %v", err)
		}
	}

	got := p.requests()
	if bytes.Equal(got[0].body[:86], got[1].body[:86]) {
		t.Error("two pushes share a salt and ephemeral key")
	}
}

func TestPush_largestPayloadFitsOneRecord(t *testing.T) {
	p := newPushService(t)
	b := newBrowser(t)
	c := p.client(t, publicAddr)
	key, sub := newKey(t), subscription(b)
	largest := strings.Repeat("가", port.MaxPushPayload/3) + strings.Repeat("a", port.MaxPushPayload%3)

	if err := c.Push(t.Context(), key, sub, message(largest)); err != nil {
		t.Fatalf("Push of %d bytes: %v", len(largest), err)
	}

	body := p.requests()[0].body
	if len(body) > 4096 {
		t.Errorf("the body is %d bytes, over the 4096 a push service must carry", len(body))
	}

	if plain, err := decrypt(body, b.key, b.auth); err != nil || string(plain) != largest {
		t.Errorf("the browser could not read the largest payload back: %v", err)
	}

	err := c.Push(t.Context(), key, sub, message(largest+"a"))
	if !errors.As(err, new(*port.InvalidError)) {
		t.Errorf("Push of %d bytes: %v, want an *InvalidError", len(largest)+1, err)
	}

	if n := len(p.requests()); n != 1 {
		t.Errorf("the push service took %d requests, want only the one that fit", n)
	}
}

func TestPush_readsThePushServicesAnswer(t *testing.T) {
	cases := []struct {
		status int
		want   error
	}{
		{http.StatusNotFound, port.ErrPushGone},
		{http.StatusGone, port.ErrPushGone},
		{http.StatusTooManyRequests, port.ErrUnavailable},
		{http.StatusServiceUnavailable, port.ErrUnavailable},
		{http.StatusBadGateway, port.ErrUnavailable},
	}

	p := newPushService(t)
	b := newBrowser(t)
	c := p.client(t, publicAddr)
	key, sub := newKey(t), subscription(b)

	for _, tc := range cases {
		p.answer(tc.status)

		if err := c.Push(t.Context(), key, sub, message("x")); !errors.Is(err, tc.want) {
			t.Errorf("status %d: %v, want %v", tc.status, err, tc.want)
		}
	}

	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusRequestEntityTooLarge, http.StatusFound} {
		p.answer(status)

		err := c.Push(t.Context(), key, sub, message("x"))
		if err == nil || errors.Is(err, port.ErrPushGone) || errors.Is(err, port.ErrUnavailable) {
			t.Errorf("status %d: %v, want a refusal that is neither gone nor unavailable", status, err)
		}
	}
}

func TestPush_privateAddressRefusedBeforeAnyConnection(t *testing.T) {
	b := newBrowser(t)
	d := egress.New(
		func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.7")}, nil
		},
		func(context.Context, netip.AddrPort) (net.Conn, error) {
			t.Error("the client dialled a push service at a private address")

			return nil, errors.New("refused by the test")
		})

	c, err := webpush.New(webpush.Transport(d), subject)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	err = c.Push(t.Context(), newKey(t), subscription(b), message("x"))
	if !errors.Is(err, egress.ErrRefused) || errors.Is(err, port.ErrUnavailable) || errors.Is(err, port.ErrPushGone) {
		t.Errorf("Push to a private address: %v, want a refusal", err)
	}
}

func TestNew_refusesASubjectThatIsNoHTTPSOrigin(t *testing.T) {
	for _, s := range []string{"", "http://dalbang.example.org", "https://dalbang.example.org/", "mailto:ops@example.org", "https://"} {
		if _, err := webpush.New(http.DefaultTransport, s); err == nil {
			t.Errorf("New(%q) succeeded", s)
		}
	}
}

// checkVAPID verifies auth as a push service does (RFC 8292): the vapid
// scheme with t and k, k the server's key, and an ES256 JWT signed by it
// whose "aud" is audience, whose "exp" lies within 24 hours, and whose
// "sub" is the server's https origin.
func checkVAPID(t *testing.T, auth string, key port.PushKey, audience string) {
	t.Helper()

	token, k := vapidParams(t, auth)

	if want, _ := key.Public(); k != want {
		t.Errorf("k is %q, want the server's public key %q", k, want)
	}

	var claims struct {
		Aud string
		Exp int64
		Sub string
	}

	verifyES256(t, token, k, &claims)

	now := time.Now()
	exp := time.Unix(claims.Exp, 0)

	if claims.Aud != audience || claims.Sub != subject || !exp.After(now) || exp.After(now.Add(24*time.Hour)) {
		t.Errorf("claims %+v, want aud %s, sub %s and an exp within 24 hours of %v", claims, audience, subject, now)
	}
}

// vapidParams returns the t and k of a vapid Authorization header.
func vapidParams(t *testing.T, auth string) (token, k string) {
	t.Helper()

	params, ok := strings.CutPrefix(auth, "vapid ")
	if !ok {
		t.Fatalf("Authorization %q is not of the vapid scheme", auth)
	}

	for p := range strings.SplitSeq(params, ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(p), "=")
		switch name {
		case "t":
			token = value
		case "k":
			k = value
		}
	}

	return token, k
}

// verifyES256 checks that token is a JWT of typ JWT and alg ES256 signed,
// as R and S of 32 bytes each (RFC 7518 section 3.4), by the uncompressed
// P-256 point k, and decodes its claims into claims.
func verifyES256(t *testing.T, token, k string, claims any) {
	t.Helper()

	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), mustB64(t, k))
	if err != nil {
		t.Fatalf("k is no P-256 point: %v", err)
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("the token has %d parts, want 3", len(parts))
	}

	var header struct{ Typ, Alg string }

	decodeJSON(t, parts[0], &header)
	decodeJSON(t, parts[1], claims)

	if header.Alg != "ES256" || header.Typ != "JWT" {
		t.Errorf("the token's header is %+v, want typ JWT and alg ES256", header)
	}

	sig := mustB64(t, parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))

	if len(sig) != 64 || !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Errorf("the %d-byte signature does not verify under k as R and S", len(sig))
	}
}

func decodeJSON(t *testing.T, part string, v any) {
	t.Helper()

	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err == nil {
		err = json.Unmarshal(raw, v)
	}

	if err != nil {
		t.Fatalf("decode %q: %v", part, err)
	}
}

// decrypt is the receiving side of RFC 8291, written apart from the
// package with HMAC-SHA-256 alone as RFC 8291 section 3.4 spells out: it
// reads the aes128gcm header of RFC 8188 section 2.1, derives the key and
// nonce, opens the one record and strips its padding.
func decrypt(body []byte, ua *ecdh.PrivateKey, auth []byte) ([]byte, error) {
	salt, keyid, record, err := splitRecord(body)
	if err != nil {
		return nil, err
	}

	as, err := ecdh.P256().NewPublicKey(keyid)
	if err != nil {
		return nil, err
	}

	shared, err := ua.ECDH(as)
	if err != nil {
		return nil, err
	}

	one := []byte{1}
	ikm := mac(mac(auth, shared), []byte("WebPush: info\x00"), ua.PublicKey().Bytes(), keyid, one)
	prk := mac(salt, ikm)

	block, err := aes.NewCipher(mac(prk, []byte("Content-Encoding: aes128gcm\x00"), one)[:16])
	if err != nil {
		return nil, err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	plain, err := gcm.Open(nil, mac(prk, []byte("Content-Encoding: nonce\x00"), one)[:12], record, nil)
	if err != nil {
		return nil, err
	}

	plain = bytes.TrimRight(plain, "\x00")
	if len(plain) == 0 || plain[len(plain)-1] != 2 {
		return nil, errors.New("the record does not end in the last record's padding delimiter")
	}

	return plain[:len(plain)-1], nil
}

// splitRecord reads the aes128gcm header: the salt, the record size, which
// must cover the one record, and the key ID.
func splitRecord(body []byte) (salt, keyid, record []byte, err error) {
	if len(body) < 21 || len(body) < 21+int(body[20]) {
		return nil, nil, nil, errors.New("shorter than the aes128gcm header")
	}

	idlen := int(body[20])
	if rs := binary.BigEndian.Uint32(body[16:20]); int(rs) < len(body)-21-idlen {
		return nil, nil, nil, errors.New("the record does not fit its declared size")
	}

	return body[:16], body[21 : 21+idlen], body[21+idlen:], nil
}

func mac(key []byte, parts ...[]byte) []byte {
	h := hmac.New(sha256.New, key)
	for _, p := range parts {
		h.Write(p)
	}

	return h.Sum(nil)
}

func TestDecrypt_readsTheRFC8291Example(t *testing.T) {
	ua, err := ecdh.P256().NewPrivateKey(mustB64(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	if err != nil {
		t.Fatalf("NewPrivateKey: %v", err)
	}

	body := mustB64(t, "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_"+
		"yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")

	plain, err := decrypt(body, ua, mustB64(t, "BTBZMqHH6r4Tts7J_aSIgg"))
	if err != nil || string(plain) != "When I grow up, I want to be a watermelon" {
		t.Errorf("the test's decoder read %q (%v) from the RFC's example", plain, err)
	}
}

func mustB64(t *testing.T, s string) []byte {
	t.Helper()

	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}

	return b
}
