package port

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

// Channels is how a bot's owner connects the bot to Slack, Teams and a
// mailbox. A bot or channel that is not p's fails as an unknown one does,
// with ErrNotFound; an archived bot's channels are read but not changed,
// which fails with ErrConflict. A token, secret or login item that is not
// of the kind and origins its ChannelSpec names fails with an
// *InvalidError for that field. On a server without its vault identity,
// every use case here fails with ErrUnavailable.
type Channels interface {
	// ListChannels returns p's channels, X included, by bot, then kind.
	ListChannels(ctx context.Context, p Principal) ([]Channel, error)

	// CreateChannel adds a channel to p's bot and checks it as TestChannel
	// does. A bot that has a channel of the kind fails with ErrConflict.
	CreateChannel(ctx context.Context, p Principal, bot BotID, in ChannelInput) (Channel, error)

	// UpdateChannel replaces the spec and Enabled of p's channel and checks
	// it again. A spec of another kind fails with an *InvalidError for
	// spec.kind, and so does every update of an X channel, which changes
	// only by linking again and goes by DeleteChannel.
	UpdateChannel(ctx context.Context, p Principal, id ChannelID, in ChannelInput) (Channel, error)

	// DeleteChannel deletes p's channel with the messages it received. A
	// task that answers one goes on, and its reply fails.
	DeleteChannel(ctx context.Context, p Principal, id ChannelID) error

	// TestChannel checks p's channel now: its vault items, and a sign-in
	// to its service with them. A check that fails is no error: the channel
	// comes back ChannelFailed with its Problem. A change of state logs
	// channel.state_changed.
	TestChannel(ctx context.Context, p Principal, id ChannelID) (Channel, error)
}

// XLinks links a person's X account to one of their bots, their main bot,
// by OAuth 2.0 with PKCE against the deployment's X app. The link keeps
// only the X user's ID and username: no X token of the person is kept. It
// returns in two steps, each a one-time take from storage: X's redirect
// lands the link, and a client of the account that started it finishes it
// with the handoff. On a server whose operator configured no X app, each
// fails with ErrUnavailable.
type XLinks interface {
	// StartXLink starts a link of p's X account to p's bot and returns the
	// URL of X's sign-in page. The state it sends lapses after
	// XSignInLifetime, and ret says how its redirect hands it back.
	StartXLink(ctx context.Context, p Principal, bot BotID, ret XReturn) (string, error)

	// LandXLink lands the link whose state parameter is state, the one time
	// its redirect can: it trades code, the authorization code the redirect
	// carried, for the X account the person signed in to, and parks that
	// with the hash of a new handoff secret, which it returns with the
	// link's return. The redirect carries no session, so this links
	// nothing. An unknown or used state fails with ErrNotFound, an expired
	// one with ErrExpired, and a code X refuses with ErrForbidden.
	LandXLink(ctx context.Context, state string, code Secret) (XHandoff, XReturn, error)

	// FinishXLink completes p's landed link with h, and makes the account's
	// X channel, replacing any it had. A landing of another account's, or a
	// secret that is not the landing's, fails with ErrNotFound, one past
	// XSignInLifetime with ErrExpired, and an X user another account linked
	// with ErrConflict. Each try spends the landing.
	FinishXLink(ctx context.Context, p Principal, h XHandoff) (Channel, error)
}

// XSignInLifetime is how long a started X link waits for its redirect.
const XSignInLifetime = 10 * time.Minute

// TeamsActivities takes the activities Bot Framework posts to a Teams
// channel's endpoint, which carry no session.
type TeamsActivities interface {
	// ReceiveTeamsActivity verifies authorization, the request's
	// Authorization header, for channel id and stores the message the
	// activity carries. An unknown channel, a disabled one, one of another
	// kind and a token that fails verification all fail alike with
	// ErrUnauthenticated. An activity that carries no message, or one
	// stored before, succeeds and stores nothing; a channel full of waiting
	// messages fails with ErrRateLimited.
	ReceiveTeamsActivity(ctx context.Context, id ChannelID, authorization string, body []byte) error
}

// ErrChannelCredentials: the service refused a channel's tokens, secret or
// sign-in. A channel adapter wraps it; any other failure to reach the
// service wraps ErrUnavailable.
var ErrChannelCredentials = errors.New("the service refused the channel's credentials")

// SlackTokens are the two tokens of a Slack app, opened from the vault
// items of its SlackChannel.
type SlackTokens struct {
	App Secret
	Bot Secret
}

// Slack talks to Slack for one app, implemented by internal/out/slack. Its
// adapter sends a token to no host but Slack's own.
type Slack interface {
	// CheckSlack signs in with both tokens.
	CheckSlack(ctx context.Context, t SlackTokens) error

	// ListenSlack holds the app's Socket Mode connection, opening a new one
	// whenever Slack ends one, and calls deliver for each message posted to
	// the app's bot user: a direct message or a mention. It acknowledges an
	// envelope only once deliver returned nil or an error wrapping
	// ErrConflict, so a message deliver could not store comes again. It
	// calls status with nil each time a connection opens, and with the
	// failure each time one could not open or Slack turned the app's Socket
	// Mode off, so the channel's state follows the connection. It returns
	// when ctx ends, with its cause, or when Slack refuses a token.
	ListenSlack(ctx context.Context, t SlackTokens, status func(context.Context, error), deliver func(context.Context, ChannelInbound) error) error

	// PostSlack posts text to the conversation and thread of to.
	PostSlack(ctx context.Context, t SlackTokens, to ChannelAddress, text string) error
}

// TeamsApp is a Teams channel's Bot Framework registration, with its client
// secret opened from the vault.
type TeamsApp struct {
	AppID    string
	TenantID string
	Secret   Secret
}

// BotFramework talks to Bot Framework, implemented by
// internal/out/botframework.
type BotFramework interface {
	// ReadActivity verifies authorization, a Bearer token Bot Framework
	// signed, against the keys its OpenID metadata lists: signature, issuer,
	// audience appID, lifetime, a serviceurl claim equal to the activity's
	// serviceUrl, and a signing key that endorses the activity's channelId.
	// It then decodes body. A token that fails any of these fails with
	// ErrUnauthenticated, and a body that is not an activity with an
	// *InvalidError. Keys that cannot be fetched while none from an earlier
	// fetch are kept fail with ErrUnavailable. An activity that carries no message
	// returns false.
	ReadActivity(ctx context.Context, appID, authorization string, body []byte) (ChannelInbound, bool, error)

	// CheckTeams trades the app's secret for a token, as SendTeams does
	// before it sends.
	CheckTeams(ctx context.Context, app TeamsApp) error

	// SendTeams posts text to the conversation of to, as a reply to its
	// thread, at its service URL.
	SendTeams(ctx context.Context, app TeamsApp, to ChannelAddress, text string) error
}

// SMTPLogin is a mailbox's SMTP server and the login item's username and
// password.
type SMTPLogin struct {
	Host     string
	Port     int
	Username string
	Password Secret
}

// OutgoingMail is a plain-text reply. The adapter refuses a header field
// that is not one line, and folds a subject of any length into header
// lines that fit.
type OutgoingMail struct {
	From      string
	To        string
	Subject   string
	InReplyTo string
	Text      string
}

// MailSender sends mail over SMTP with implicit TLS, implemented by
// internal/out/smtp. It signs in only to a host whose every address is
// public, as Mail does.
type MailSender interface {
	// CheckSMTP signs in and sends nothing.
	CheckSMTP(ctx context.Context, l SMTPLogin) error

	SendMail(ctx context.Context, l SMTPLogin, m OutgoingMail) error
}

// XMention is a post that mentions the deployment's X account. Everything
// but PostID and AuthorID is the author's.
type XMention struct {
	PostID   string
	AuthorID string
	Author   UntrustedText
	Text     UntrustedText
	At       time.Time
}

// XMentions is the mentions after a mark, oldest first, and the ID of the
// newest, or of where the timeline stands when there are none.
type XMentions struct {
	Newest string
	Posts  []XMention
}

// XUser is an X account as X names it.
type XUser struct {
	ID       string
	Username string
}

// X talks to the X API as the deployment's X account and app, implemented
// by internal/out/x with the credentials the operator configures.
type X interface {
	// XMentions returns the mentions of the deployment's account after
	// sinceID. An empty sinceID asks for none: the result only marks where
	// the timeline stands, so posts made before the server read it start
	// nothing. X keeps no mention for a reader that moved past it, so a
	// mention the server cannot store is lost, as XMentionStore says.
	XMentions(ctx context.Context, sinceID string) (XMentions, error)

	// ReplyX posts text as a reply to post postID.
	ReplyX(ctx context.Context, postID, text string) error

	// XSignInURL returns the URL of X's sign-in page for a link with state
	// and the S256 challenge of its verifier, redirecting to redirectURI.
	XSignInURL(state, challenge, redirectURI string) string

	// XLinkedUser trades code and verifier for a token, reads the account
	// it signs in as, and revokes the token. A code X refuses fails with
	// ErrForbidden.
	XLinkedUser(ctx context.Context, code, verifier, redirectURI string) (XUser, error)
}

// XConfirmation is the only text a reply on X carries: the bot's answers
// never leave on X, where every reply is public.
const XConfirmation = "Got it. Your bot is on it; its answers wait in dalbang."

// The tools channels and meetings give a bot.
const (
	// ReplyMessageTool drafts the reply to the message its task answers, on
	// a Slack, Teams or mailbox channel. Offered only to such a task.
	ReplyMessageTool ToolName = "reply_message"
	// ConfirmPostTool replies XConfirmation to the post its task answers.
	// Offered only to a task an X post started.
	ConfirmPostTool ToolName = "confirm_post"
	// JoinMeetingTool joins a web meeting in the computer's browser.
	JoinMeetingTool ToolName = "join_meeting"
	// ReadCaptionsTool reads the captions of the meeting the browser is in.
	ReadCaptionsTool ToolName = "read_captions"
	// LeaveMeetingTool leaves it.
	LeaveMeetingTool ToolName = "leave_meeting"
)

// ChannelReplyEffect is the effect class of reply_message and confirm_post:
// a reply speaks for the person, so every one waits on a card, as a draft
// its owner reads before it leaves. The turn that drafts it read the
// message it answers, so it is tainted, and no rule or review could let an
// external call run in it either.
const ChannelReplyEffect = EffectGated

// JoinMeetingEffect is the effect class of join_meeting: the others in the
// meeting see the person's bot join, so it speaks for the person.
const JoinMeetingEffect = EffectGated

// MeetingPlatform names a web meeting service the browser joins.
type MeetingPlatform string

const (
	MeetingGoogleMeet MeetingPlatform = "google_meet"
	MeetingTeams      MeetingPlatform = "teams"
	MeetingZoom       MeetingPlatform = "zoom"
)

// MeetingPlatformOf returns the platform of an https meeting URL: Google
// Meet at meet.google.com, Teams at teams.microsoft.com and teams.live.com,
// Zoom at zoom.us and the names under it. Any other URL is none.
func MeetingPlatformOf(rawURL string) (MeetingPlatform, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || CheckHTTPSURL("url", rawURL) != nil || u.Port() != "" {
		return "", false
	}

	switch host := u.Hostname(); {
	case host == "meet.google.com":
		return MeetingGoogleMeet, true
	case host == "teams.microsoft.com", host == "teams.live.com":
		return MeetingTeams, true
	case host == "zoom.us", strings.HasSuffix(host, ".zoom.us"):
		return MeetingZoom, true
	default:
		return "", false
	}
}

// MeetingDialer connects to the meeting side of a running computer's
// browser, implemented by internal/out/cdp. ctx bounds the dial; the
// Meeting lasts until Close, so what a cut-short call leaves to clean up
// can still be cleaned up on it.
type MeetingDialer interface {
	DialMeeting(ctx context.Context, guest GuestDialer) (Meeting, error)
}

// ErrMeetingNotAdmitted: the meeting kept the browser waiting to be let in
// until the join gave up, or refused it.
var ErrMeetingNotAdmitted = errors.New("the meeting did not let the bot in")

// MaxMeetingNameRunes caps the name a meeting is joined as.
const MaxMeetingNameRunes = 64

// Meeting is the one meeting the computer's browser is in. Meetings run
// captions-only: the guest has no WebRTC, so the bot neither hears nor
// speaks, and reads what the platform's captions show.
type Meeting interface {
	// JoinMeeting opens url, a URL MeetingPlatformOf accepts, in a tab of
	// its own, joins as name, one line of 1 to MaxMeetingNameRunes
	// characters, with camera and microphone off, and turns the
	// platform's captions on. It returns once the meeting let the browser
	// in, and fails with ErrMeetingNotAdmitted when it did not.
	JoinMeeting(ctx context.Context, url, name string) error

	// Captions returns the caption lines after line after, oldest first,
	// and the tab of the meeting they were read from. A speaker or a text
	// past MaxCaptionReadBytes is cut there, and the line says so.
	Captions(ctx context.Context, after int) (CaptionRead, error)

	// LeaveMeeting leaves the meeting and closes its tab.
	LeaveMeeting(ctx context.Context) error

	// Close ends the connection; a meeting joined stays joined.
	Close() error
}

// CaptionRead is what one read of a meeting's captions returned: the lines,
// and the tab they came from, which a hold on the tab refuses. A read that
// failed names no tab.
type CaptionRead struct {
	Tab   TabID
	Lines []Caption
}

// Caption is one finished line of a meeting's captions. Speaker and Text are
// the meeting's, outside content (Invariant 5), each at most
// MaxCaptionReadBytes.
type Caption struct {
	Seq     int
	Speaker UntrustedText
	Text    UntrustedText
	// SpeakerCut and TextCut say Speaker or Text ends where the read cut
	// it, not where the meeting's line ends, so a value written across the
	// cut is only partly in it.
	SpeakerCut, TextCut bool
	At                  time.Time
}

// MaxCaptionReadBytes caps the speaker and the text a read keeps of a
// caption line. It holds what a task is shown of a line and, past it, the
// longest form of a vault value the server masks, so the server can show a
// line's whole share of a cut one with no value split.
const MaxCaptionReadBytes = 80 << 10
