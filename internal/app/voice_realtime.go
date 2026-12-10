package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// voiceRealtimeInstructions follow the bot's instructions and memory in a
// realtime session's instructions.
const voiceRealtimeInstructions = "\n\n# Talking by voice\n" +
	"You are the bot's voice, talking with the person. You do no work yourself: hand every task, question or " +
	"request for action to the agent with ask_agent, in the person's words, and tell the person what the " +
	"agent answers, which reaches you as a note. When the agent's task waits on a card, tell the person what " +
	"it asks to do: only the person can allow it, by tapping it, and you never can. Call deny_card only when " +
	"the person says to deny it, and stop_task only when they say to stop the task."

const askAgentTool port.ToolName = "ask_agent"

// askAgentArgs are the arguments of ask_agent.
type askAgentArgs struct {
	Message string `json:"message"`
}

func realtimeTools() []port.ToolSpec {
	return []port.ToolSpec{
		{
			Name:        askAgentTool,
			Description: "Hand the person's request to the agent, which does the work and answers later.",
			Parameters: json.RawMessage(`{"type":"object","properties":{"message":{"type":"string",` +
				`"description":"What the person asks, in their words."}},"required":["message"],"additionalProperties":false}`),
		},
		{Name: stopTaskTool, Description: "Stop the agent's task now, when the person says to stop it.", Parameters: noArguments},
		{Name: denyCardTool, Description: "Deny the call the agent's task waits to make, when the person says to deny it.", Parameters: noArguments},
	}
}

// spokenLine is one reply of the realtime model as the person's client
// plays it.
type spokenLine struct {
	item  port.RealtimeItemID
	reply port.VoiceReplyID
	// spoken is the audio the model made of it, sent the audio forwarded
	// to the client.
	spoken, sent time.Duration
	// silenced is set once the person interrupted it, done once its
	// transcript came, and reported once the client said how much it
	// played.
	silenced, done, reported bool
	transcript               string
	played                   time.Duration
}

// talker is the state of a realtime conversation.
type talker struct {
	c       *conversation
	session port.RealtimeSession
	lines   map[port.RealtimeItemID]*spokenLine
	replies map[port.VoiceReplyID]*spokenLine
	// current is the line being spoken, nil for none.
	current *spokenLine
}

// realtimeOutput is one value of RealtimeSession.Recv.
type realtimeOutput struct {
	out port.RealtimeOutput
	err error
}

// talk holds a realtime conversation: the realtime model talks with the
// person and hands each task to the bot's agent through ask_agent, whose
// answers and cards it is told as notes.
func (c *conversation) talk(ctx context.Context, inputs <-chan heardInput, feed <-chan port.Event) error {
	session, err := c.dial(ctx)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	outputs := make(chan realtimeOutput)
	t := &talker{c: c, session: session, lines: map[port.RealtimeItemID]*spokenLine{}, replies: map[port.VoiceReplyID]*spokenLine{}}

	var receiving sync.WaitGroup
	defer receiving.Wait()
	defer func() { _ = session.Close() }()
	defer cancel()
	defer t.logUnreported(context.WithoutCancel(ctx))

	receiving.Go(func() { t.receive(ctx, outputs) })

	for {
		if err := c.show(t.current != nil, false); err != nil {
			return err
		}

		if err := t.step(ctx, inputs, outputs, feed); err != nil {
			return err
		}
	}
}

// dial opens the conversation's realtime session, once the budget allows.
func (c *conversation) dial(ctx context.Context) (port.RealtimeSession, error) {
	if err := c.withinBudget(ctx); err != nil {
		return nil, err
	}

	instructions, err := c.realtimeInstructions(ctx)
	if err != nil {
		return nil, err
	}

	session, err := c.a.realtime.Dial(ctx, port.RealtimeSetup{Instructions: instructions, Tools: realtimeTools()})
	if err != nil {
		return nil, fmt.Errorf("dial the realtime model: %w", err)
	}

	return session, nil
}

// step handles the next thing that happens.
func (t *talker) step(ctx context.Context, inputs <-chan heardInput, outputs <-chan realtimeOutput, feed <-chan port.Event) error {
	select {
	case h := <-inputs:
		return t.input(ctx, h)
	case o := <-outputs:
		if o.err != nil {
			return fmt.Errorf("realtime: %w", o.err)
		}

		return t.output(ctx, o.out)
	case e := <-feed:
		return t.note(ctx, e)
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// withinBudget fails with ErrVoiceBudget once the bot's owner has used the
// month's budget.
func (c *conversation) withinBudget(ctx context.Context) error {
	reached, err := c.budgetReached(ctx)

	switch {
	case err != nil:
		return err
	case reached:
		return port.ErrVoiceBudget
	default:
		return nil
	}
}

// receive hands what the session receives to outputs until Recv fails or
// ctx ends.
func (t *talker) receive(ctx context.Context, outputs chan<- realtimeOutput) {
	for {
		out, err := t.session.Recv(ctx)

		select {
		case outputs <- realtimeOutput{out: out, err: err}:
		case <-ctx.Done():
			return
		}

		if err != nil {
			return
		}
	}
}

// realtimeInstructions are the bot's instructions and what a turn reads of
// its memory, then how to talk.
func (c *conversation) realtimeInstructions(ctx context.Context) (string, error) {
	var (
		mem     memoryOf
		entries []port.MemoryEntry
	)

	err := c.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		if mem, err = memoryOfBot(ctx, tx, c.bot); err != nil {
			return err
		}

		entries, err = tx.MemoryEntries(ctx, mem.bot)

		return err
	})
	if err != nil {
		return "", fmt.Errorf("read the bot's memory: %w", err)
	}

	memory, err := recallFrom(entries, mem.header)
	if err != nil {
		return "", err
	}

	return c.bot.Instructions + memory.text + voiceRealtimeInstructions, nil
}

func (t *talker) input(ctx context.Context, h heardInput) error {
	if h.err != nil {
		return h.err
	}

	switch in := h.in.(type) {
	case port.VoiceAudio:
		return t.send(ctx, port.RealtimeAudio(in))
	case port.VoiceBargeIn:
		l, ok := t.replies[in.Reply]
		if !ok {
			return nil
		}

		if err := t.interrupt(ctx, l); err != nil {
			return err
		}

		return t.played(ctx, l, in.Played)
	case port.VoicePlayed:
		l, ok := t.replies[in.Reply]
		if !ok {
			return nil
		}

		return t.played(ctx, l, in.Played)
	case port.VoiceEndOfSpeech:
	}

	return nil
}

func (t *talker) send(ctx context.Context, in port.RealtimeInput) error {
	if err := t.session.Send(ctx, in); err != nil {
		return fmt.Errorf("realtime: %w", err)
	}

	return nil
}

// interrupt silences l, which the person spoke over, and stops the model
// making the rest of it.
func (t *talker) interrupt(ctx context.Context, l *spokenLine) error {
	if l.silenced {
		return nil
	}

	l.silenced = true
	if t.current == l {
		t.current = nil
	}

	// A line whose reply_end the client has holds every piece of it, and
	// the client reading the frames takes a silence only for the reply
	// started last.
	if l.done {
		return nil
	}

	if err := t.c.send(port.VoiceSilence{Reply: l.reply}); err != nil {
		return err
	}

	return t.send(ctx, port.RealtimeCancel{})
}

// played takes the client's report that it played l for played: the model
// forgets what the person did not hear of the line, and the line is logged
// once its transcript is in. A line need not have been silenced to be cut
// short: a silence names only the line being spoken, and the client stops
// every reply it holds. An unsilenced line is reported only after its
// reply_end, so all it holds is known.
func (t *talker) played(ctx context.Context, l *spokenLine, played time.Duration) error {
	if l.reported {
		return nil
	}

	l.played, l.reported = played, true

	playback, err := port.NewPlayback(l.spoken, l.sent)
	if err != nil {
		return err
	}

	// A silenced line can still grow, by audio the cancel did not stop in
	// time, so it is cut whatever it holds now.
	if heard := playback.Heard(played); l.silenced || heard < l.spoken {
		if err := t.send(ctx, port.RealtimeTruncate{Item: l.item, Heard: heard}); err != nil {
			return err
		}
	}

	return t.logLine(ctx, l)
}

// logLine logs l as voice.transcript once both its transcript and what the
// client played of it are known, cut at what the person heard.
func (t *talker) logLine(ctx context.Context, l *spokenLine) error {
	if !l.done || !l.reported {
		return nil
	}

	delete(t.lines, l.item)
	delete(t.replies, l.reply)

	playback, err := port.NewPlayback(l.spoken, l.sent)
	if err != nil {
		return err
	}

	return t.c.logTranscript(ctx, port.MessageAssistant, l.transcript, func(masked string) (string, bool) {
		return playback.HeardText(masked, l.played)
	})
}

// logUnreported logs each line whose transcript came but whose playing the
// client never reported, as the conversation ended: as far as it was sent.
func (t *talker) logUnreported(ctx context.Context) {
	for _, l := range t.lines {
		if l.done {
			l.played, l.reported = l.sent, true
			_ = t.logLine(ctx, l)
		}
	}
}

// line returns the line of item, starting a reply for a new one.
func (t *talker) line(item port.RealtimeItemID) *spokenLine {
	if l, ok := t.lines[item]; ok {
		return l
	}

	l := &spokenLine{item: item, reply: port.VoiceReplyID(rand.Text())}
	t.lines[item], t.replies[l.reply] = l, l
	t.current = l

	return l
}

func (t *talker) output(ctx context.Context, o port.RealtimeOutput) error {
	switch out := o.(type) {
	case port.RealtimeSpeech:
		return t.speech(out)
	case port.RealtimeSpeechDone:
		return t.speechDone(ctx, out)
	case port.RealtimePersonSaid:
		return t.c.logTranscript(ctx, port.MessageUser, out.Text, nil)
	case port.RealtimeSpeechStarted:
		return t.bargeIn(ctx)
	case port.RealtimeToolCall:
		return t.answerCall(ctx, out)
	case port.TokenUsage:
		return t.spent(ctx, out)
	case port.RealtimeRefused:
		// A provider whose turn detection already ended the reply refuses
		// the cancel of a barge-in; what it refuses changes nothing here.
		slog.InfoContext(ctx, "the realtime model refused an input", "bot", t.c.bot.ID, "code", out.Code)

		return nil
	case port.RealtimeReplyFailed:
		return t.replyFailed()
	default:
		return fmt.Errorf("realtime: unknown output %T", o)
	}
}

// bargeIn starts the person's turn, as the provider heard them start to
// speak: the provider replies to it, so the budget must allow it, and the
// line being spoken is interrupted.
func (t *talker) bargeIn(ctx context.Context) error {
	if err := t.c.withinBudget(ctx); err != nil {
		return err
	}

	if t.current == nil {
		return nil
	}

	return t.interrupt(ctx, t.current)
}

func (t *talker) answerCall(ctx context.Context, call port.RealtimeToolCall) error {
	result, err := t.call(ctx, call)
	if err != nil {
		return err
	}

	// The model replies to the result, so the budget must allow it.
	if err := t.c.withinBudget(ctx); err != nil {
		return err
	}

	return t.send(ctx, port.RealtimeToolResult{Call: call.Call, Output: result})
}

// spent records the tokens of one reply as the conversation's, and ends
// the conversation once they reach the budget.
func (t *talker) spent(ctx context.Context, tokens port.TokenUsage) error {
	if err := t.c.recordUsage(ctx, t.c.a.realtime.Model(), tokens); err != nil {
		return err
	}

	return t.c.withinBudget(ctx)
}

// speech forwards the audio of a line to the client. Audio of a line whose
// transcript ended it has no reply left to go in, since its reply_end went
// out, so it is dropped.
func (t *talker) speech(out port.RealtimeSpeech) error {
	l := t.line(out.Item)
	if l.done {
		return nil
	}

	if err := t.c.show(!l.silenced, false); err != nil {
		return err
	}

	length := out.Audio.Duration()
	l.spoken += length

	if l.silenced {
		return nil
	}

	l.sent += length

	return t.c.send(port.VoiceSpeech{Reply: l.reply, Audio: out.Audio})
}

// replyFailed ends the line under way, which the provider ended as failed:
// the client plays what it got, and the line, whose transcript never
// comes, is not logged.
func (t *talker) replyFailed() error {
	l := t.current
	if l == nil {
		return nil
	}

	t.current = nil
	delete(t.lines, l.item)
	delete(t.replies, l.reply)

	if l.silenced {
		return nil
	}

	return t.c.send(port.VoiceReplyEnd{Reply: l.reply})
}

func (t *talker) speechDone(ctx context.Context, out port.RealtimeSpeechDone) error {
	l := t.line(out.Item)
	l.done, l.transcript = true, out.Transcript

	if t.current == l {
		t.current = nil
	}

	switch {
	case l.spoken == 0:
		// A line with no audio was not heard.
		l.played, l.reported = 0, true
	case !l.silenced:
		if err := t.c.send(port.VoiceReplyEnd{Reply: l.reply}); err != nil {
			return err
		}
	}

	return t.logLine(ctx, l)
}

// call answers the model's call of one of the session's functions. A name
// the session does not offer decides nothing.
func (t *talker) call(ctx context.Context, call port.RealtimeToolCall) (string, error) {
	if call.Name == askAgentTool {
		return t.askAgent(ctx, call.Arguments)
	}

	if cmd, ok := commandOf(call.Name); ok {
		// A task that waits to start, for the account's spending slot or
		// for the bot's last runner to end, has logged no change of state
		// for the conversation to follow.
		if err := t.c.followOpen(ctx); err != nil {
			return "", err
		}

		return t.c.do(ctx, cmd)
	}

	return fmt.Sprintf("There is no function named %q.", call.Name), nil
}

// askAgent posts the message of args to the bot as the person's, and
// answers at once: the agent's answer comes later, as a note.
func (t *talker) askAgent(ctx context.Context, args json.RawMessage) (string, error) {
	said, problem := handOffMessage(args)
	if problem != "" {
		return problem, nil
	}

	message, err := t.c.a.scrubText(ctx, t.c.bot.Owner, said)
	if err != nil {
		return "", err
	}

	if err := t.c.post(ctx, message); err != nil {
		return "", err
	}

	return "The agent has the request. Its answer will reach you as a note.", nil
}

// handOffMessage returns the message of ask_agent's args, or what is
// wrong with them, for the model to read.
func handOffMessage(args json.RawMessage) (message, problem string) {
	var a askAgentArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return "", "ask_agent takes the person's request as message: " + err.Error()
	}

	if a.Message == "" {
		return "", "ask_agent needs the person's request as message."
	}

	return a.Message, ""
}

// note tracks e and tells the model an answer of the followed task, or a
// card it raised, and has it speak. Each is a response, which the budget
// must allow.
func (t *talker) note(ctx context.Context, e port.Event) error {
	text := t.c.track(e)

	switch {
	case text != "":
		text = "The agent answered: " + text
	case e.Kind == port.KindApprovalRequested:
		card, ok := t.c.raised(e.Payload)
		if !ok {
			return nil
		}

		text = "The agent's task waits for the person to decide on a call: " + card.Action + ": " + card.Target
	default:
		return nil
	}

	if err := t.c.withinBudget(ctx); err != nil {
		return err
	}

	text, err := t.c.a.scrubText(ctx, t.c.bot.Owner, text)
	if err != nil {
		return err
	}

	return t.send(ctx, port.RealtimeNote{Text: text, Respond: true})
}

// raised returns the card an approval.requested payload holds, when the
// followed task raised it.
func (c *conversation) raised(payload json.RawMessage) (port.ApprovalCard, bool) {
	var card port.ApprovalCard
	if err := json.Unmarshal(payload, &card); err != nil {
		return port.ApprovalCard{}, false
	}

	return card, card.Task == c.task
}

// logTranscript logs one line of the conversation with the owner's vault
// values masked, then cut by heard to what the person heard of it, if
// heard is not nil. The cut comes after the mask, which matches only whole
// values, so no cut shows part of a value.
func (c *conversation) logTranscript(ctx context.Context, from port.MessageRole, text string, heard func(masked string) (string, bool)) error {
	text, err := c.a.scrubText(ctx, c.bot.Owner, text)
	if err != nil {
		return err
	}

	var cut bool
	if heard != nil {
		text, cut = heard(text)
	}

	line := port.VoiceTranscript{Session: c.id, From: from, Text: text, Cut: cut}

	return c.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return appendEvents(ctx, tx, voiceStream(c.id), fact{botStream(c.bot.ID), line})
	})
}
