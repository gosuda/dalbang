package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	nethttp "net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/out/egress"
	"gosuda.org/dalbang/internal/out/webpush"
	"gosuda.org/dalbang/internal/port"
)

// The leak oracle of the escalation's two ways out of the server (REVIEW.md,
// the first trust boundary): an answer and a Secure Form request of a bot
// carry a vault value of its owner's, their attentions are pushed through
// the real Web Push client to an in-process push service and emailed, and
// the oracle scans every byte the push service received, the plaintext a
// browser decrypts from it, and every email, for the value in the forms a
// leak takes.

func TestLeakOracle_attentionsNeverCarryVaultValues(t *testing.T) {
	for run := range leakRuns {
		t.Run(fmt.Sprint(run), attentionLeakRun)
	}
}

func attentionLeakRun(t *testing.T) {
	secret := rand.Text()
	service := newPushService(t)
	browser := newLeakBrowser(t)
	mailer := &recordingMailer{}
	m := scripted()

	s := startInProcess(t, t.TempDir(), app.Computers{}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Model = m
		ag.Notices = app.Notices{
			Pusher: service.client(t), Mailer: mailer, Origin: "https://dalbang.example.org",
			Escalation: port.EscalationOptions{PushAfter: 20 * time.Millisecond, EmailAfter: 40 * time.Millisecond},
		}

		return ag, err
	})

	_, ada := s.claim(t)
	c := &leakClient{t: t, base: s.base, token: ada.AccessToken, guest: &echoingGuest{}}
	c.do(nethttp.MethodPost, "/v1/vault/items", map[string]any{
		"name": "API key", "kind": "secure_value", "origins": []string{"https://api.example.com"}, "values": map[string]string{"value": secret},
	}, nethttp.StatusCreated)
	c.do(nethttp.MethodPost, "/v1/push-subscriptions", map[string]any{
		"endpoint": "https://example.com/push/" + rand.Text(),
		"keys":     map[string]string{"p256dh": base64.RawURLEncoding.EncodeToString(browser.key.PublicKey().Bytes()), "auth": base64.RawURLEncoding.EncodeToString(browser.auth)},
	}, nethttp.StatusCreated)

	bot := s.createBot(t, ada)
	m.Script(
		model.Calls(model.Call("call-form", "secure_form", map[string]any{
			"name": "Forum login", "kind": "login", "origins": []string{"https://forum.example.com"}, "reason": "Sign in with " + secret + " as before.",
		})),
		allowReview,
	)

	task := s.post(t, ada, bot, "Sign in to the forum")
	waitFor(t, "the form's push and email", func() bool { return service.count() >= 1 && len(mailer.emails()) >= 1 })
	c.do(nethttp.MethodPost, "/v1/tasks/"+string(task)+"/stop", nil, nethttp.StatusNoContent)

	m.Script(model.Text("Your key is " + secret + ", as you asked."))
	s.post(t, ada, bot, "What was the key?")
	waitFor(t, "the answer's push", func() bool { return service.count() >= 2 })

	plain := service.decrypted(t, browser)
	sinks := map[string][]byte{
		"push requests":   service.raw(),
		"push plaintexts": plain,
		"emails":          mailer.bytes(),
	}

	for name, want := range map[string]string{"push plaintexts": "[secret]", "emails": "[secret]"} {
		if !strings.Contains(string(sinks[name]), want) {
			t.Errorf("the %s hold no %q, so their scan proves nothing:\n%s", name, want, sinks[name])
		}
	}

	for name, sink := range sinks {
		if form, ok := leakIn(sink, []byte(secret)); ok {
			t.Errorf("the %s give a vault value away as %q", name, form)
		}
	}
}

// waitFor polls done for up to a minute.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()

	deadline := time.Now().Add(time.Minute)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("waited a minute for %s", what)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// recordingMailer is the relay's side of the email rung: what the server
// hands its SMTP client.
type recordingMailer struct {
	mu sync.Mutex
	// +checklocks:mu
	sent []port.NoticeEmail
}

func (m *recordingMailer) SendNotice(_ context.Context, n port.NoticeEmail) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.sent = append(m.sent, n)

	return nil
}

func (m *recordingMailer) emails() []port.NoticeEmail {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]port.NoticeEmail(nil), m.sent...)
}

func (m *recordingMailer) bytes() []byte {
	var b bytes.Buffer
	for _, e := range m.emails() {
		fmt.Fprintf(&b, "To: %s\nSubject: %s\n\n%s\n", e.To, e.Subject, e.Text)
	}

	return b.Bytes()
}

// leakBrowser is the user agent of the one subscription.
type leakBrowser struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newLeakBrowser(t *testing.T) leakBrowser {
	t.Helper()

	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	auth := make([]byte, 16)
	_, _ = rand.Read(auth)

	return leakBrowser{key: key, auth: auth}
}

// pushService is an in-process push service behind TLS that keeps every
// request it receives, headers and body.
type pushService struct {
	srv *httptest.Server

	mu sync.Mutex
	// +checklocks:mu
	requests [][]byte
	// +checklocks:mu
	bodies [][]byte
}

func newPushService(t *testing.T) *pushService {
	t.Helper()

	p := &pushService{}
	p.srv = httptest.NewTLSServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		body, _ := io.ReadAll(r.Body)

		var head bytes.Buffer
		_ = r.Header.Write(&head)

		p.mu.Lock()
		p.requests = append(p.requests, append(head.Bytes(), body...))
		p.bodies = append(p.bodies, body)
		p.mu.Unlock()

		w.WriteHeader(nethttp.StatusCreated)
	}))
	t.Cleanup(p.srv.Close)

	return p
}

// client is the server's real Web Push client, whose resolver answers a
// public address and whose network reaches the push service.
func (p *pushService) client(t *testing.T) *webpush.Client {
	t.Helper()

	listener := p.srv.Listener.Addr().String()
	d := egress.New(
		func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("203.0.113.7")}, nil
		},
		func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", listener)
		})

	roots := x509.NewCertPool()
	roots.AddCert(p.srv.Certificate())

	tr := webpush.Transport(d)
	tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}

	c, err := webpush.New(tr, "https://dalbang.example.org")
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func (p *pushService) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return len(p.bodies)
}

func (p *pushService) raw() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()

	return bytes.Join(p.requests, []byte("\n"))
}

// decrypted is the plaintext of every push as b reads it.
func (p *pushService) decrypted(t *testing.T, b leakBrowser) []byte {
	t.Helper()

	p.mu.Lock()
	bodies := append([][]byte(nil), p.bodies...)
	p.mu.Unlock()

	var out [][]byte

	for _, body := range bodies {
		plain, err := openPush(body, b.key, b.auth)
		if err != nil {
			t.Fatalf("the browser could not read a push: %v", err)
		}

		out = append(out, plain)
	}

	return bytes.Join(out, []byte("\n"))
}

// openPush is a browser's reading of one aes128gcm push (RFC 8291 section
// 3.4, RFC 8188 section 2), with HMAC-SHA-256 alone.
func openPush(body []byte, ua *ecdh.PrivateKey, auth []byte) ([]byte, error) {
	if len(body) < 21 || len(body) < 21+int(body[20]) {
		return nil, errors.New("shorter than its header")
	}

	salt, keyid, record := body[:16], body[21:21+int(body[20])], body[21+int(body[20]):]

	gcm, nonce, err := pushCipher(ua, auth, salt, keyid)
	if err != nil {
		return nil, err
	}

	plain, err := gcm.Open(nil, nonce, record, nil)
	if err != nil {
		return nil, err
	}

	plain = bytes.TrimRight(plain, "\x00")
	if len(plain) == 0 || plain[len(plain)-1] != 2 {
		return nil, errors.New("no padding delimiter")
	}

	return plain[:len(plain)-1], nil
}

// pushCipher derives the content key and nonce of a push to ua from the
// sender's key keyid, auth and salt.
func pushCipher(ua *ecdh.PrivateKey, auth, salt, keyid []byte) (cipher.AEAD, []byte, error) {
	as, err := ecdh.P256().NewPublicKey(keyid)
	if err != nil {
		return nil, nil, err
	}

	shared, err := ua.ECDH(as)
	if err != nil {
		return nil, nil, err
	}

	mac := func(key []byte, parts ...[]byte) []byte {
		h := hmac.New(sha256.New, key)
		for _, part := range parts {
			h.Write(part)
		}

		return h.Sum(nil)
	}

	one := []byte{1}
	prk := mac(salt, mac(mac(auth, shared), []byte("WebPush: info\x00"), ua.PublicKey().Bytes(), keyid, one))

	block, err := aes.NewCipher(mac(prk, []byte("Content-Encoding: aes128gcm\x00"), one)[:16])
	if err != nil {
		return nil, nil, err
	}

	gcm, err := cipher.NewGCM(block)

	return gcm, mac(prk, []byte("Content-Encoding: nonce\x00"), one)[:12], err
}
