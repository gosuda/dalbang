// Package channels holds in-process fakes of the channel and meeting
// ports for tests: each keeps every call it got, with the credentials it
// was sent apart from what it carried, so a test can check that a token
// went only where it signs in, and each fails as a test tells it to.
package channels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

// Sent is one message a fake service was asked to send: the credential it
// was signed in with, where it went and what it said.
type Sent struct {
	Credential string
	To         port.ChannelAddress
	Text       string
}

func reveal(s port.Secret) string {
	var v string

	_ = s.Use(func(b []byte) error {
		v = string(b)

		return nil
	})

	return v
}

// Slack is a port.Slack of one workspace whose tokens a test sets. Its
// Socket Mode connection delivers what Deliver hands it.
type Slack struct {
	// AppToken and BotToken are the tokens it accepts.
	AppToken, BotToken string

	inbox chan delivery

	mu sync.Mutex
	// +checklocks:mu
	down error
	// broken closes when Fail breaks the connections open.
	//
	// +checklocks:mu
	broken chan struct{}
	// held, while set, keeps CheckSlack waiting until it closes.
	//
	// +checklocks:mu
	held chan struct{}
	// +checklocks:mu
	connections int
	// +checklocks:mu
	checks int
	// +checklocks:mu
	posts []Sent
}

type delivery struct {
	in     port.ChannelInbound
	result chan error
}

var _ port.Slack = (*Slack)(nil)

// NewSlack returns a Slack that accepts appToken and botToken.
func NewSlack(appToken, botToken string) *Slack {
	return &Slack{AppToken: appToken, BotToken: botToken, inbox: make(chan delivery), broken: make(chan struct{})}
}

// Fail makes every call fail with err until Fail(nil), and breaks the
// connections open, so none opens again while it fails.
func (s *Slack) Fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.down = err

	if err != nil {
		close(s.broken)
		s.broken = make(chan struct{})
	}
}

// Hold keeps every CheckSlack waiting, as a slow Slack would, until
// Release or the end of its context.
func (s *Slack) Hold() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.held = make(chan struct{})
}

// Release lets the CheckSlack calls that Hold keeps go on.
func (s *Slack) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()

	close(s.held)
	s.held = nil
}

// Checks returns how many times CheckSlack was called.
func (s *Slack) Checks() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.checks
}

// Connections returns how many Socket Mode connections opened.
func (s *Slack) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.connections
}

func (s *Slack) signIn(t port.SlackTokens) error {
	s.mu.Lock()
	down := s.down
	s.mu.Unlock()

	switch {
	case down != nil:
		return down
	case reveal(t.App) != s.AppToken || reveal(t.Bot) != s.BotToken:
		return fmt.Errorf("invalid_auth: %w", port.ErrChannelCredentials)
	default:
		return nil
	}
}

func (s *Slack) CheckSlack(ctx context.Context, t port.SlackTokens) error {
	s.mu.Lock()
	held := s.held
	s.checks++
	s.mu.Unlock()

	if held != nil {
		select {
		case <-held:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}

	return s.signIn(t)
}

// ListenSlack hands deliver each message Deliver gets, until ctx ends. A
// connection Fail breaks is opened again a second later, and status hears
// each that opens or fails to.
func (s *Slack) ListenSlack(ctx context.Context, t port.SlackTokens, status func(context.Context, error), deliver func(context.Context, port.ChannelInbound) error) error {
	for {
		broken, err := s.open(t)

		switch {
		case errors.Is(err, port.ErrChannelCredentials):
			return err
		case err != nil:
			status(ctx, err)

			if err := pause(ctx, time.Second); err != nil {
				return err
			}

			continue
		}

		status(ctx, nil)

		if err := s.hold(ctx, broken, deliver); err != nil {
			return err
		}
	}
}

// open opens a connection with t, and returns what closes when Fail
// breaks it.
func (s *Slack) open(t port.SlackTokens) (<-chan struct{}, error) {
	if err := s.signIn(t); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.connections++

	return s.broken, nil
}

// hold delivers on a connection until it breaks, returning nil, or ctx
// ends.
func (s *Slack) hold(ctx context.Context, broken <-chan struct{}, deliver func(context.Context, port.ChannelInbound) error) error {
	for {
		select {
		case d := <-s.inbox:
			if err := d.answer(ctx, deliver); err != nil {
				return err
			}
		case <-broken:
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

func pause(ctx context.Context, d time.Duration) error {
	wait := time.NewTimer(d)
	defer wait.Stop()

	select {
	case <-wait.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// answer hands d to deliver and its result back to Deliver.
func (d delivery) answer(ctx context.Context, deliver func(context.Context, port.ChannelInbound) error) error {
	select {
	case d.result <- deliver(ctx, d.in):
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Deliver posts in to the app's bot user and returns what the listener's
// deliver answered, which Slack takes as the acknowledgement.
func (s *Slack) Deliver(ctx context.Context, in port.ChannelInbound) error {
	d := delivery{in: in, result: make(chan error, 1)}

	select {
	case s.inbox <- d:
	case <-ctx.Done():
		return context.Cause(ctx)
	}

	select {
	case err := <-d.result:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (s *Slack) PostSlack(_ context.Context, t port.SlackTokens, to port.ChannelAddress, text string) error {
	if err := s.signIn(t); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.posts = append(s.posts, Sent{Credential: reveal(t.Bot), To: to, Text: text})

	return nil
}

// Posts returns every message posted, in order.
func (s *Slack) Posts() []Sent {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.posts)
}

// Activity is the body the fake Bot Framework posts: a message activity
// when Text is set.
type Activity struct {
	ID           string `json:"id"`
	From         string `json:"from"`
	Text         string `json:"text"`
	Conversation string `json:"conversation"`
	ServiceURL   string `json:"serviceUrl"`
}

// BotFramework is a port.BotFramework that signs activities with one bearer
// token and accepts one client secret.
type BotFramework struct {
	// Token is the only bearer token ReadActivity accepts, for AppID.
	Token, AppID, Secret string

	mu sync.Mutex
	// +checklocks:mu
	sent []Sent
}

var _ port.BotFramework = (*BotFramework)(nil)

func (b *BotFramework) ReadActivity(_ context.Context, appID, authorization string, body []byte) (port.ChannelInbound, bool, error) {
	if appID != b.AppID || authorization != "Bearer "+b.Token {
		return port.ChannelInbound{}, false, port.ErrUnauthenticated
	}

	var a Activity
	if err := json.Unmarshal(body, &a); err != nil {
		return port.ChannelInbound{}, false, &port.InvalidError{Field: "body", Reason: "must be an activity"}
	}

	if a.Text == "" {
		return port.ChannelInbound{}, false, nil
	}

	return port.ChannelInbound{
		ExternalID: a.ID, From: port.UntrustedText(a.From), Text: port.UntrustedText(a.Text),
		ReplyTo: port.ChannelAddress{Conversation: a.Conversation, Thread: a.ID, ServiceURL: a.ServiceURL}, ReceivedAt: time.Now(),
	}, true, nil
}

func (b *BotFramework) signIn(app port.TeamsApp) error {
	if app.AppID != b.AppID || reveal(app.Secret) != b.Secret {
		return fmt.Errorf("AADSTS7000215: %w", port.ErrChannelCredentials)
	}

	return nil
}

func (b *BotFramework) CheckTeams(_ context.Context, app port.TeamsApp) error { return b.signIn(app) }

func (b *BotFramework) SendTeams(_ context.Context, app port.TeamsApp, to port.ChannelAddress, text string) error {
	if err := b.signIn(app); err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.sent = append(b.sent, Sent{Credential: reveal(app.Secret), To: to, Text: text})

	return nil
}

// Sent returns every reply sent, in order.
func (b *BotFramework) Sent() []Sent {
	b.mu.Lock()
	defer b.mu.Unlock()

	return slices.Clone(b.sent)
}

// SMTP is a port.MailSender with one login.
type SMTP struct {
	Username, Password string

	mu sync.Mutex
	// +checklocks:mu
	mails []Mail
}

// Mail is one mail sent, with the password it was sent with.
type Mail struct {
	Password string
	port.OutgoingMail
}

var _ port.MailSender = (*SMTP)(nil)

func (s *SMTP) signIn(l port.SMTPLogin) error {
	if l.Username != s.Username || reveal(l.Password) != s.Password {
		return fmt.Errorf("535 5.7.8: %w", port.ErrChannelCredentials)
	}

	return nil
}

func (s *SMTP) CheckSMTP(_ context.Context, l port.SMTPLogin) error { return s.signIn(l) }

func (s *SMTP) SendMail(_ context.Context, l port.SMTPLogin, m port.OutgoingMail) error {
	if err := s.signIn(l); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.mails = append(s.mails, Mail{Password: reveal(l.Password), OutgoingMail: m})

	return nil
}

// Mails returns every mail sent, in order.
func (s *SMTP) Mails() []Mail {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.mails)
}

// X is a port.X whose timeline of mentions a test fills. Post IDs are
// decimal and grow, as X's do.
type X struct {
	mu sync.Mutex
	// +checklocks:mu
	posts []port.XMention
	// +checklocks:mu
	replies []Sent
	// +checklocks:mu
	users map[string]port.XUser
	// +checklocks:mu
	verifiers map[string]string
	// +checklocks:mu
	down error
	// +checklocks:mu
	reads []string
}

var _ port.X = (*X)(nil)

// NewX returns an X with an empty timeline, whose timeline starts at 1000.
func NewX() *X {
	return &X{users: map[string]port.XUser{}, verifiers: map[string]string{}, posts: []port.XMention{{PostID: "1000"}}}
}

// Mention adds a post by author, X user authorID, to the timeline and
// returns its ID.
func (x *X) Mention(authorID, author, text string) string {
	x.mu.Lock()
	defer x.mu.Unlock()

	id := strconv.Itoa(1000 + len(x.posts))
	x.posts = append(x.posts, port.XMention{PostID: id, AuthorID: authorID, Author: port.UntrustedText(author), Text: port.UntrustedText(text)})

	return id
}

// Fail makes every read fail with err until Fail(nil).
func (x *X) Fail(err error) {
	x.mu.Lock()
	defer x.mu.Unlock()

	x.down = err
}

func (x *X) XMentions(_ context.Context, sinceID string) (port.XMentions, error) {
	x.mu.Lock()
	defer x.mu.Unlock()

	x.reads = append(x.reads, sinceID)
	if x.down != nil {
		return port.XMentions{}, x.down
	}

	got := port.XMentions{Newest: x.posts[len(x.posts)-1].PostID}
	if sinceID == "" {
		return got, nil
	}

	since, err := strconv.Atoi(sinceID)
	if err != nil {
		return port.XMentions{}, &port.InvalidError{Field: "since_id", Reason: "must be a post ID"}
	}

	for _, p := range x.posts[1:] {
		if id, _ := strconv.Atoi(p.PostID); id > since {
			got.Posts = append(got.Posts, p)
		}
	}

	return got, nil
}

// Reads returns the since_id of every read, in order.
func (x *X) Reads() []string {
	x.mu.Lock()
	defer x.mu.Unlock()

	return slices.Clone(x.reads)
}

func (x *X) ReplyX(_ context.Context, postID, text string) error {
	x.mu.Lock()
	defer x.mu.Unlock()

	if x.down != nil {
		return x.down
	}

	x.replies = append(x.replies, Sent{To: port.ChannelAddress{Conversation: postID}, Text: text})

	return nil
}

// Replies returns every reply posted, in order.
func (x *X) Replies() []Sent {
	x.mu.Lock()
	defer x.mu.Unlock()

	return slices.Clone(x.replies)
}

// SignIn makes code, once, sign in as user.
func (x *X) SignIn(code string, user port.XUser) {
	x.mu.Lock()
	defer x.mu.Unlock()

	x.users[code] = user
}

// XSignInURL returns a URL of the fake's own sign-in page that carries
// every parameter.
func (*X) XSignInURL(state, challenge, redirectURI string) string {
	q := url.Values{"state": {state}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "redirect_uri": {redirectURI}}

	return "https://x.test/i/oauth2/authorize?" + q.Encode()
}

func (x *X) XLinkedUser(_ context.Context, code, verifier, _ string) (port.XUser, error) {
	x.mu.Lock()
	defer x.mu.Unlock()

	user, ok := x.users[code]
	if !ok {
		return port.XUser{}, fmt.Errorf("invalid_grant: %w", port.ErrForbidden)
	}

	delete(x.users, code)
	x.verifiers[code] = verifier

	return user, nil
}

// Verifier returns the PKCE verifier sent with code.
func (x *X) Verifier(code string) string {
	x.mu.Lock()
	defer x.mu.Unlock()

	return x.verifiers[code]
}

// Folder is a port.Mail of one folder, which a test fills, and whose
// UIDVALIDITY never changes.
type Folder struct {
	mu sync.Mutex
	// +checklocks:mu
	messages []port.MailMessage
	// +checklocks:mu
	last uint32
}

var _ port.Mail = (*Folder)(nil)

// mailValidity is the folder's UIDVALIDITY.
const mailValidity = 7

// Deliver adds a message to the folder.
func (m *Folder) Deliver(msg port.MailMessage) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.last++
	msg.UID = m.last
	m.messages = append(m.messages, msg)
}

// ReadMail answers as the port says: a zero or stale mark gets the
// folder's mark and no message.
func (m *Folder) ReadMail(_ context.Context, q port.MailQuery) (port.MailBatch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if q.After.Validity != mailValidity {
		return port.MailBatch{Mark: port.MailMark{Validity: mailValidity, UID: m.last}}, nil
	}

	batch := port.MailBatch{Mark: q.After}
	for _, msg := range m.messages {
		if msg.UID > q.After.UID && len(batch.Messages) < q.Max {
			batch.Messages = append(batch.Messages, msg)
			batch.Mark.UID = msg.UID
		}
	}

	return batch, nil
}

// Meetings is a port.MeetingDialer of one browser, which every meeting
// lets in.
type Meetings struct {
	// Tab is the tab of the browser the meeting is in, which Captions
	// reports. Set it before the first use.
	Tab port.TabID

	mu sync.Mutex
	// +checklocks:mu
	joined []Join
	// +checklocks:mu
	captions []port.Caption
	// +checklocks:mu
	in bool
	// +checklocks:mu
	open int
	// held, while set, keeps every JoinMeeting waiting until it closes.
	//
	// +checklocks:mu
	held chan struct{}
}

// Join is one meeting joined: its URL and the name it joined as.
type Join struct{ URL, Name string }

var _ port.MeetingDialer = (*Meetings)(nil)

// ErrNotJoined fails a read or a leave outside a meeting, as the browser
// does.
var ErrNotJoined = fmt.Errorf("the browser is in no meeting: %w", port.ErrNotFound)

// Hold keeps every JoinMeeting waiting, as a meeting page that loads
// slowly would, until Release or the end of its context.
func (m *Meetings) Hold() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.held = make(chan struct{})
}

// Release lets the joins that Hold keeps go on.
func (m *Meetings) Release() {
	m.mu.Lock()
	defer m.mu.Unlock()

	close(m.held)
	m.held = nil
}

// Say adds a caption line.
func (m *Meetings) Say(speaker, text string) {
	m.SayLine(port.Caption{Speaker: port.UntrustedText(speaker), Text: port.UntrustedText(text)})
}

// SayLine adds line as a caption line, numbered next, as a read of the
// browser gives it, cut flags included.
func (m *Meetings) SayLine(line port.Caption) {
	m.mu.Lock()
	defer m.mu.Unlock()

	line.Seq = len(m.captions) + 1
	m.captions = append(m.captions, line)
}

// Joined returns every join, in order.
func (m *Meetings) Joined() []Join {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.joined)
}

// In reports whether the browser is in a meeting, and how many connections
// are open.
func (m *Meetings) In() (bool, int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.in, m.open
}

func (m *Meetings) DialMeeting(context.Context, port.GuestDialer) (port.Meeting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.open++

	return &meeting{m: m}, nil
}

type meeting struct{ m *Meetings }

// JoinMeeting refuses a browser in a meeting already. As the browser
// does, it looks before it opens the meeting and marks the browser in it
// only once the page has loaded, so two joins that both look first both
// join.
func (c *meeting) JoinMeeting(ctx context.Context, rawURL, name string) error {
	if utf8.RuneCountInString(name) > port.MaxMeetingNameRunes {
		return &port.InvalidError{Field: "name", Reason: fmt.Sprintf("must be at most %d characters", port.MaxMeetingNameRunes)}
	}

	c.m.mu.Lock()
	held, in := c.m.held, c.m.in
	c.m.mu.Unlock()

	if in {
		return fmt.Errorf("the browser is in a meeting already: %w", port.ErrConflict)
	}

	if held != nil {
		select {
		case <-held:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}

	c.m.mu.Lock()
	defer c.m.mu.Unlock()

	c.m.joined = append(c.m.joined, Join{URL: rawURL, Name: name})
	c.m.in = true

	return nil
}

func (c *meeting) Captions(_ context.Context, after int) (port.CaptionRead, error) {
	c.m.mu.Lock()
	in, lines := c.m.in, slices.Clone(c.m.captions[min(after, len(c.m.captions)):])
	c.m.mu.Unlock()

	if !in {
		return port.CaptionRead{}, ErrNotJoined
	}

	return port.CaptionRead{Tab: c.m.Tab, Lines: lines}, nil
}

func (c *meeting) LeaveMeeting(context.Context) error {
	c.m.mu.Lock()
	in := c.m.in
	c.m.in = false
	c.m.mu.Unlock()

	if !in {
		return ErrNotJoined
	}

	return nil
}

func (c *meeting) Close() error {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()

	c.m.open--

	return nil
}
