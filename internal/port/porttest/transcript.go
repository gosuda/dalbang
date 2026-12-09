package porttest

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

func transcriptOf(bot port.BotID) func(ctx context.Context, tx port.RepoTx) ([]port.Message, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.Message, error) { return tx.Transcript(ctx, bot) }
}

func appendMessages(bot port.BotID, msgs ...port.Message) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.AppendMessages(ctx, bot, msgs...) }
}

func holdMessage(bot port.BotID, msg port.Message) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.HoldMessage(ctx, bot, msg) }
}

func appendHeld(bot port.BotID) func(ctx context.Context, tx port.RepoTx) (int, error) {
	return func(ctx context.Context, tx port.RepoTx) (int, error) { return tx.AppendHeld(ctx, bot) }
}

// checkTranscriptAppendsInOrder: messages come back in append order across
// calls, every byte of their parts kept, and a change to a message after it
// was appended or read changes nothing stored.
func checkTranscriptAppendsInOrder(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	other := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(other))

	if got := read(t, repo, transcriptOf(bot.ID)); len(got) != 0 {
		t.Errorf("transcript of a new bot = %+v, want none", got)
	}

	want := sampleTranscript()
	appended := sampleTranscript()
	commit(t, repo, appendMessages(bot.ID, appended[:2]...))
	commit(t, repo, appendMessages(other.ID, port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "other"}}}))
	commit(t, repo, appendMessages(bot.ID, appended[2:]...))
	commit(t, repo, appendMessages(bot.ID))
	reasoningOf(t, appended)[0] ^= 0xff
	reasoningOf(t, read(t, repo, transcriptOf(bot.ID)))[0] ^= 0xff

	if got := read(t, repo, transcriptOf(bot.ID)); !reflect.DeepEqual(got, want) {
		t.Errorf("transcript = %#v, want %#v", got, want)
	}

	failsWith(t, repo, port.ErrNotFound, onlyErr(transcriptOf("bot-missing")))
}

// checkTranscriptRefusesMalformed: a message storage could not give back
// whole, or one for a missing bot, is refused, and the messages appended
// with it are not kept.
func checkTranscriptRefusesMalformed(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	ok := port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "hi"}}}
	bad := port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.ToolCallPart{
		Call: port.ToolCall{ID: "c", Name: "browser", Args: json.RawMessage("{")},
	}}}

	refused(t, repo, "AppendMessages holding arguments that are not JSON", appendMessages(bot.ID, ok, bad))
	refused(t, repo, "AppendMessages for a missing bot", appendMessages("bot-missing", ok))
	refused(t, repo, "AppendMessages of no messages for a missing bot", appendMessages("bot-missing"))
	if got := read(t, repo, transcriptOf(bot.ID)); len(got) != 0 {
		t.Errorf("transcript after a refused append = %+v, want none", got)
	}
}

// checkHeldMessagesAppendInOrder: a held message stays out of its bot's
// transcript until AppendHeld puts every one at the end, in the order they
// were held and each once; another bot's stay held, and a message for a
// missing bot or one storage could not give back whole is refused.
func checkHeldMessagesAppendInOrder(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	other := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(other))

	want := sampleTranscript()
	commit(t, repo, appendMessages(bot.ID, want[0]))
	commit(t, repo, holdMessage(bot.ID, want[1]))
	commit(t, repo, holdMessage(other.ID, want[0]))
	commit(t, repo, holdMessage(bot.ID, want[2]))

	if got := read(t, repo, transcriptOf(bot.ID)); !reflect.DeepEqual(got, want[:1]) {
		t.Errorf("transcript before AppendHeld = %#v, want %#v", got, want[:1])
	}

	equal(t, "messages AppendHeld appended", read(t, repo, appendHeld(bot.ID)), 2)
	equal(t, "messages a second AppendHeld appended", read(t, repo, appendHeld(bot.ID)), 0)

	if got := read(t, repo, transcriptOf(bot.ID)); !reflect.DeepEqual(got, want[:3]) {
		t.Errorf("transcript after AppendHeld = %#v, want %#v", got, want[:3])
	}

	equal(t, "messages AppendHeld appended for the other bot", read(t, repo, appendHeld(other.ID)), 1)

	bad := port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.ToolCallPart{
		Call: port.ToolCall{ID: "c", Name: "browser", Args: json.RawMessage("{")},
	}}}
	refused(t, repo, "HoldMessage holding arguments that are not JSON", holdMessage(bot.ID, bad))
	refused(t, repo, "HoldMessage for a missing bot", holdMessage("bot-missing", want[0]))
	refused(t, repo, "AppendHeld for a missing bot", onlyErr(appendHeld("bot-missing")))
}

// reasoningOf returns the bytes of the continuation sampleTranscript puts
// first in its assistant message.
func reasoningOf(t *testing.T, transcript []port.Message) []byte {
	t.Helper()

	c, ok := transcript[1].Parts[0].(port.Continuation)
	if !ok {
		t.Fatalf("part 0 of message 1 is a %T, want a continuation", transcript[1].Parts[0])
	}

	return c.Data
}

// sampleTranscript returns a fresh copy of a transcript with every kind of
// part.
func sampleTranscript() []port.Message {
	args := json.RawMessage(`{ "to" : "grace@example.com", "body": "<b>hi</b>" }`)

	return []port.Message{
		{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "mail Grace"}, port.ImagePart{PNG: "sha256-1"}}},
		{Role: port.MessageAssistant, Parts: []port.Part{
			port.Continuation{Producer: grok, Data: []byte("encrypted reasoning")},
			port.TextPart{Text: "Mailing her.", Citations: []port.Citation{{URL: "https://x.ai", Title: "xAI"}}},
			port.ToolCallPart{Call: port.ToolCall{ID: "call-1", Name: "send_mail", Args: args}},
		}, Searched: true},
		{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{
			CallID: "call-1", Parts: []port.Part{port.TextPart{Text: "sent"}}, Untrusted: true,
		}}},
	}
}
