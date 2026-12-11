package port

import (
	"context"
	"encoding/json"
	"time"
)

// Realtime holds spoken conversations with the deployment's realtime voice
// model, such as grok-voice-3.0 of xAI or gpt-realtime-2.1 of OpenAI;
// internal/out/realtime implements it over the provider's realtime
// WebSocket. It hides the provider's wire events, its session setup and its
// audio format.
type Realtime interface {
	// Model is the realtime model the deployment configured, which the
	// usage of its sessions names.
	Model() ModelRef

	// Dial opens a session set up with setup; ctx bounds the handshake and
	// the life of the session. It fails with an error wrapping
	// ErrUnavailable when the provider cannot be reached, is overloaded,
	// limits the rate or does not confirm the setup in time, and with an
	// internal error otherwise.
	Dial(ctx context.Context, setup RealtimeSetup) (RealtimeSession, error)
}

// RealtimeSetup is how a realtime session starts.
type RealtimeSetup struct {
	// Instructions are the system instructions the session starts from.
	Instructions string
	// Tools are the functions the model may call.
	Tools []ToolSpec
}

// RealtimeSession is one open conversation with a realtime model. Send and
// Recv may run at once on two goroutines, but neither on two at once.
type RealtimeSession interface {
	// Send sends in to the model.
	Send(ctx context.Context, in RealtimeInput) error

	// Recv returns the model's next output. An event the provider documents
	// that reports nothing an output holds, such as a session's creation or
	// a rate-limit update, is consumed without being returned. An unknown or
	// malformed event fails Recv rather than being skipped, since the
	// conversation would then be out of step with what the provider made.
	// The provider refusing an input or failing a reply is an output, as the
	// session goes on; Recv fails only once the session has ended, with why.
	Recv(ctx context.Context) (RealtimeOutput, error)

	// Close ends the session.
	Close() error
}

// RealtimeItemID names one item of a realtime conversation, such as one
// spoken reply; like the other IDs it is opaque.
type RealtimeItemID string

// RealtimeInput is one thing sent to a realtime model: RealtimeAudio,
// RealtimeNote, RealtimeToolResult, RealtimeTruncate or RealtimeCancel.
type RealtimeInput interface{ realtimeInput() }

// RealtimeAudio is the next piece of what the person says; the provider
// finds where each utterance ends.
type RealtimeAudio struct {
	Audio Audio
}

// RealtimeNote tells the model something that happened outside the
// conversation, such as the agent's answer or a card it raised, as a
// system item. Respond asks the model to speak: now, or once the reply under
// way has ended, as one reply for every request made meanwhile, since the
// provider makes one reply at a time. A reply that ends cancelled, as
// RealtimeCancel or the person speaking over it makes it, takes those
// requests with it: the person has the turn, and the reply to what they say
// has the note in view.
type RealtimeNote struct {
	Text    string
	Respond bool
}

// RealtimeToolResult answers the model's call Call with Output, and the
// model goes on speaking, once the reply under way has ended, as Respond of a
// RealtimeNote has it.
type RealtimeToolResult struct {
	Call   ToolCallID
	Output string
}

// RealtimeTruncate says that the person heard only the first Heard of the
// audio of Item, as Playback.Heard gives it, so the provider drops the rest
// from what the model remembers saying.
type RealtimeTruncate struct {
	Item  RealtimeItemID
	Heard time.Duration
}

// RealtimeCancel stops the reply the model is making, and the replies asked
// for while it was under way (RealtimeNote).
type RealtimeCancel struct{}

func (RealtimeAudio) realtimeInput()      {}
func (RealtimeNote) realtimeInput()       {}
func (RealtimeToolResult) realtimeInput() {}
func (RealtimeTruncate) realtimeInput()   {}
func (RealtimeCancel) realtimeInput()     {}

// RealtimeOutput is one thing a realtime model sends: RealtimeSpeech,
// RealtimeSpeechDone, RealtimePersonSaid, RealtimeSpeechStarted,
// RealtimeToolCall, RealtimeRefused, RealtimeReplyFailed, or the TokenUsage
// of one reply.
type RealtimeOutput interface{ realtimeOutput() }

// RealtimeSpeech is the next piece of the audio of the model's reply Item.
type RealtimeSpeech struct {
	Item  RealtimeItemID
	Audio Audio
}

// RealtimeSpeechDone ends the audio of Item; Transcript is the text of all
// of it, whatever the person heard.
type RealtimeSpeechDone struct {
	Item       RealtimeItemID
	Transcript string
}

// RealtimePersonSaid is the provider's transcript of one utterance of the
// person, Item.
type RealtimePersonSaid struct {
	Item RealtimeItemID
	Text string
}

// RealtimeSpeechStarted says the provider heard the person start to speak,
// which interrupts a reply under way.
type RealtimeSpeechStarted struct{}

// RealtimeToolCall is the model's call of one of the session's tools.
type RealtimeToolCall struct {
	Call      ToolCallID
	Name      ToolName
	Arguments json.RawMessage
}

// RealtimeRefused is the provider refusing an input, such as a cancel once
// its own turn detection has ended the reply; Code is the provider's.
type RealtimeRefused struct {
	Code string
}

// RealtimeReplyFailed says the provider ended the reply under way as
// failed: no more of it comes.
type RealtimeReplyFailed struct{}

func (RealtimeSpeech) realtimeOutput()        {}
func (RealtimeSpeechDone) realtimeOutput()    {}
func (RealtimePersonSaid) realtimeOutput()    {}
func (RealtimeSpeechStarted) realtimeOutput() {}
func (RealtimeToolCall) realtimeOutput()      {}
func (RealtimeRefused) realtimeOutput()       {}
func (RealtimeReplyFailed) realtimeOutput()   {}
func (TokenUsage) realtimeOutput()            {}
