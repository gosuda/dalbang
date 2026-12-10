package app_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/port"
)

const testOrigin = "https://dalbang.example.org"

// sentPush is one push a fakePusher took.
type sentPush struct {
	sub     port.PushSubscriptionID
	msg     port.PushMessage
	payload port.AttentionPush
}

// fakePusher records every push and answers each subscription as fails
// says, nil by default. onPush, when set, runs as each push arrives. A push
// to a subscription in stalls does not answer, as an endpoint that takes
// the connection and stays silent, until its stall is released or its
// context ends.
type fakePusher struct {
	onPush func(port.AttentionPush)

	mu sync.Mutex
	// +checklocks:mu
	stalls map[port.PushSubscriptionID]chan struct{}
	// +checklocks:mu
	sent []sentPush
	// +checklocks:mu
	fails map[port.PushSubscriptionID]error
}

func (p *fakePusher) Push(ctx context.Context, key port.PushKey, sub port.PushSubscription, msg port.PushMessage) error {
	if _, err := key.Private(); err != nil {
		return err
	}

	var payload port.AttentionPush
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return err
	}

	if p.onPush != nil {
		p.onPush(payload)
	}

	p.mu.Lock()
	stall, stalls := p.stalls[sub.ID]
	p.mu.Unlock()

	if stalls {
		select {
		case <-stall:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.sent = append(p.sent, sentPush{sub: sub.ID, msg: msg, payload: payload})

	return p.fails[sub.ID]
}

func (p *fakePusher) failWith(sub port.PushSubscriptionID, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.fails == nil {
		p.fails = map[port.PushSubscriptionID]error{}
	}

	p.fails[sub] = err
}

// stall makes pushes to sub wait until release.
func (p *fakePusher) stall(sub port.PushSubscriptionID) (release func()) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.stalls == nil {
		p.stalls = map[port.PushSubscriptionID]chan struct{}{}
	}

	ch := make(chan struct{})
	p.stalls[sub] = ch

	return func() { close(ch) }
}

func (p *fakePusher) pushes() []sentPush {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.sent)
}

// fakeMailer records every notice email.
type fakeMailer struct {
	mu sync.Mutex
	// +checklocks:mu
	sent []port.NoticeEmail
}

func (m *fakeMailer) SendNotice(_ context.Context, n port.NoticeEmail) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.sent = append(m.sent, n)

	return nil
}

func (m *fakeMailer) emails() []port.NoticeEmail {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.sent)
}

// noticed is bots whose app escalates by a fakePusher and a fakeMailer and
// whose escalator runs.
type noticed struct {
	*bots
	pusher *fakePusher
	mailer *fakeMailer
}

// newNoticed returns noticed bots whose agent is ag with the fakes as its
// notices. Make it inside a synctest bubble.
func newNoticed(t *testing.T, ag app.Agent) *noticed {
	t.Helper()

	nb := &noticed{pusher: &fakePusher{}, mailer: &fakeMailer{}}
	ag.Notices = nb.notices()
	nb.bots = newBotsOn(t, nil, port.ComputerFunctions, ag)

	if err := nb.app.StartEscalation(t.Context()); err != nil {
		t.Fatalf("StartEscalation: %v", err)
	}

	return nb
}

// notices are the notices of n's app, for another app on its storage.
func (n *noticed) notices() app.Notices {
	return app.Notices{Pusher: n.pusher, Mailer: n.mailer, Origin: testOrigin}
}

// origin is an account the server made one way, and whether the rule lets
// the server mail its address: it does when someone else named the address.
type origin struct {
	how    string
	p      port.Principal
	mailed bool
}

// enroll makes accounts as the server makes them: the admin of the setup
// claim, an account whose invite names its address, and one whose holder of
// an open invite chose it.
func (n *noticed) enroll(t *testing.T) []origin {
	t.Helper()

	claim := claimWith(issue(t, n.app))
	claim.Email = "root@example.com"

	admin, err := n.app.Setup(t.Context(), claim)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	join := func(bound, email string) port.Principal {
		sess, err := n.app.AcceptInvite(t.Context(), acceptanceOf(invite(t, n.app, admin, bound), email))
		if err != nil {
			t.Fatalf("AcceptInvite: %v", err)
		}

		return authenticate(t, n.app, sess.AccessToken)
	}

	return []origin{
		{"setup claim", authenticate(t, n.app, admin.AccessToken), true},
		{"invite naming the address", join("named@example.com", "named@example.com"), true},
		{"open invite", join("", "chosen@example.com"), false},
	}
}

// subscribe subscribes p's session to Web Push with fresh browser keys.
func subscribe(t *testing.T, a *app.App, p port.Principal) port.PushSubscription {
	t.Helper()

	sub, err := a.SubscribePush(t.Context(), p, newSubscriptionInput(t))
	if err != nil {
		t.Fatalf("SubscribePush: %v", err)
	}

	return sub
}

func newSubscriptionInput(t *testing.T) port.PushSubscriptionInput {
	t.Helper()

	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	auth := make([]byte, 16)
	_, _ = rand.Read(auth)

	return port.PushSubscriptionInput{
		Endpoint: "https://push.example.net/s/" + rand.Text(),
		P256DH:   base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(auth),
	}
}

// attentions returns every attention of b's bot, open or ended, as storage
// keeps them, in the order they were raised.
func (b *bots) attentions() []port.Attention {
	b.t.Helper()

	var out []port.Attention

	for _, raised := range payloads[port.AttentionRaised](b.rig, port.KindAttentionRaised) {
		b.read(func(ctx context.Context, tx port.RepoTx) error {
			at, err := tx.Attention(ctx, raised.Attention)
			out = append(out, at)

			return err
		})
	}

	return out
}

// attentionOf returns the one attention of kind b's bot raised.
func (b *bots) attentionOf(kind port.AttentionKind) port.Attention {
	b.t.Helper()

	var of []port.Attention

	for _, at := range b.attentions() {
		if at.Kind == kind {
			of = append(of, at)
		}
	}

	if len(of) != 1 {
		b.t.Fatalf("the bot raised %d attentions of kind %s, want 1", len(of), kind)
	}

	return of[0]
}
