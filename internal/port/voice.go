package port

import (
	"context"
	"errors"
	"time"
)

// Voice is how a person talks with a bot. Every use case fails with
// ErrNoSpeech on a server without a speech endpoint, and a bot that is not
// p's fails with ErrNotFound, as Chat does. A failure of the speech endpoint
// or the realtime model wraps ErrUnavailable as Speech says.
//
// Voice may stop a task or deny its card, never allow one (Invariant 3): no
// input of Converse carries a decision, and the only decisions its
// conversation makes from what the person says are a deny of the card the
// bot's task waits on and a stop of that task. A deny by voice is the
// person's decision, logged with the conversation as its actor; an allow
// takes a tap on the card, through Approvals.
type Voice interface {
	// Dictate returns the words spoken in rec, for p to edit before posting
	// them. It logs and keeps nothing.
	Dictate(ctx context.Context, p Principal, rec Recording) (string, error)

	// PostVoiceMemo posts the words spoken in rec to p's bot as PostMessage
	// posts text, and fails as it does; the audio is not kept. A recording
	// that holds no words fails with an *InvalidError for the field audio.
	PostVoiceMemo(ctx context.Context, p Principal, bot BotID, rec Recording) (VoiceMemo, error)

	// Converse holds one spoken conversation of p with the bot setup names,
	// taking what the person's client sends from client.Recv and sending it
	// what to play and show through client.Send.
	//
	// In VoicePipeline, each utterance, ended by VoiceEndOfSpeech, is
	// transcribed and posted to the bot as PostMessage posts text, so it
	// joins or starts the bot's task, and each answer of the bot is spoken
	// sentence by sentence as it is posted. In VoiceRealtime, the realtime
	// model talks with the person, starting from the bot's instructions and
	// memory, and hands every task to the bot's agent through one tool,
	// whose message is posted as the person's; it speaks the agent's
	// answers, and each line it or the person speaks is logged as
	// voice.transcript, a line the person interrupted cut at what they
	// heard. Either way the bot's own agent turn does the work, under every
	// rule a typed message's task runs under, and outside content the
	// conversation passes on taints the turns that follow it (Invariant 5),
	// as it does in the bot's transcript.
	//
	// VoiceBargeIn stops the reply being spoken; the task goes on. Saying to
	// stop the task, or to deny the card it waits on, does what StopTask, or
	// a person's deny, does.
	//
	// Converse returns when ctx ends, with its cause; when the client's
	// Recv or Send fails, with that error; with ErrNoRealtime for VoiceRealtime on a
	// server without a realtime model; with ErrConflict when the bot is
	// archived; and with ErrUnauthenticated when p's session ends, as
	// LiveView's uses do.
	Converse(ctx context.Context, p Principal, setup VoiceSetup, client VoiceClient) error
}

// VoiceClient is the person's client in one conversation, as an inbound
// adapter carries it. Converse calls Recv on one goroutine and Send on
// another, and neither on two at once; it has both return before it does.
type VoiceClient interface {
	// Recv returns the next thing the client sends, or the cause of ctx
	// once ctx ends.
	Recv(ctx context.Context) (VoiceInput, error)

	// Send sends out to the client, which is Send's to keep.
	Send(out VoiceOutput) error
}

// VoiceMemo is a posted voice memo: the task its words joined or started,
// and the words.
type VoiceMemo struct {
	Task TaskID
	Text string
}

// VoiceMode is how a conversation turns speech into the bot's work.
type VoiceMode string

const (
	// VoicePipeline: the speech endpoint transcribes each utterance, the bot
	// answers it, and the speech endpoint speaks the answer.
	VoicePipeline VoiceMode = "pipeline"
	// VoiceRealtime: a realtime model talks with the person and hands the
	// tasks to the bot.
	VoiceRealtime VoiceMode = "realtime"
)

// VoiceSetup is which bot a conversation is with, and in which mode.
type VoiceSetup struct {
	Bot  BotID
	Mode VoiceMode
}

// Validate rejects an unknown mode.
func (s VoiceSetup) Validate() error {
	if s.Mode != VoicePipeline && s.Mode != VoiceRealtime {
		return &InvalidError{Field: "mode", Reason: "must be pipeline or realtime"}
	}

	return nil
}

// VoiceReplyID names one spoken reply of a conversation; like the other IDs
// it is opaque.
type VoiceReplyID string

// VoiceSessionID names one conversation, as voice.transcript and the actor
// of a deny by voice name it; like the other IDs it is opaque.
type VoiceSessionID string

// VoiceInput is one thing a person's client sends during a conversation:
// VoiceAudio, VoiceEndOfSpeech, VoiceBargeIn or VoicePlayed. None carries a
// decision.
type VoiceInput interface {
	Validate() error
	voiceInput()
}

// maxVoiceChunk bounds one VoiceAudio: a client sends what it records as it
// records it, so a second of it is already slow.
const maxVoiceChunk = time.Second

// VoiceAudio is the next piece of what the person says.
type VoiceAudio struct {
	Audio Audio
}

// VoiceEndOfSpeech ends the person's utterance in VoicePipeline; the realtime
// model finds where utterances end itself and ignores it.
type VoiceEndOfSpeech struct{}

// VoiceBargeIn says the person spoke over Reply, or tapped to stop it, after
// the client played Played of it: the reply stops.
type VoiceBargeIn struct {
	Reply  VoiceReplyID
	Played time.Duration
}

// VoicePlayed says the client played Played of Reply and stopped, at its end
// or after VoiceSilence.
type VoicePlayed struct {
	Reply  VoiceReplyID
	Played time.Duration
}

// Validate rejects audio that is empty, holds half a sample, or lasts longer
// than a second.
func (v VoiceAudio) Validate() error { return v.Audio.check("audio", maxVoiceChunk) }

func (VoiceEndOfSpeech) Validate() error { return nil }

// Validate rejects a missing reply and a negative time played.
func (b VoiceBargeIn) Validate() error { return checkPlayed(b.Reply, b.Played) }

// Validate rejects a missing reply and a negative time played.
func (p VoicePlayed) Validate() error { return checkPlayed(p.Reply, p.Played) }

func checkPlayed(reply VoiceReplyID, played time.Duration) error {
	var negative error
	if played < 0 {
		negative = &InvalidError{Field: "played_ms", Reason: "must be 0 or more"}
	}

	return errors.Join(required("reply_id", string(reply)), negative)
}

func (VoiceAudio) voiceInput()       {}
func (VoiceEndOfSpeech) voiceInput() {}
func (VoiceBargeIn) voiceInput()     {}
func (VoicePlayed) voiceInput()      {}

// VoiceOutput is one thing a conversation sends the person's client:
// VoiceStateChanged, VoiceSpeech, VoiceReplyEnd, VoiceSilence or
// VoiceDenied.
type VoiceOutput interface{ voiceOutput() }

// VoiceState is what a conversation is doing, for the client to show.
type VoiceState string

const (
	// VoiceListening: waiting for the person to speak.
	VoiceListening VoiceState = "listening"
	// VoiceThinking: the person's words are being transcribed or answered.
	VoiceThinking VoiceState = "thinking"
	// VoiceSpeaking: a reply is being spoken.
	VoiceSpeaking VoiceState = "speaking"
)

// VoiceStateChanged says the conversation is now in State. Task is the
// bot's task the conversation follows, empty before its first.
type VoiceStateChanged struct {
	State VoiceState
	Task  TaskID
}

// VoiceSpeech is the next piece of the audio of Reply, to play in order.
type VoiceSpeech struct {
	Reply VoiceReplyID
	Audio Audio
}

// VoiceReplyEnd says every piece of Reply was sent; the client reports
// VoicePlayed once it has played them.
type VoiceReplyEnd struct {
	Reply VoiceReplyID
}

// VoiceSilence tells the client to stop playing Reply now and drop what it
// holds of it, as the person interrupted it; the client reports VoicePlayed.
type VoiceSilence struct {
	Reply VoiceReplyID
}

// VoiceDenied says the person denied the card Approval by voice in this
// conversation, so its client shows the deny as theirs, while every other
// device sees a person's deny made elsewhere.
type VoiceDenied struct {
	Approval ApprovalID
}

func (VoiceStateChanged) voiceOutput() {}
func (VoiceSpeech) voiceOutput()       {}
func (VoiceReplyEnd) voiceOutput()     {}
func (VoiceSilence) voiceOutput()      {}
func (VoiceDenied) voiceOutput()       {}
