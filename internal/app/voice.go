package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"gosuda.org/dalbang/internal/port"
)

var _ port.Voice = (*App)(nil)

// voiceStream is the actor of what a conversation does: its posts, its
// denies and stops, its transcript lines and its usage.
func voiceStream(id port.VoiceSessionID) string { return "voice/" + string(id) }

func (a *agent) Dictate(ctx context.Context, p port.Principal, rec port.Recording) (string, error) {
	if err := rec.Validate(); err != nil {
		return "", fmt.Errorf("dictate: %w", err)
	}

	words, err := a.hear(ctx, p.Account.ID, rec.Audio)
	if err != nil {
		return "", fmt.Errorf("dictate: %w", err)
	}

	return words, nil
}

func (a *agent) PostVoiceMemo(ctx context.Context, p port.Principal, bot port.BotID, rec port.Recording) (port.VoiceMemo, error) {
	if err := rec.Validate(); err != nil {
		return port.VoiceMemo{}, fmt.Errorf("post voice memo: %w", err)
	}

	// Another account's bot answers as an unknown one, before its recording
	// costs a transcription.
	if err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		_, err := ownedBot(ctx, tx, p, bot)

		return err
	}); err != nil {
		return port.VoiceMemo{}, fmt.Errorf("post voice memo: %w", err)
	}

	words, err := a.hear(ctx, p.Account.ID, rec.Audio)
	if err != nil {
		return port.VoiceMemo{}, fmt.Errorf("post voice memo: %w", err)
	}

	if strings.TrimSpace(words) == "" {
		return port.VoiceMemo{}, fmt.Errorf("post voice memo: %w", &port.InvalidError{Field: "audio", Reason: "must hold spoken words"})
	}

	task, err := a.PostMessage(ctx, p, bot, port.ChatMessage{Text: words})
	if err != nil {
		return port.VoiceMemo{}, fmt.Errorf("post voice memo: %w", err)
	}

	return port.VoiceMemo{Task: task, Text: words}, nil
}

// hear returns the words spoken in audio with owner's vault values masked,
// as every text voice makes of speech is: a value said aloud reaches no
// message, transcript or event (Invariant 1).
func (a *agent) hear(ctx context.Context, owner port.AccountID, audio port.Audio) (string, error) {
	if a.speech == nil {
		return "", port.ErrNoSpeech
	}

	words, err := a.speech.Transcribe(ctx, audio)
	if err != nil {
		return "", fmt.Errorf("transcribe: %w", err)
	}

	return a.scrubText(ctx, owner, words)
}

// scrubText returns text with owner's vault values masked.
func (a *agent) scrubText(ctx context.Context, owner port.AccountID, text string) (string, error) {
	s, err := a.scrubberOf(ctx, owner)
	if err != nil {
		return "", err
	}

	return s.text(text), nil
}

func (a *agent) Converse(ctx context.Context, p port.Principal, setup port.VoiceSetup, client port.VoiceClient) error {
	if err := a.voiceOffered(setup); err != nil {
		return fmt.Errorf("converse: %w", err)
	}

	if err := a.computers.lives.check(p); err != nil {
		return fmt.Errorf("converse: %w", err)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	defer a.computers.lives.onEnd(p, func() { cancel(errSessionEnded) })()

	c, after, err := a.openConversation(ctx, p, setup.Bot)
	if err != nil {
		return fmt.Errorf("converse: %w", err)
	}

	c.out = client.Send

	var helpers sync.WaitGroup
	defer helpers.Wait()
	defer cancel(nil)

	feed, inputs := make(chan port.Event), make(chan heardInput)
	helpers.Go(func() { a.follow(ctx, c.bot.ID, after, feed) })
	helpers.Go(func() { readInputs(ctx, client, inputs) })

	if setup.Mode == port.VoiceRealtime {
		err = c.talk(ctx, inputs, feed)
	} else {
		err = c.listen(ctx, inputs, feed)
	}

	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	return err
}

// voiceOffered refuses setup when it is invalid or the deployment cannot
// hold its conversation.
func (a *agent) voiceOffered(setup port.VoiceSetup) error {
	switch err := setup.Validate(); {
	case err != nil:
		return err
	case a.speech == nil:
		return port.ErrNoSpeech
	case setup.Mode == port.VoiceRealtime && a.realtime == nil:
		return port.ErrNoRealtime
	default:
		return nil
	}
}

// heardInput is one value of the client's Recv.
type heardInput struct {
	in  port.VoiceInput
	err error
}

// readInputs hands what the client sends to inputs, checked, until Recv
// fails or ctx ends.
func readInputs(ctx context.Context, client port.VoiceClient, inputs chan<- heardInput) {
	for {
		in, err := client.Recv(ctx)
		if err == nil {
			if err = in.Validate(); err != nil {
				err = fmt.Errorf("converse: %w", err)
			}
		}

		select {
		case inputs <- heardInput{in: in, err: err}:
		case <-ctx.Done():
			return
		}

		if err != nil {
			return
		}
	}
}

// conversation is one spoken conversation of p with one bot. Its loop,
// listen or talk, is the only goroutine that changes it.
type conversation struct {
	a   *agent
	p   port.Principal
	bot port.Bot
	id  port.VoiceSessionID

	// out is the client's send; sendMu makes one send at a time of the
	// loop's and the speaker's.
	sendMu sync.Mutex
	out    func(port.VoiceOutput) error

	// task is the bot's task the conversation follows, and open whether it
	// has not ended.
	task port.TaskID
	open bool
	// cards are the cards of the bot's tasks that wait for a decision.
	cards map[port.ApprovalID]port.ApprovalCard
	// shown is the state the client was last sent.
	shown port.VoiceStateChanged
}

// openConversation checks that the bot is p's and not archived, and reads
// where its events stand: the cards that wait, then the open task, which
// the conversation follows from the start; with none open it follows none,
// whichever task the events read last. It returns the Seq of the last
// event read, after which the conversation follows the bot's events live.
func (a *agent) openConversation(ctx context.Context, p port.Principal, bot port.BotID) (*conversation, int64, error) {
	c := &conversation{a: a, p: p, id: port.VoiceSessionID(rand.Text()), cards: map[port.ApprovalID]port.ApprovalCard{}}

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		b, err := ownedBot(ctx, tx, p, bot)
		if err != nil {
			return err
		}

		if b.Status == port.BotArchived {
			return errArchived
		}

		c.bot = b

		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	var after int64

	for {
		var full bool

		after, full, err = a.sendEvents(ctx, botStream(bot), after, func(e port.Event) error {
			c.track(e)

			return nil
		})
		if err != nil {
			return nil, 0, err
		}

		if !full {
			break
		}
	}

	c.task, c.open = "", false

	return c, after, c.followOpen(ctx)
}

// follow hands each event of bot's stream after after to feed as it
// commits, until ctx ends.
func (a *agent) follow(ctx context.Context, bot port.BotID, after int64, feed chan<- port.Event) {
	for {
		rang := a.bell.wait()

		var (
			full bool
			err  error
		)

		after, full, err = a.sendEvents(ctx, botStream(bot), after, func(e port.Event) error {
			select {
			case feed <- e:
				return nil
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		})
		if err != nil {
			return
		}

		if full {
			continue
		}

		select {
		case <-rang:
		case <-ctx.Done():
			return
		}
	}
}

// track keeps the cards that wait and whether the followed task is open,
// and returns the text an assistant message of the followed task posted,
// or empty for any other event.
func (c *conversation) track(e port.Event) string {
	if update, ok := trackers[e.Kind]; ok {
		return update(c, e.Payload)
	}

	return ""
}

// trackers update a conversation from the payloads of the events it
// follows. The payloads are the server's own, so one that does not decode
// changes nothing.
var trackers = map[port.EventKind]func(c *conversation, payload json.RawMessage) string{
	port.KindApprovalRequested: func(c *conversation, payload json.RawMessage) string {
		var card port.ApprovalCard
		if json.Unmarshal(payload, &card) == nil {
			c.cards[card.ID] = card
		}

		return ""
	},
	port.KindApprovalDecided: func(c *conversation, payload json.RawMessage) string {
		var d port.ApprovalDecided
		if json.Unmarshal(payload, &d) == nil {
			delete(c.cards, d.Approval)
		}

		return ""
	},
	// A bot has at most one task that has not ended, so a task that moves
	// to such a state is the bot's open task, which the conversation
	// follows wherever it started.
	port.KindTaskStateChanged: func(c *conversation, payload json.RawMessage) string {
		var s port.TaskStateChanged
		if json.Unmarshal(payload, &s) != nil {
			return ""
		}

		switch {
		case !s.To.Ended():
			c.task, c.open = s.Task, true
		case s.Task == c.task:
			c.open = false
		}

		return ""
	},
	port.KindMessagePosted: func(c *conversation, payload json.RawMessage) string {
		var m port.MessagePosted
		if json.Unmarshal(payload, &m) != nil || m.Task != c.task || m.From != port.MessageAssistant {
			return ""
		}

		return m.Text
	},
}

// waiting returns the card the followed task waits on, if any.
func (c *conversation) waiting() (port.ApprovalCard, bool) {
	for _, card := range c.cards {
		if c.open && card.Task == c.task {
			return card, true
		}
	}

	return port.ApprovalCard{}, false
}

// send sends out to the client.
func (c *conversation) send(out port.VoiceOutput) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()

	return c.out(out)
}

// show sends the client the state the conversation is in, when it changed.
func (c *conversation) show(speaking, busy bool) error {
	state := port.VoiceListening

	switch {
	case speaking:
		state = port.VoiceSpeaking
	case busy || c.open:
		state = port.VoiceThinking
	}

	now := port.VoiceStateChanged{State: state, Task: c.task}
	if now == c.shown {
		return nil
	}

	c.shown = now

	return c.send(now)
}

// post posts text, the person's words, to the bot as a message of the
// conversation's, and follows the task it joined or started.
func (c *conversation) post(ctx context.Context, text string) error {
	task, err := c.a.send(ctx, c.p, post{bot: c.bot.ID, text: text, actor: voiceStream(c.id), origin: port.OriginChat})
	if err != nil {
		return err
	}

	c.task, c.open = task, true

	return nil
}

// voiceCommand is a decision a conversation makes from what the person
// said: voiceDeny or voiceStop. There is no allow: a card is allowed only
// by a tap, through Approvals (Invariant 3).
type voiceCommand interface{ voiceCommand() }

// voiceDeny denies the card the followed task waits on.
type voiceDeny struct{}

// voiceStop stops the followed task.
type voiceStop struct{}

func (voiceDeny) voiceCommand() {}
func (voiceStop) voiceCommand() {}

// The functions a conversation offers a model for its commands; neither
// takes arguments, so no model names the card or task it acts on.
const (
	denyCardTool port.ToolName = "deny_card"
	stopTaskTool port.ToolName = "stop_task"
)

var noArguments = json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)

func commandSpecs(card port.ApprovalCard, waits bool) []port.ToolSpec {
	specs := []port.ToolSpec{{
		Name:        stopTaskTool,
		Description: "Stop the agent's task now, when the person says to stop it.",
		Parameters:  noArguments,
	}}

	if waits {
		specs = append(specs, port.ToolSpec{
			Name:        denyCardTool,
			Description: "Deny the call the agent's task waits to make, when the person says to deny it: " + card.Action + ": " + card.Target,
			Parameters:  noArguments,
		})
	}

	return specs
}

// commandOf returns the command a call of name is, and whether it is one.
func commandOf(name port.ToolName) (voiceCommand, bool) {
	switch name {
	case denyCardTool:
		return voiceDeny{}, true
	case stopTaskTool:
		return voiceStop{}, true
	default:
		return nil, false
	}
}

// do carries out cmd and returns what it did, in words for the model that
// asked. A command with nothing to act on does nothing.
func (c *conversation) do(ctx context.Context, cmd voiceCommand) (string, error) {
	switch cmd.(type) {
	case voiceDeny:
		return c.deny(ctx)
	case voiceStop:
		return c.stop(ctx)
	default:
		return "", fmt.Errorf("unknown voice command %T", cmd)
	}
}

func (c *conversation) stop(ctx context.Context) (string, error) {
	if !c.open {
		return "No task is under way.", nil
	}

	if err := c.a.stop(ctx, c.bot.ID, c.task, voiceStream(c.id)); err != nil {
		return "", err
	}

	c.open = false

	return "Stopped.", nil
}

// deny denies the card the followed task waits on as the person, and tells
// the client.
func (c *conversation) deny(ctx context.Context) (string, error) {
	card, ok := c.waiting()
	if !ok {
		return "No card waits for a decision.", nil
	}

	err := c.denyCard(ctx, card.ID)

	switch {
	case errors.Is(err, port.ErrConflict), errors.Is(err, port.ErrExpired):
		return "The card was decided already.", nil
	case err != nil:
		return "", err
	}

	delete(c.cards, card.ID)

	return "Denied.", c.send(port.VoiceDenied{Approval: card.ID})
}

// denyCard records the person's deny of card id, said in the conversation,
// as DecideApproval records a deny: only a card that a task of the
// conversation's bot, p's, waits on while it has not ended, only once, and
// a card that lapsed is denied by its expiry instead. Its verdict is deny
// whatever was said (Invariant 3).
func (c *conversation) denyCard(ctx context.Context, id port.ApprovalID) error {
	var lapsed bool

	err := c.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		rec, err := tx.Approval(ctx, id)
		if err != nil {
			return err
		}

		task, b, err := ownedTask(ctx, tx, c.p, rec.Card.Task)
		if err != nil || b.ID != c.bot.ID || task.Status.State.Ended() {
			return fmt.Errorf("approval %s is not a card the bot waits on: %w", id, port.ErrConflict)
		}

		if err := decidedBefore(rec); err != nil {
			return err
		}

		decision, _, err := personsDecision(c.p.Account.ID, rec.Card, port.ApprovalDecision{Verdict: port.VerdictDeny})
		if err != nil {
			return err
		}

		lapsed = decision.Source == port.DecidedOnExpiry

		if err := tx.DecideApproval(ctx, id, decision); err != nil {
			return err
		}

		return appendEvents(ctx, tx, voiceStream(c.id), decidedFact(b.ID, rec.Card, decision))
	})
	if err != nil {
		return err
	}

	c.a.wake(c.bot.ID)

	if lapsed {
		return fmt.Errorf("the card lapsed, which denied the call: %w", port.ErrExpired)
	}

	return nil
}

// recordUsage stores tokens as the usage of a call to model made by
// the conversation, which counts toward its account's month and no task's
// steps.
func (c *conversation) recordUsage(ctx context.Context, model port.ModelRef, tokens port.TokenUsage) error {
	usage := port.UsageRecord{Bot: c.bot.ID, Account: c.bot.Owner, Session: c.id, Model: model, Tokens: tokens}

	return c.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.RecordUsage(ctx, time.Now(), usage); err != nil {
			return err
		}

		return appendEvents(ctx, tx, voiceStream(c.id), fact{botStream(c.bot.ID), usage})
	})
}

// budgetReached reports whether the bot's owner has used the month's
// budget.
func (c *conversation) budgetReached(ctx context.Context) (bool, error) {
	var month port.UsageSummary

	err := c.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		month, err = c.a.monthUsage(ctx, tx, c.bot.Owner, time.Now())

		return err
	})

	return month.Reached, err
}

// sentences splits text into the sentences it is spoken in: each ends at a
// full stop, question or exclamation mark followed by a space or the end,
// or at a line break.
func sentences(text string) []string {
	var (
		out   []string
		start int
	)

	runes := []rune(text)
	for i, r := range runes {
		end := r == '\n' || strings.ContainsRune(".!?。！？", r) && (i+1 == len(runes) || unicode.IsSpace(runes[i+1]))
		if !end {
			continue
		}

		if s := strings.TrimSpace(string(runes[start : i+1])); s != "" {
			out = append(out, s)
		}

		start = i + 1
	}

	if s := strings.TrimSpace(string(runes[start:])); s != "" {
		out = append(out, s)
	}

	return out
}
