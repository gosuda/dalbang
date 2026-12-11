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
	"testing/synctest"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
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

// fakeMailer records every notice email, and refuses each with err once
// failWith set one.
type fakeMailer struct {
	mu sync.Mutex
	// +checklocks:mu
	sent []port.NoticeEmail
	// +checklocks:mu
	err error
}

func (m *fakeMailer) SendNotice(_ context.Context, n port.NoticeEmail) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.err != nil {
		return m.err
	}

	m.sent = append(m.sent, n)

	return nil
}

func (m *fakeMailer) failWith(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.err = err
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

// origin is an account the server made one way, with its password, and
// whether the rule lets the server mail its address: it does when someone
// else named the address.
type origin struct {
	how      string
	p        port.Principal
	password string
	mailed   bool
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

	join := func(how, bound, email string, mailed bool) origin {
		acceptance := acceptanceOf(invite(t, n.app, admin, bound), email)

		sess, err := n.app.AcceptInvite(t.Context(), acceptance)
		if err != nil {
			t.Fatalf("AcceptInvite: %v", err)
		}

		return origin{how, authenticate(t, n.app, sess.AccessToken), acceptance.Password, mailed}
	}

	return []origin{
		{"setup claim", authenticate(t, n.app, admin.AccessToken), claim.Password, true},
		join("invite naming the address", "named@example.com", "named@example.com", true),
		join("open invite", "", "chosen@example.com", false),
	}
}

// raiseCards has each account subscribe to Web Push and its bot raise a
// card, and returns the origin of each bot's account.
func (n *noticed) raiseCards(t *testing.T, accounts []origin) map[port.BotID]origin {
	t.Helper()

	owners := map[port.BotID]origin{}

	for _, o := range accounts {
		subscribe(t, n.app, o.p)

		owners[n.raiseCard(t, o)] = o
	}

	return owners
}

// raiseCard has a new bot of o raise a card from a chat request, and returns
// the bot.
func (n *noticed) raiseCard(t *testing.T, o origin) port.BotID {
	t.Helper()

	bot, err := n.app.CreateBot(t.Context(), o.p, port.BotSettings{Name: "Dal", Model: testModel})
	if err != nil {
		t.Fatalf("%s: CreateBot: %v", o.how, err)
	}

	n.model.Script(model.Calls(sendToBob))

	if _, err := n.app.PostMessage(t.Context(), o.p, bot.ID, port.ChatMessage{Text: "Tell Bob"}); err != nil {
		t.Fatalf("%s: PostMessage: %v", o.how, err)
	}

	synctest.Wait()

	return bot.ID
}

// confirmAddress has o ask for the link and follow it.
func (n *noticed) confirmAddress(t *testing.T, o origin) {
	t.Helper()

	if err := n.app.SendEmailConfirmation(t.Context(), o.p); err != nil {
		t.Fatalf("%s: SendEmailConfirmation: %v", o.how, err)
	}

	sent := n.mailer.emails()

	if _, err := n.app.ConfirmEmail(t.Context(), tokenOf(t, sent[len(sent)-1])); err != nil {
		t.Fatalf("%s: ConfirmEmail: %v", o.how, err)
	}
}

// ladderOf returns the rungs the attention of bot took.
func (n *noticed) ladderOf(t *testing.T, bot port.BotID) []port.AttentionStage {
	t.Helper()

	for _, at := range n.attentions() {
		if at.Bot == bot {
			return stages(n.bots, at.ID)
		}
	}

	t.Fatalf("bot %s raised no attention", bot)

	return nil
}

// wantSentOnlyTo checks that every account got its push and that the emails
// went to the addresses someone else named, and to no other.
func (n *noticed) wantSentOnlyTo(t *testing.T, accounts []origin) {
	t.Helper()

	var want, got []string

	for _, o := range accounts {
		if o.mailed {
			want = append(want, o.p.Account.Email)
		}
	}

	for _, e := range n.mailer.emails() {
		got = append(got, e.To)
	}

	slices.Sort(want)
	slices.Sort(got)

	if !slices.Equal(got, want) {
		t.Errorf("emailed %v, want the addresses someone else named: %v", got, want)
	}

	if p := n.pusher.pushes(); len(p) != len(accounts) {
		t.Errorf("%d pushes, want one for each of the %d accounts", len(p), len(accounts))
	}
}

// wantLadders checks the rungs each attention took: the push, and the email
// only for an address someone else named, so that the ladder of any other
// ends at the push.
func (n *noticed) wantLadders(t *testing.T, owners map[port.BotID]origin) {
	t.Helper()

	for _, at := range n.attentions() {
		o := owners[at.Bot]
		want := []port.AttentionStage{port.StagePushed}

		if o.mailed {
			want = append(want, port.StageEmailed)
		}

		if got := stages(n.bots, at.ID); !slices.Equal(got, want) {
			t.Errorf("%s: the ladder climbed %v, want %v", o.how, got, want)
		}

		if rest := want[len(want)-1]; at.Stage != rest {
			t.Errorf("%s: the attention rests at %s, want %s", o.how, at.Stage, rest)
		}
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
