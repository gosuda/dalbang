package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

var (
	// errChannelGone fails a reply whose message, or its channel, was
	// deleted meanwhile.
	errChannelGone = errors.New("the channel this task answers on was deleted, so the reply was not sent")
	// errReplyRefused fails a reply the service refused the channel's
	// credentials for. It quotes nothing of the service's answer.
	errReplyRefused = errors.New("the service refused the channel's credentials, so the reply was not sent; the person can fix the channel and press Test")
	// errReplyUnsent fails a reply the service could not be reached for.
	errReplyUnsent = errors.New("the service could not be reached, so the reply was not sent")
	// errReplyForbidden fails a reply the service answered and refused to
	// post, as X refuses a post that repeats a recent one of the account's.
	errReplyForbidden = errors.New("the service refused to post the reply, so it was not sent")
)

type replyArgs struct {
	Text string `json:"text"`
}

func (replyArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {"text": {"type": "string", "description": "The whole reply, as the sender will read it."}},
		"required": ["text"],
		"additionalProperties": false
	}`)
}

func (a replyArgs) Validate() error {
	if strings.TrimSpace(a.Text) == "" || !utf8.ValidString(a.Text) || utf8.RuneCountInString(a.Text) > port.MaxChannelTextRunes {
		return &port.InvalidError{Field: "text", Reason: fmt.Sprintf("must be text of 1 to %d characters", port.MaxChannelTextRunes)}
	}

	return nil
}

type confirmArgs struct{}

func (confirmArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
}

func (confirmArgs) Validate() error { return nil }

// addChannelTools adds the reply tool of the message task answers, if it
// answers one: confirm_post for an X post, reply_message for any other.
func (a *agent) addChannelTools(ctx context.Context, tb *toolbox, task port.TaskID) error {
	if !a.channelsServed() {
		return nil
	}

	var (
		m    port.ChannelMessage
		kind port.ChannelKind
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if m, err = tx.ChannelMessageOfTask(ctx, task); err != nil {
			return err
		}

		rec, err := tx.Channel(ctx, m.Channel)
		kind = rec.Channel.Spec.Kind()

		return err
	})

	switch {
	case errors.Is(err, port.ErrNotFound):
		return nil
	case err != nil:
		return err
	case kind == port.ChannelX:
		tb.add(confirmPostTool(m))
	default:
		tb.add(replyMessageTool(m, kind))
	}

	return nil
}

// replyMessageTool is reply_message for a task that answers m, received on
// a channel of kind. Its card names the service, and its target the
// recipient and the whole text; for a mailbox, rules know the recipient's
// address as written, and one not all lowercase, which no rule can name,
// asks first, naming no rule (port.MatchRules).
func replyMessageTool(m port.ChannelMessage, kind port.ChannelKind) tool {
	t := typedTool[replyArgs]{
		Name: port.ReplyMessageTool,
		Description: fmt.Sprintf("Draft the reply to the %s message this task answers. It is sent, exactly as written, "+
			"only once the person allows it on a card.", serviceOf(kind)),
		Effect: port.ChannelReplyEffect,
		runGranted: func(ctx context.Context, env *taskEnv, a replyArgs, g granted) (toolResult, error) {
			return env.reply(ctx, a.Text, g)
		},
		describe: func(a replyArgs) (string, string) {
			return "Reply on " + serviceOf(kind), recipientOf(kind, m) + "\n\n" + a.Text
		},
	}

	if kind == port.ChannelMailbox {
		t.targets = port.TargetRecipient
		t.target = func(replyArgs) string { return m.ReplyTo.Conversation }
	}

	return t
}

// confirmPostTool is confirm_post for a task that answers m, a post on X.
func confirmPostTool(m port.ChannelMessage) tool {
	return typedTool[confirmArgs]{
		Name: port.ConfirmPostTool,
		Description: "Reply to the X post this task answers with a fixed confirmation that you are on it, once the person " +
			"allows it on a card. The reply says only that; your answer stays in this chat.",
		Effect: port.ChannelReplyEffect,
		runGranted: func(ctx context.Context, env *taskEnv, _ confirmArgs, g granted) (toolResult, error) {
			return env.reply(ctx, port.XConfirmation, g)
		},
		describe: func(confirmArgs) (string, string) {
			return "Reply on X", recipientOf(port.ChannelX, m) + "\n\n" + port.XConfirmation
		},
	}
}

// serviceOf names the service of a channel of kind, as a card says it.
func serviceOf(kind port.ChannelKind) string {
	switch kind {
	case port.ChannelSlack:
		return "Slack"
	case port.ChannelTeams:
		return "Microsoft Teams"
	case port.ChannelMailbox:
		return "email"
	default:
		return "X"
	}
}

// recipientOf says on a card where a reply to m goes.
func recipientOf(kind port.ChannelKind, m port.ChannelMessage) string {
	to := m.ReplyTo

	switch kind {
	case port.ChannelMailbox:
		return fmt.Sprintf("To: %s\nSubject: %s", to.Conversation, replySubject(to.Subject))
	case port.ChannelX:
		return fmt.Sprintf("In reply to post %s by %s", to.Conversation, m.From)
	default:
		return fmt.Sprintf("To %s, conversation %s", m.From, to.Conversation)
	}
}

// replySubject is the subject of a reply to a message whose subject is
// subject.
func replySubject(subject string) string {
	if strings.HasPrefix(strings.ToLower(subject), "re:") {
		return subject
	}

	return clipRunes("Re: "+subject, maxSubjectRunes)
}

// reply sends text as the reply to the message the task answers, on its
// channel as it stands now, with every vault value of the owner's masked
// as the card showed it. It runs only on g, a person's allow of the call;
// on X it sends port.XConfirmation whatever text is.
func (env *taskEnv) reply(ctx context.Context, text string, g granted) (toolResult, error) {
	if !g.covers() {
		return toolResult{}, errUngranted
	}

	a := env.r.a

	var out outgoing

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		m, err := tx.ChannelMessageOfTask(ctx, env.r.task)
		if err != nil {
			return err
		}

		rec, err := tx.Channel(ctx, m.Channel)
		if err != nil {
			return err
		}

		out.spec, out.to = rec.Channel.Spec, m.ReplyTo
		out.creds, err = a.openCreds(ctx, tx, rec)

		return err
	})

	switch {
	case errors.Is(err, port.ErrNotFound):
		return toolResult{}, errChannelGone
	case errors.Is(err, errItemUnfit):
		return toolResult{}, fmt.Errorf("%w, so the reply was not sent", errItemUnfit)
	case err != nil:
		return toolResult{}, err
	}

	s, err := env.scrubber(ctx)
	if err != nil {
		return toolResult{}, err
	}

	if err := a.sendReply(ctx, out, s.text(text)); err != nil {
		return toolResult{}, unsent(ctx, err)
	}

	return textResult("Sent the reply."), nil
}

// unsent is what the task learns of a reply that failed with err: why, in
// the server's words, never the service's.
func unsent(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case problemOf(err) == port.ProblemChannelCredentials:
		return errReplyRefused
	case errors.Is(err, port.ErrForbidden):
		return errReplyForbidden
	default:
		return errReplyUnsent
	}
}

// outgoing is where a reply goes: the channel's spec, the address of the
// message it answers, and what the channel signs in with.
type outgoing struct {
	spec  port.ChannelSpec
	to    port.ChannelAddress
	creds channelCreds
}

// sendReply sends text as out says. A reply on X carries
// port.XConfirmation alone.
func (a *agent) sendReply(ctx context.Context, out outgoing, text string) error {
	if err := a.kindServed(out.spec.Kind()); err != nil {
		return err
	}

	creds, to := out.creds, out.to

	switch s := out.spec.(type) {
	case port.SlackChannel:
		return a.ch.Slack.PostSlack(ctx, creds.slack, to, text)
	case port.TeamsChannel:
		return a.ch.BotFramework.SendTeams(ctx, creds.teams, to, text)
	case port.MailboxChannel:
		return a.ch.SMTP.SendMail(ctx, smtpLogin(s, creds), port.OutgoingMail{
			From: s.Address, To: to.Conversation, Subject: replySubject(to.Subject), InReplyTo: to.Thread, Text: text,
		})
	case port.XChannel:
		return a.ch.X.ReplyX(ctx, to.Conversation, port.XConfirmation)
	default:
		return fmt.Errorf("unknown channel kind %q", out.spec.Kind())
	}
}
