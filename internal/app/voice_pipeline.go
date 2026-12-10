package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"gosuda.org/dalbang/internal/port"
)

const (
	// voiceIntentInstructions are what the intent call of a pipeline
	// conversation reads: it only tells a command from words for the agent.
	voiceIntentInstructions = "The person is talking with their bot's agent while it works on a task. " +
		"Their words follow. Call stop_task only when they say to stop the task, and deny_card only when they " +
		"say to deny or refuse what it asks to do. Anything else is a message for the agent: call no function " +
		"and answer with an empty text."
	// maxIntentTokens caps the intent call's answer, which is one call or
	// none.
	maxIntentTokens = 256
)

// listen holds a pipeline conversation: each utterance is transcribed and
// becomes a command or a message to the bot, and each answer of the bot's
// followed task is spoken sentence by sentence as it is posted.
func (c *conversation) listen(ctx context.Context, inputs <-chan heardInput, feed <-chan port.Event) error {
	l := &voiceListener{c: c, sp: &speaker{c: c, done: make(chan spokeReply)}}
	defer l.sp.stop()

	for {
		if err := c.show(l.sp.current != nil, false); err != nil {
			return err
		}

		if err := l.step(ctx, inputs, feed); err != nil {
			return err
		}
	}
}

// step handles the next thing that happens.
func (l *voiceListener) step(ctx context.Context, inputs <-chan heardInput, feed <-chan port.Event) error {
	select {
	case h := <-inputs:
		return l.input(ctx, h)
	case e := <-feed:
		return l.c.answer(ctx, l.sp, e)
	case d := <-l.sp.done:
		return l.sp.finished(ctx, d)
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// voiceListener is the state of a pipeline conversation: what the person has
// said of the utterance under way, and the speaker of the bot's answers.
type voiceListener struct {
	c     *conversation
	sp    *speaker
	heard port.Audio
}

func (l *voiceListener) input(ctx context.Context, h heardInput) error {
	if h.err != nil {
		return h.err
	}

	switch in := h.in.(type) {
	case port.VoiceAudio:
		l.heard = append(l.heard, in.Audio...)
		if err := (port.Recording{Audio: l.heard}).Validate(); err != nil {
			return fmt.Errorf("converse: %w", err)
		}
	case port.VoiceEndOfSpeech:
		if len(l.heard) == 0 {
			return nil
		}

		heard := l.heard
		l.heard = nil

		return l.c.utterance(ctx, heard, l.sp.current != nil)
	case port.VoiceBargeIn:
		return l.sp.silence(in.Reply)
	case port.VoicePlayed:
	}

	return nil
}

// answer tracks e, and has an answer of the followed task spoken.
func (c *conversation) answer(ctx context.Context, sp *speaker, e port.Event) error {
	text := c.track(e)
	if text == "" {
		return nil
	}

	text, err := c.a.scrubText(ctx, c.bot.Owner, text)
	if err != nil {
		return err
	}

	sp.queue = append(sp.queue, text)

	return sp.next(ctx)
}

// utterance turns what the person said into a command or a message. While
// the bot's task has not ended, the intent call decides whether the words
// stop it or deny its card; otherwise, and when they do neither, they are
// posted as the person's message.
func (c *conversation) utterance(ctx context.Context, audio port.Audio, speaking bool) error {
	if err := c.show(speaking, true); err != nil {
		return err
	}

	words, err := c.a.hear(ctx, c.bot.Owner, audio)
	if err != nil {
		return err
	}

	if strings.TrimSpace(words) == "" {
		return nil
	}

	if err := c.followOpen(ctx); err != nil {
		return err
	}

	if c.open {
		cmd, err := c.intent(ctx, words)
		if err != nil {
			return err
		}

		if cmd != nil {
			_, err := c.do(ctx, cmd)

			return err
		}
	}

	return c.post(ctx, words)
}

// followOpen follows the bot's open task, which a message from another
// device may have started since the conversation opened, and the card it
// waits on, which it may have raised while the loop was busy with an
// utterance and read no event. It reads both from storage, so the words
// about to be classified meet the state of the bot as it is.
func (c *conversation) followOpen(ctx context.Context) error {
	return c.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		c.card = nil

		open, err := tx.OpenTask(ctx, c.bot.ID)

		switch {
		case err == nil:
			c.task, c.open = open.ID, true
		case errors.Is(err, port.ErrNotFound):
			c.open = false

			return nil
		default:
			return err
		}

		c.card, err = waitingCard(ctx, tx, open.ID)

		return err
	})
}

// waitingCard returns the first card of task that waits for a decision, nil
// for none: its call awaits approval and no decision is stored. The runner
// moves the call on after it stores the decision, so the call alone does
// not tell.
func waitingCard(ctx context.Context, tx port.RepoTx, task port.TaskID) (*port.ApprovalCard, error) {
	calls, err := tx.ToolCalls(ctx, task)
	if err != nil {
		return nil, err
	}

	for _, call := range calls {
		if call.Status != port.CallAwaitingApproval {
			continue
		}

		rec, err := tx.Approval(ctx, call.Approval)
		if err != nil {
			return nil, err
		}

		if rec.Decision == nil {
			return &rec.Card, nil
		}
	}

	return nil, nil
}

// intent asks the bot's model whether words stop the task or deny the card
// it waits on, offering only those two functions, and returns the command,
// nil for neither. Its tokens are the conversation's, so they count toward
// the month and no task's steps. Under a reached budget, on a model the
// deployment no longer offers, or when the model fails, it decides nothing,
// and the words go to the agent as a message rather than being lost.
func (c *conversation) intent(ctx context.Context, words string) (voiceCommand, error) {
	if !c.a.offered(c.bot.Model) {
		return nil, nil
	}

	// The intent call takes no spending slot: a turn of the task holds it
	// while it thinks, which is when the person says to stop it.
	if reached, err := c.budgetReached(ctx); err != nil || reached {
		return nil, err
	}

	req := port.ModelRequest{
		Model:           c.bot.Model,
		Instructions:    voiceIntentInstructions,
		Transcript:      []port.Message{userMessage(words)},
		Tools:           commandSpecs(c.card),
		MaxOutputTokens: maxIntentTokens,
	}

	calls, usage, err := c.askIntent(ctx, req)
	if err != nil || calls == nil {
		return nil, err
	}

	if err := c.recordUsage(ctx, c.bot.Model, usage); err != nil {
		return nil, err
	}

	return chosen(calls, c.card != nil), nil
}

// chosen returns the command of the first call that names one offered,
// deny_card only while a card waits, or nil.
func chosen(calls []port.ToolName, waits bool) voiceCommand {
	for _, name := range calls {
		if cmd, ok := commandOf(name); ok && (name != denyCardTool || waits) {
			return cmd
		}
	}

	return nil
}

// askIntent makes the intent call req and returns the functions it called,
// an empty list for none, and its tokens. A model that fails answers nil:
// the words then go to the agent rather than being lost.
func (c *conversation) askIntent(ctx context.Context, req port.ModelRequest) ([]port.ToolName, port.TokenUsage, error) {
	calls := []port.ToolName{}

	var usage port.TokenUsage

	for e, err := range c.a.model.Generate(ctx, req) {
		if err != nil {
			if ctx.Err() != nil {
				return nil, usage, context.Cause(ctx)
			}

			slog.WarnContext(ctx, "the intent call of a conversation failed; the words go to the agent", "bot", c.bot.ID, "err", err)

			return nil, usage, nil
		}

		switch e := e.(type) {
		case port.ToolCallPart:
			calls = append(calls, e.Call.Name)
		case port.TokenUsage:
			usage = e
		}
	}

	return calls, usage, nil
}

// speaker speaks a pipeline conversation's replies one at a time, each on
// a goroutine of its own, so the conversation listens while it speaks.
type speaker struct {
	c     *conversation
	queue []string
	// current is the reply being spoken, nil for none.
	current *spokenReply
	done    chan spokeReply
	wg      sync.WaitGroup
}

type spokenReply struct {
	id     port.VoiceReplyID
	cancel context.CancelFunc
	// spoke is set once audio of the reply went to the client, which is
	// what announces it there, and ended once its reply_end did. A reply
	// never announced gets no reply_end, and one that ended no silence
	// (docs/api.md, Server frames). The conversation's sendMu guards both.
	spoke, ended bool
}

// spokeReply is the end of a reply's speaking.
type spokeReply struct {
	id  port.VoiceReplyID
	err error
}

// next starts the reply first in the queue when none is being spoken.
func (s *speaker) next(ctx context.Context) error {
	if s.current != nil || len(s.queue) == 0 {
		return nil
	}

	text := s.queue[0]
	s.queue = s.queue[1:]

	live, cancel := context.WithCancel(ctx)
	r := &spokenReply{id: port.VoiceReplyID(rand.Text()), cancel: cancel}
	s.current = r

	if err := s.c.show(true, false); err != nil {
		return err
	}

	s.wg.Go(func() {
		err := s.c.speak(live, r, text)

		select {
		case s.done <- spokeReply{id: r.id, err: err}:
		case <-live.Done():
		}
	})

	return nil
}

// finished ends the reply d names and starts the next. Speech that failed
// ends the conversation.
func (s *speaker) finished(ctx context.Context, d spokeReply) error {
	if s.current == nil || s.current.id != d.id {
		return nil
	}

	s.current.cancel()
	s.current = nil

	if d.err != nil {
		return d.err
	}

	return s.next(ctx)
}

// silence stops reply, the person spoke over it, and drops the replies
// queued after it; the task goes on.
func (s *speaker) silence(reply port.VoiceReplyID) error {
	if s.current == nil || s.current.id != reply {
		return nil
	}

	r := s.current
	r.cancel()
	s.current, s.queue = nil, nil

	s.c.sendMu.Lock()
	defer s.c.sendMu.Unlock()

	if !r.spoke || r.ended {
		return nil
	}

	return s.c.out(port.VoiceSilence{Reply: reply})
}

// stop stops the reply being spoken and waits for its goroutine.
func (s *speaker) stop() {
	if s.current != nil {
		s.current.cancel()
	}

	s.wg.Wait()
}

// speak speaks text as reply r one sentence at a time: the audio of each
// goes to the client as it arrives, before the next is asked for. A reply
// silenced, live ended, is no failure.
func (c *conversation) speak(live context.Context, r *spokenReply, text string) error {
	for _, s := range sentences(text) {
		for audio, err := range c.a.speech.Speak(live, s) {
			if live.Err() != nil {
				return nil
			}

			if err != nil {
				return fmt.Errorf("speak: %w", err)
			}

			if err := c.sendReply(live, r, port.VoiceSpeech{Reply: r.id, Audio: audio}); err != nil {
				return err
			}
		}
	}

	return c.sendReply(live, r, port.VoiceReplyEnd{Reply: r.id})
}

// sendReply sends out, audio or the end of reply r, unless live has ended,
// checked under the send lock: once a reply is silenced, nothing of it
// follows the silence. An end goes only to a reply whose audio went.
func (c *conversation) sendReply(live context.Context, r *spokenReply, out port.VoiceOutput) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()

	_, end := out.(port.VoiceReplyEnd)

	switch {
	case live.Err() != nil, end && !r.spoke:
		return nil
	case end:
		r.ended = true
	default:
		r.spoke = true
	}

	return c.out(out)
}
