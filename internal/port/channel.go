package port

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// ChannelID identifies a channel; like every ID here it is opaque.
type ChannelID string

// ChannelMessageID identifies one message a channel received; like every ID
// here it is opaque.
type ChannelMessageID string

// ChannelKind names the service a channel connects a bot to.
type ChannelKind string

const (
	// ChannelSlack: one Slack app of the bot's own, reached in Socket Mode.
	ChannelSlack ChannelKind = "slack"
	// ChannelTeams: one Bot Framework registration of the bot's own, which
	// posts activities to the channel's endpoint of this server.
	ChannelTeams ChannelKind = "teams"
	// ChannelMailbox: a mailbox of the bot's own, read over IMAP and
	// written to over SMTP, both with implicit TLS.
	ChannelMailbox ChannelKind = "mailbox"
	// ChannelX: the account's X account, linked by OAuth 2.0 with PKCE.
	// Posts it writes that mention the deployment's X account reach the
	// channel's bot, the account's main bot.
	ChannelX ChannelKind = "x"
)

// ChannelSpec is what one channel connects to. Only the channel types of
// this package implement it, so a channel holds no other kind.
type ChannelSpec interface {
	Kind() ChannelKind
	// Validate checks the spec as a client sends it, or as FinishXLink
	// makes it.
	Validate() error
	sealedChannel()
}

// SlackChannel is a Slack app of the bot's own. Both tokens are
// secure_value items of the bot owner's vault whose origins list
// https://slack.com, so a token goes to no host its owner did not list.
// Choosing the items is the owner's allow of that use; the values reach no
// model.
type SlackChannel struct {
	// AppToken is the app-level token that opens Socket Mode connections.
	AppToken VaultItemID `json:"app_token_item"`
	// BotToken is the bot token that posts the app's messages.
	BotToken VaultItemID `json:"bot_token_item"`
}

// TeamsChannel is a Bot Framework registration of the bot's own, single
// tenant. ClientSecret is a secure_value item of the bot owner's vault
// whose origins list https://login.microsoftonline.com, where the server
// trades it for the tokens that post replies.
type TeamsChannel struct {
	AppID        string      `json:"app_id"`
	TenantID     string      `json:"tenant_id"`
	ClientSecret VaultItemID `json:"client_secret_item"`
}

// MailboxChannel is a mailbox of the bot's own. Login is a login item of
// the bot owner's vault whose origins list https://<IMAPHost> and
// https://<SMTPHost>; its username and password sign in to both.
type MailboxChannel struct {
	Login VaultItemID `json:"login_item"`
	// Address is the mailbox's own address, which replies are sent from.
	Address  string `json:"address"`
	IMAPHost string `json:"imap_host"`
	IMAPPort int    `json:"imap_port"`
	SMTPHost string `json:"smtp_host"`
	SMTPPort int    `json:"smtp_port"`
	// Folder is the IMAP folder read for new mail, such as INBOX.
	Folder string `json:"folder"`
}

// XChannel is the X account its owner linked. Only FinishXLink makes one,
// from the account X names after the owner signed in.
type XChannel struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
}

// Kind implements ChannelSpec.
func (SlackChannel) Kind() ChannelKind { return ChannelSlack }

// Kind implements ChannelSpec.
func (TeamsChannel) Kind() ChannelKind { return ChannelTeams }

// Kind implements ChannelSpec.
func (MailboxChannel) Kind() ChannelKind { return ChannelMailbox }

// Kind implements ChannelSpec.
func (XChannel) Kind() ChannelKind { return ChannelX }

func (SlackChannel) sealedChannel()   {}
func (TeamsChannel) sealedChannel()   {}
func (MailboxChannel) sealedChannel() {}
func (XChannel) sealedChannel()       {}

const (
	maxWireTokenBytes = 512
	maxXUsernameBytes = 15
	maxXUserIDBytes   = 20
	smtpsPort         = 465
)

// Validate accepts two different token items.
func (s SlackChannel) Validate() error {
	errs := []error{required("spec.app_token_item", string(s.AppToken)), required("spec.bot_token_item", string(s.BotToken))}
	if s.AppToken != "" && s.AppToken == s.BotToken {
		errs = append(errs, &InvalidError{Field: "spec.bot_token_item", Reason: "must be another item than the app token"})
	}

	return errors.Join(errs...)
}

// Validate accepts an app ID and a tenant ID in the lowercase 8-4-4-4-12
// hex form Microsoft Entra gives them, and a secret item.
func (s TeamsChannel) Validate() error {
	var errs []error

	for _, id := range []struct{ field, value string }{{"spec.app_id", s.AppID}, {"spec.tenant_id", s.TenantID}} {
		if !lowerGUID(id.value) {
			errs = append(errs, &InvalidError{Field: id.field, Reason: "must be a lowercase GUID such as 0f8fad5b-d9cb-469f-a165-70867728950e"})
		}
	}

	return errors.Join(append(errs, required("spec.client_secret_item", string(s.ClientSecret)))...)
}

// lowerGUID reports whether s is 32 lowercase hex digits in groups of 8, 4,
// 4, 4 and 12 joined by hyphens.
func lowerGUID(s string) bool {
	groups := strings.Split(s, "-")
	if len(groups) != 5 {
		return false
	}

	for i, want := range []int{8, 4, 4, 4, 12} {
		if len(groups[i]) != want || strings.ContainsFunc(groups[i], func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) }) {
			return false
		}
	}

	return true
}

// Validate accepts a login item, a canonical address, a domain host and a
// TLS port for each protocol, and a folder.
func (m MailboxChannel) Validate() error {
	errs := []error{
		required("spec.login_item", string(m.Login)),
		required("spec.folder", m.Folder),
		checkText("spec.folder", m.Folder, maxFolderRunes),
	}

	if (CallTarget{Kind: TargetRecipient, Value: m.Address}).Validate() != nil || m.Address == "" {
		errs = append(errs, &InvalidError{Field: "spec.address", Reason: "must be a lowercase address such as bot@example.com"})
	}

	for _, s := range []struct {
		field string
		host  string
		port  int
		tls   int
	}{{"spec.imap", m.IMAPHost, m.IMAPPort, imapsPort}, {"spec.smtp", m.SMTPHost, m.SMTPPort, smtpsPort}} {
		if !canonicalDomain(s.host) {
			errs = append(errs, &InvalidError{Field: s.field + "_host", Reason: "must be a lowercase domain name such as mail.example.com"})
		}

		if s.port < 1 || s.port > 65535 {
			errs = append(errs, &InvalidError{Field: s.field + "_port", Reason: fmt.Sprintf("must be a TCP port, %d for implicit TLS", s.tls)})
		}
	}

	return errors.Join(errs...)
}

// Validate accepts a user ID of decimal digits and a username of letters,
// digits and '_'.
func (x XChannel) Validate() error {
	var errs []error

	if x.UserID == "" || len(x.UserID) > maxXUserIDBytes || strings.ContainsFunc(x.UserID, func(r rune) bool { return r < '0' || r > '9' }) {
		errs = append(errs, &InvalidError{Field: "spec.user_id", Reason: "must be an X user ID of decimal digits"})
	}

	if x.Username == "" || len(x.Username) > maxXUsernameBytes ||
		strings.ContainsFunc(x.Username, func(r rune) bool { return !isASCIIAlnum(r) && r != '_' }) {
		errs = append(errs, &InvalidError{Field: "spec.username", Reason: "must be an X username of letters, digits and '_'"})
	}

	return errors.Join(errs...)
}

// ChannelState says whether a channel works.
type ChannelState string

const (
	// ChannelReady: the last check or connection of the channel worked.
	ChannelReady ChannelState = "ready"
	// ChannelFailed: the last check or connection failed; Channel.Problem
	// says how.
	ChannelFailed ChannelState = "failed"
)

// ChannelProblem names what failed a channel. It is never the service's own
// words, which the server does not quote.
type ChannelProblem string

const (
	// ProblemChannelCredentials: the service refused the channel's tokens,
	// secret or sign-in.
	ProblemChannelCredentials ChannelProblem = "credentials"
	// ProblemChannelItem: a vault item the channel names is gone, is no
	// longer of the kind or origins the channel needs, or holds a value
	// shorter than MinMaskedBytes; or another listened Slack channel opens
	// the channel's Slack app.
	ProblemChannelItem ChannelProblem = "vault_item"
	// ProblemChannelUnreachable: the service could not be reached, or broke
	// its protocol.
	ProblemChannelUnreachable ChannelProblem = "unreachable"
)

// Channel connects one bot to one service: messages that reach it start
// background tasks of the bot, and the bot answers each with a draft that
// its owner allows on a card. A bot has at most one channel of each kind,
// and an account at most one X channel, whose bot is the account's main bot.
type Channel struct {
	ID  ChannelID
	Bot BotID
	// Spec is what the channel connects to; its Kind is the channel's.
	Spec ChannelSpec
	// Enabled: the server listens on the channel. A disabled channel
	// receives nothing, and its messages that wait are still answered. An X
	// channel is always enabled: its owner unlinks it by deleting it.
	Enabled bool
	State   ChannelState
	// Problem is set exactly when State is ChannelFailed.
	Problem   ChannelProblem
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Check reports whether c is a channel storage may keep: a spec that passes
// Validate, an X channel enabled, a known state, and a known problem exactly
// for a failure.
func (c Channel) Check() error {
	switch {
	case c.Spec == nil || c.Spec.Validate() != nil:
		return fmt.Errorf("channel %s has no spec, or one that fails Validate", c.ID)
	case c.Spec.Kind() == ChannelX && !c.Enabled:
		return fmt.Errorf("X channel %s is disabled; an X channel is unlinked by deleting it", c.ID)
	case !slices.Contains([]ChannelState{ChannelReady, ChannelFailed}, c.State):
		return fmt.Errorf("unknown channel state %q", c.State)
	case (c.State == ChannelFailed) != (c.Problem != ""):
		return errors.New("a channel carries a problem exactly when it failed")
	case c.Problem != "" && !slices.Contains([]ChannelProblem{ProblemChannelCredentials, ProblemChannelItem, ProblemChannelUnreachable}, c.Problem):
		return fmt.Errorf("unknown channel problem %q", c.Problem)
	default:
		return nil
	}
}

// ChannelRecord is a channel as storage keeps it, with the account that
// owns its bot and the cursor its reader keeps: the mailbox's MailMark and
// the folder it marks, in the form the reader picks. Storage keeps the cursor as given.
type ChannelRecord struct {
	Owner   AccountID
	Channel Channel
	Cursor  string
}

// ChannelInput is what a bot's owner sets. An X channel comes only from
// linking an account and goes by deleting it, so its spec is refused here.
type ChannelInput struct {
	Spec    ChannelSpec
	Enabled bool
}

// Validate reports every invalid field; Classify shows the first.
func (in ChannelInput) Validate() error {
	switch {
	case in.Spec == nil:
		return &InvalidError{Field: "spec.kind", Reason: "must be slack, teams or mailbox"}
	case in.Spec.Kind() == ChannelX:
		return &InvalidError{Field: "spec.kind", Reason: "an X channel is made by linking an X account"}
	default:
		return in.Spec.Validate()
	}
}

// ChannelAddress is where a reply to a received message goes, in the
// service's own identifiers, which the service's adapter gives and reads:
//
//   - Slack: Conversation is the conversation, Thread the thread's
//     timestamp;
//   - Teams: Conversation is the conversation, Thread the activity
//     replied to, ServiceURL the https URL the activity came from;
//   - mailbox: Conversation is the address the message's Reply-To names,
//     or its sender's when it names none, as written, which approval rules
//     match as a recipient only when it is all lowercase, Thread the
//     message's Message-ID and Subject its subject;
//   - X: Conversation is the post replied to.
//
// Every part is one line, so none can add a header or a field to the reply.
type ChannelAddress struct {
	Conversation string `json:"conversation"`
	Thread       string `json:"thread,omitempty"`
	ServiceURL   string `json:"service_url,omitempty"`
	Subject      string `json:"subject,omitempty"`
}

// Validate checks a for a channel of kind: the parts that kind uses, each a
// printable ASCII token but the subject, and none it does not use.
func (a ChannelAddress) Validate(kind ChannelKind) error {
	var errs []error

	token := func(field, s string, need bool) {
		if (need || s != "") && !wireToken(s) {
			errs = append(errs, &InvalidError{Field: field, Reason: fmt.Sprintf("must be 1 to %d printable ASCII characters without spaces", maxWireTokenBytes)})
		}
	}

	unused := func(field, s string) {
		if s != "" {
			errs = append(errs, &InvalidError{Field: field, Reason: fmt.Sprintf("a %s address has none", kind)})
		}
	}

	switch kind {
	case ChannelSlack:
		token("reply_to.conversation", a.Conversation, true)
		token("reply_to.thread", a.Thread, false)
		unused("reply_to.service_url", a.ServiceURL)
		unused("reply_to.subject", a.Subject)
	case ChannelTeams:
		token("reply_to.conversation", a.Conversation, true)
		token("reply_to.thread", a.Thread, false)
		errs = append(errs, CheckHTTPSURL("reply_to.service_url", a.ServiceURL))
		unused("reply_to.subject", a.Subject)
	case ChannelMailbox:
		if !replyAddress(a.Conversation) {
			errs = append(errs, &InvalidError{Field: "reply_to.conversation", Reason: "must be an address such as ada@example.com"})
		}

		token("reply_to.thread", a.Thread, false)
		unused("reply_to.service_url", a.ServiceURL)
		errs = append(errs, checkLine("reply_to.subject", a.Subject, maxSubjectRunes))
	case ChannelX:
		token("reply_to.conversation", a.Conversation, true)
		unused("reply_to.thread", a.Thread)
		unused("reply_to.service_url", a.ServiceURL)
		unused("reply_to.subject", a.Subject)
	default:
		errs = append(errs, fmt.Errorf("unknown channel kind %q", kind))
	}

	return errors.Join(errs...)
}

// replyAddress reports whether s is an address a reply can go to: a
// canonical recipient in all but the case of its ASCII letters, which RFC
// 5321 2.4 leaves to the mailbox's host in its local part and which means
// nothing in its domain. Only ASCII is folded, so no other character passes
// as the letter it lowercases to. A reply goes to s as written; rules see
// it only when it is canonical.
func replyAddress(s string) bool {
	folded := strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}

		return r
	}, s)

	return (CallTarget{Kind: TargetRecipient, Value: folded}).Validate() == nil
}

// wireToken reports whether s is 1 to maxWireTokenBytes printable ASCII
// characters without spaces.
func wireToken(s string) bool {
	return s != "" && len(s) <= maxWireTokenBytes && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}

// checkLine accepts UTF-8 text of at most maxRunes characters with no
// control character at all, so it cannot end a header line.
func checkLine(field, s string, maxRunes int) error {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxRunes || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return &InvalidError{Field: field, Reason: fmt.Sprintf("must be one line of at most %d characters", maxRunes)}
	}

	return nil
}

const (
	// RFC 5322 caps a line at 998 characters.
	maxSubjectRunes   = 998
	maxChannelIDBytes = 512
)

// The caps of what a stored message carries. The server cuts a received
// message's sender and text to them once it has masked the secrets in them,
// so a message it stores passes ChannelMessage.Check.
const (
	MaxChannelSenderRunes = 200
	MaxChannelTextRunes   = maxChatRunes
)

// MaxWaitingChannelMessages caps the messages one channel keeps that no task
// has taken up yet, so a flood of messages cannot queue unbounded work.
const MaxWaitingChannelMessages = 50

// ChannelInbound is one message an adapter received, before it is stored.
// Everything but ExternalID and ReplyTo is the sender's.
type ChannelInbound struct {
	// ExternalID is the service's own ID of the message, so a message the
	// service delivers twice is stored once.
	ExternalID string
	// From is the message's sender as ChannelSender makes it, and Text its
	// text as ChannelText makes it, both whole but where Cut says the
	// service cut Text: the server masks the secrets in them before it cuts
	// them to their caps, and keeps no part of Text that a value split by
	// the service's cut could reach.
	From       UntrustedText
	Text       UntrustedText
	Cut        bool
	ReplyTo    ChannelAddress
	ReceivedAt time.Time
}

// ChannelMessage is a message a channel received. A task that a message
// starts reads From and Text as an untrusted tool result, never as a
// message of its owner, so the task is tainted (Invariant 5). Each task
// answers at most one message, and each message is taken up by at most one
// task.
type ChannelMessage struct {
	ID      ChannelMessageID
	Channel ChannelID
	ChannelInbound
	// Task is the task that took the message up, and empty while it waits.
	Task TaskID
}

// Check reports whether in, received on a channel of kind, is a message an
// adapter may hand over: an external ID, a one-line sender, text without
// control characters but LF and tab, a receive time and a reply address
// that passes Validate for kind. Its sender and text may run past their
// caps, which ChannelMessage.Check holds them to.
func (in ChannelInbound) Check(kind ChannelKind) error {
	switch {
	case !wireToken(in.ExternalID) || len(in.ExternalID) > maxChannelIDBytes:
		return errors.New("no external ID, or one that is not a token")
	case checkLine("from", string(in.From), math.MaxInt) != nil:
		return errors.New("a sender that is not one line")
	case checkText("text", string(in.Text), math.MaxInt) != nil:
		return errors.New("text with control characters")
	case in.ReceivedAt.IsZero():
		return errors.New("no receive time")
	case in.ReplyTo.Validate(kind) != nil:
		return fmt.Errorf("a reply address that fails ChannelAddress.Validate for a %s channel", kind)
	default:
		return nil
	}
}

// Check reports whether m, received on a channel of kind, is a message
// storage may keep: one ChannelInbound.Check accepts, its sender and text
// within their caps.
func (m ChannelMessage) Check(kind ChannelKind) error {
	switch err := m.ChannelInbound.Check(kind); {
	case err != nil:
		return fmt.Errorf("channel message %s has %w", m.ID, err)
	case utf8.RuneCountInString(string(m.From)) > MaxChannelSenderRunes:
		return fmt.Errorf("channel message %s has a sender past %d characters", m.ID, MaxChannelSenderRunes)
	case utf8.RuneCountInString(string(m.Text)) > MaxChannelTextRunes:
		return fmt.Errorf("channel message %s has text past %d characters", m.ID, MaxChannelTextRunes)
	default:
		return nil
	}
}

// XSignIn is a link of an X account under way, between StartXLink and the
// redirect back. Storage keeps the state parameter only as its hash.
type XSignIn struct {
	StateHash TokenHash
	Account   AccountID
	// Bot is the bot the linked account's posts will reach.
	Bot BotID
	// Verifier is the PKCE code verifier, sealed to the account's vault key.
	Verifier    Sealed
	RedirectURI string
	// Return is how the redirect hands the link to the client.
	Return    XReturn
	ExpiresAt time.Time
}

// XReturn says how the page that X's redirect reaches hands the link to the
// client that started it. The client names it when it starts the link,
// since only the client knows where it can be reached.
type XReturn string

const (
	// XReturnWeb: the page posts the handoff on the BroadcastChannel
	// dalbang-x-link, which the pages of the server's origin share, to the
	// web client tab that started the link.
	XReturnWeb XReturn = "web"
	// XReturnApp: the page links the native app at
	// dalbang://x-link#state=<state>&handoff=<secret>.
	XReturnApp XReturn = "app"
)

// Validate accepts web and app.
func (r XReturn) Validate() error {
	if r != XReturnWeb && r != XReturnApp {
		return &InvalidError{Field: "return_to", Reason: "must be web or app"}
	}

	return nil
}

// XLanding is a link whose redirect came back: the X account the person
// signed in to at X, kept until the client of the account that started the
// link finishes it with the handoff secret that the page gave the browser.
// X's code lapses within seconds, so the landing trades it at once and
// keeps the account it names, not the code.
type XLanding struct {
	StateHash TokenHash
	Account   AccountID
	Bot       BotID
	User      XUser
	// Handoff is the hash of the handoff secret, which storage never keeps.
	Handoff TokenHash
	// ExpiresAt is the sign-in's: landing does not extend it.
	ExpiresAt time.Time
}

// XHandoff is what finishes a landed link besides the session of the
// account that started it: the state the link started with, and the secret
// that the page the redirect reached gave the browser, in its body alone.
// The state alone finishes nothing, since whoever started the link knows
// it.
type XHandoff struct {
	State  string
	Secret Secret
}

// ChannelStore keeps channels. Each names a stored bot of a stored account
// that owns it, and a create or update that breaks that, or a channel that
// fails Check, is refused with a storage failure.
type ChannelStore interface {
	// CreateChannel stores rec. It fails with ErrConflict when the ID is
	// taken, the bot has a channel of that kind, or the channel is an X
	// channel and its owner has one, or another account linked the same X
	// user.
	CreateChannel(ctx context.Context, rec ChannelRecord) error

	Channel(ctx context.Context, id ChannelID) (ChannelRecord, error)

	// Channels returns owner's channels by bot ID, then kind, in byte order.
	// An owner with none, stored or not, has an empty list.
	Channels(ctx context.Context, owner AccountID) ([]ChannelRecord, error)

	// UpdateChannel replaces the spec, Enabled, state, problem and
	// UpdatedAt of the stored channel rec.Channel.ID with rec's; its owner,
	// bot, kind, cursor and CreatedAt stay as created. A spec of another
	// kind is refused with a storage failure, and an X user that another
	// account linked with ErrConflict.
	UpdateChannel(ctx context.Context, rec ChannelRecord) error

	// DeleteChannel deletes channel id and every message it received.
	DeleteChannel(ctx context.Context, id ChannelID) error
}

// ChannelWatchStore is what the server's listeners read and keep as they
// watch the channels.
type ChannelWatchStore interface {
	// AllChannels returns every channel in the byte order of ID, so a
	// starting server can listen on the enabled ones.
	AllChannels(ctx context.Context) ([]ChannelRecord, error)

	// ChannelByXUser returns the X channel that linked X user userID.
	ChannelByXUser(ctx context.Context, userID string) (ChannelRecord, error)

	// SetChannelCursor makes cursor the cursor of channel id.
	SetChannelCursor(ctx context.Context, id ChannelID, cursor string) error
}

// ChannelMessageStore keeps the messages channels received until tasks take
// them up, and which task answers which, until the retention sweep drops the
// old ones.
type ChannelMessageStore interface {
	// ReceiveChannelMessage stores m, waiting, on its stored channel. It
	// fails with ErrConflict when m.ID is taken or the channel holds a
	// message of the same ExternalID, so a message delivered twice is
	// stored once, and then with ErrRateLimited when the channel keeps
	// MaxWaitingChannelMessages that wait. A message of a missing channel,
	// one that names a task, or one that fails Check for its channel's kind
	// is refused with a storage failure.
	ReceiveChannelMessage(ctx context.Context, m ChannelMessage) error

	// WaitingChannelMessages returns the messages of bot's channels that no
	// task took up, oldest first: by ReceivedAt, then by ID's byte order. A
	// bot with none, stored or not, has an empty list.
	WaitingChannelMessages(ctx context.Context, bot BotID) ([]ChannelMessage, error)

	// TakeUpChannelMessage marks message id as answered by task. It fails
	// with ErrConflict when the message was taken up before or task answers
	// another message, and with a storage failure when task is not a stored
	// task of the channel's bot.
	TakeUpChannelMessage(ctx context.Context, id ChannelMessageID, task TaskID) error

	// ChannelMessageOfTask returns the message task answers.
	ChannelMessageOfTask(ctx context.Context, task TaskID) (ChannelMessage, error)

	// DropChannelMessages removes the messages of bot's channels received
	// before before, taken up or waiting, and returns how many it removed.
	// It is how a retention sweep deletes the senders and texts the
	// channels kept beside a transcript. A message dropped is forgotten
	// with its external ID.
	DropChannelMessages(ctx context.Context, bot BotID, before time.Time) (int, error)
}

// XLinkStore keeps the links of X accounts under way: started, and landed
// until a client finishes them.
type XLinkStore interface {
	// CreateXSignIn stores s. It fails with ErrConflict when its state hash
	// is taken, and with a storage failure when its account or bot is not
	// stored, the bot is not the account's, its verifier fails
	// Sealed.Validate, or its return fails XReturn.Validate.
	CreateXSignIn(ctx context.Context, s XSignIn) error

	// TakeXSignIn returns the sign-in whose state hash is h and deletes it,
	// so a redirect lands a link at most once.
	TakeXSignIn(ctx context.Context, h TokenHash) (XSignIn, error)

	// ParkXLanding stores l in place of its account's landing, if it had
	// one, so an account parks at most one. It fails with ErrConflict when
	// another account's landing has its state hash, and with a storage
	// failure when its account or bot is not stored, or the bot is not the
	// account's.
	ParkXLanding(ctx context.Context, l XLanding) error

	// TakeXLanding returns the landing whose state hash is h and deletes it,
	// so a handoff finishes a link at most once.
	TakeXLanding(ctx context.Context, h TokenHash) (XLanding, error)

	// DropXSignIns deletes account's sign-ins and landing, and every
	// sign-in and landing that expired by now, so a new link replaces the
	// account's unfinished one and nothing lapsed is kept.
	DropXSignIns(ctx context.Context, account AccountID, now time.Time) error
}

// XMentionStore keeps where the reading of the deployment X account's
// mentions stands.
type XMentionStore interface {
	// XMentionsCursor returns the ID of the newest mention read, and fails
	// with ErrNotFound before the first SetXMentionsCursor. The cursor is the
	// deployment's, not a channel's: a mention its author's channel refuses
	// because MaxWaitingChannelMessages wait there is dropped and the cursor
	// moves past it, so one account's full queue never holds the posts of
	// every other account.
	XMentionsCursor(ctx context.Context) (string, error)

	// SetXMentionsCursor makes postID the newest mention read. It refuses
	// an ID that is not a token with a storage failure.
	SetXMentionsCursor(ctx context.Context, postID string) error
}
