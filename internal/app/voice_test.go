package app_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/fake/speech"
	"gosuda.org/dalbang/internal/port"
)

// An utterance with no task under way is posted as the person's message,
// and the bot's answer is spoken one sentence at a time: the client has
// the first sentence's audio before the second is asked for.
func TestConverse_pipelineSpeaksSentenceBySentence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		gate := b.speech.Gate()
		b.model.Script(model.Text("The table is booked. It is at seven."))

		call := b.converse(port.VoicePipeline)
		defer call.end()

		var askedAtFirstAudio []string

		call.mu.Lock()
		call.onSend = func(out port.VoiceOutput) {
			if _, ok := out.(port.VoiceSpeech); ok && askedAtFirstAudio == nil {
				askedAtFirstAudio = b.speech.Spoken()
			}
		}
		call.mu.Unlock()

		call.say("Book a table")
		gate <- struct{}{}
		synctest.Wait()

		if want := []string{"The table is booked."}; !slices.Equal(askedAtFirstAudio, want) {
			t.Errorf("the client got the first audio when %q had been asked for, want only %q", askedAtFirstAudio, want)
		}

		gate <- struct{}{}
		synctest.Wait()

		posted := payloads[port.MessagePosted](b.rig, port.KindMessagePosted)
		if len(posted) != 2 || posted[0].Text != "Book a table" || posted[0].From != port.MessageUser {
			t.Fatalf("message.posted %+v, want the words as the person's, then the answer", posted)
		}

		ends := outputsOf[port.VoiceReplyEnd](call)
		if len(ends) != 1 {
			t.Fatalf("reply ends %+v, want one", ends)
		}

		if got := heardText(call, ends[0].Reply); got != "The table is booked.It is at seven." {
			t.Errorf("the reply's audio says %q, want both sentences in order", got)
		}

		if asked := b.intents.Asked(); len(asked) != 0 {
			t.Errorf("%d intent calls with no task under way, want none", len(asked))
		}

		wantStates(t, call, port.VoiceListening, port.VoiceThinking, port.VoiceSpeaking, port.VoiceListening)
	})
}

// A reply that makes no audio, an answer the speech endpoint voices with
// an empty body or one of only whitespace, was never announced, so it gets
// no reply_end, and the conversation goes on to speak the next answer.
func TestConverse_pipelineReplyWithoutAudio(t *testing.T) {
	for name, answer := range map[string]func(b *voiceBots) string{
		"empty audio": func(b *voiceBots) string {
			b.speech.Unvoiced("👍")

			return "👍"
		},
		"whitespace": func(*voiceBots) string { return "\n \n" },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newVoiceBots(t, 0, nil)
				b.model.Script(model.Text(answer(b)), model.Text("Noted."))

				call := b.converse(port.VoicePipeline)
				defer call.end()

				call.say("Hello")
				call.say("Thanks")

				ends := outputsOf[port.VoiceReplyEnd](call)
				if len(ends) != 1 || heardText(call, ends[0].Reply) != "Noted." {
					t.Errorf("reply ends %+v, want only the next answer's, spoken", ends)
				}
			})
		})
	}
}

// The answer of a task typed on another device while the conversation is
// open is spoken, and the state the client is shown names that task. A
// conversation opened after the bot's last task ended follows none.
func TestConverse_pipelineFollowsATaskStartedElsewhere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		b.model.Script(model.Text("Earlier."), model.Text("Booked."))
		b.post("Hi")
		synctest.Wait()

		call := b.converse(port.VoicePipeline)
		defer call.end()

		if states := outputsOf[port.VoiceStateChanged](call); len(states) == 0 || states[0].Task != "" {
			t.Errorf("states %+v, want the first to follow no task: the bot's last one ended", states)
		}

		task := b.post("Book a table")
		synctest.Wait()

		ends := outputsOf[port.VoiceReplyEnd](call)
		if len(ends) != 1 || heardText(call, ends[0].Reply) != "Booked." {
			t.Errorf("reply ends %+v, want the answer of the task typed elsewhere spoken", ends)
		}

		if states := outputsOf[port.VoiceStateChanged](call); states[len(states)-1].Task != task {
			t.Errorf("states %+v, want the last to name the task typed elsewhere", states)
		}
	})
}

// wantStates checks the states the client was shown, in order.
func wantStates(t *testing.T, call *voiceCall, want ...port.VoiceState) {
	t.Helper()

	var got []port.VoiceState
	for _, s := range outputsOf[port.VoiceStateChanged](call) {
		if len(got) == 0 || got[len(got)-1] != s.State {
			got = append(got, s.State)
		}
	}

	if !slices.Equal(got, want) {
		t.Errorf("states %q, want %q", got, want)
	}
}

// answerThenAsk is an answer that says text and calls send, so the task
// waits on send's card after the text is posted.
func answerThenAsk(text string) model.Answer {
	return model.Answer{Events: []port.ModelEvent{port.TextPart{Text: text}, port.ToolCallPart{Call: sendToBob}, model.Usage, port.StopToolUse}}
}

// waitingOnCard has the bot answer with text and wait on send's card, and
// returns the task.
func (b *voiceBots) waitingOnCard(call *voiceCall, text string) port.TaskID {
	b.t.Helper()

	b.model.Script(answerThenAsk(text))
	call.say("Send it to Bob")

	task := payloads[port.MessagePosted](b.rig, port.KindMessagePosted)[0].Task
	if s := b.status(task); s.State != port.TaskWaiting {
		b.t.Fatalf("the task is %s, want waiting on its card", s.State)
	}

	return task
}

// A barge-in silences the reply and drops the rest of its audio; the task
// goes on.
func TestConverse_bargeInStopsSpeechNotTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		gate := b.speech.Gate()
		call := b.converse(port.VoicePipeline)
		defer call.end()

		task := b.waitingOnCard(call, "Sending now. Then I report.")
		gate <- struct{}{}
		synctest.Wait()

		reply := outputsOf[port.VoiceSpeech](call)[0].Reply
		call.send(port.VoiceBargeIn{Reply: reply, Played: 10 * time.Millisecond})

		before := len(call.outputs())
		select {
		case gate <- struct{}{}:
		default:
		}
		synctest.Wait()

		if silences := outputsOf[port.VoiceSilence](call); len(silences) != 1 || silences[0].Reply != reply {
			t.Errorf("silences %+v, want one for the reply", silences)
		}

		for _, out := range call.outputs()[before:] {
			if s, ok := out.(port.VoiceSpeech); ok && s.Reply == reply {
				t.Error("audio of the reply followed its silence")
			}
		}

		if ends := outputsOf[port.VoiceReplyEnd](call); len(ends) != 0 {
			t.Errorf("a silenced reply ended %+v", ends)
		}

		if s := b.status(task); s.State != port.TaskWaiting {
			t.Errorf("the task is %s after a barge-in, want still waiting", s.State)
		}
	})
}

// Saying to stop stops the task, as Stop now does, decided by an intent
// call whose tokens are the conversation's: they count toward the month
// and not toward the task's steps.
func TestConverse_sayingStopStopsTheTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		call := b.converse(port.VoicePipeline)
		defer call.end()

		task := b.waitingOnCard(call, "Sending.")
		steps := b.modelCalls(task)

		b.intents.Intend(command("stop_task"))
		call.say("Stop that")

		if s := b.status(task); s.State != port.TaskDone || !s.Stopped {
			t.Fatalf("the task is %+v, want done and stopped", s)
		}

		if got := b.modelCalls(task); got != steps {
			t.Errorf("the task's steps went from %d to %d, want the intent call counted apart", steps, got)
		}

		session := wantSessionUsage(t, b)
		events := storedEvents(t, b.repo)
		stopped := slices.IndexFunc(events, func(e port.Event) bool {
			return e.Kind == port.KindTaskStateChanged && strings.Contains(string(e.Payload), `"stopped":true`)
		})
		if stopped < 0 || events[stopped].Actor != "voice/"+string(session) {
			t.Errorf("the stop was logged as %+v, want the conversation as its actor", events[max(stopped, 0)])
		}

		if words := payloads[port.MessagePosted](b.rig, port.KindMessagePosted); slices.ContainsFunc(words, func(m port.MessagePosted) bool { return m.Text == "Stop that" }) {
			t.Error("the words that stopped the task were posted too")
		}

		if b.sent.Load() != 0 {
			t.Error("the call the task waited on ran")
		}
	})
}

// wantSessionUsage checks that the last usage logged is an intent call's,
// the conversation's with no task, and that the month counts it, and
// returns the conversation.
func wantSessionUsage(t *testing.T, b *voiceBots) port.VoiceSessionID {
	t.Helper()

	usage := payloads[port.UsageRecord](b.rig, port.KindUsageRecorded)
	last := usage[len(usage)-1]

	if last.Session == "" || last.Task != "" || last.Tokens != model.Usage {
		t.Errorf("the intent call's usage %+v, want the conversation's, with no task", last)
	}

	if used := b.monthTokens(); used.Input+used.Output != b.spent() {
		t.Errorf("the month counts %v tokens, want every record's %d", used, b.spent())
	}

	return last.Session
}

// Saying to deny denies the card the task waits on as the person, logged
// with the conversation as its actor, and tells the client; the call does
// not run.
func TestConverse_sayingDenyDeniesTheCard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		call := b.converse(port.VoicePipeline)
		defer call.end()

		b.waitingOnCard(call, "Sending.")
		card := b.cards()[0]

		b.intents.Intend(command("deny_card"))
		b.model.Script(model.Text("I did not send it."))
		call.say("No, deny that")

		wantVoiceDenied(t, b, call, card)
	})
}

// The task raises its card while the person's words are being transcribed,
// when the loop reads no event of the bot's: the deny still denies it.
func TestConverse_denyOfACardRaisedWhileTranscribing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		call := b.converse(port.VoicePipeline)
		defer call.end()

		raise := make(chan struct{})
		b.model.Script(model.Answer{Wait: raise, Events: answerThenAsk("Sending.").Events}, model.Text("I did not send it."))
		call.say("Send it to Bob")

		transcribed := b.speech.GateTranscribe()
		b.intents.Intend(command("deny_card"))
		call.say("No, deny that")

		close(raise)
		synctest.Wait()

		cards := b.cards()
		if len(cards) != 1 {
			t.Fatalf("the task raised %d cards while the words were transcribed, want one", len(cards))
		}

		transcribed <- struct{}{}
		synctest.Wait()

		wantVoiceDenied(t, b, call, cards[0])
	})
}

// wantVoiceDenied checks that the conversation denied card as the person did, and
// that no call ran: the decision stored, the frame the client got, the
// functions the intent call was offered and the actor that logged the deny.
func wantVoiceDenied(t *testing.T, b *voiceBots, call *voiceCall, card port.ApprovalCard) {
	t.Helper()

	rec := b.card(card.ID)
	if rec.Decision == nil || rec.Decision.Verdict != port.VerdictDeny || rec.Decision.Source != port.DecidedByPerson {
		t.Fatalf("the card's decision is %+v, want a person's deny", rec.Decision)
	}

	if denied := outputsOf[port.VoiceDenied](call); len(denied) != 1 || denied[0].Approval != card.ID {
		t.Errorf("denied frames %+v, want one for the card", denied)
	}

	if tools := b.intents.Asked()[0].Tools; len(tools) != 2 {
		t.Errorf("the intent call was offered %+v, want stop_task and deny_card", tools)
	}

	events := storedEvents(t, b.repo)
	i := slices.IndexFunc(events, func(e port.Event) bool { return e.Kind == port.KindApprovalDecided })
	if !strings.HasPrefix(events[i].Actor, "voice/") {
		t.Errorf("the deny was logged by %q, want the conversation", events[i].Actor)
	}

	if b.sent.Load() != 0 {
		t.Error("a denied call ran")
	}
}

// With no card waiting, deny_card is not offered, and an answer that calls
// it anyway decides nothing: the words go to the agent.
func TestConverse_denyWithNoCardPostsTheWords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		wait := make(chan struct{})
		b.model.Script(model.Answer{Wait: wait, Events: model.Text("Working.").Events}, model.Text("Noted."))

		call := b.converse(port.VoicePipeline)
		defer call.end()

		call.say("Find a flight")
		b.intents.Intend(command("deny_card"))
		call.say("Deny it")
		close(wait)
		synctest.Wait()

		if tools := b.intents.Asked()[0].Tools; len(tools) != 1 || tools[0].Name != "stop_task" {
			t.Errorf("the intent call was offered %+v, want stop_task alone", tools)
		}

		posted := payloads[port.MessagePosted](b.rig, port.KindMessagePosted)
		if !slices.ContainsFunc(posted, func(m port.MessagePosted) bool { return m.Text == "Deny it" }) {
			t.Errorf("message.posted %+v, want the words posted", posted)
		}
	})
}

// Under a budget, saying stop while a turn of the task thinks stops the
// task at once: the intent call does not wait for the turn's answer.
func TestConverse_stopWhileTheTaskThinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 1_000_000, nil)
		wait := make(chan struct{})
		defer close(wait)

		b.model.Script(model.Answer{Wait: wait, Events: model.Text("Found one.").Events})

		call := b.converse(port.VoicePipeline)
		defer call.end()

		call.say("Find a flight")
		task := payloads[port.MessagePosted](b.rig, port.KindMessagePosted)[0].Task

		b.intents.Intend(command("stop_task"))
		call.say("Stop")

		if s := b.status(task); s.State != port.TaskDone || !s.Stopped {
			t.Errorf("the task is %+v while its turn thinks, want done and stopped", s)
		}
	})
}

// Once the month's budget is reached, the words are posted with no intent
// call, so a conversation spends nothing past it.
func TestConverse_noIntentCallPastTheBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 100, nil)
		call := b.converse(port.VoicePipeline)
		defer call.end()

		b.waitingOnCard(call, "Sending.")
		b.intents.Intend(command("stop_task"))
		call.say("Stop")

		if asked := b.intents.Asked(); len(asked) != 0 {
			t.Errorf("%d intent calls past the budget, want none", len(asked))
		}

		posted := payloads[port.MessagePosted](b.rig, port.KindMessagePosted)
		if !slices.ContainsFunc(posted, func(m port.MessagePosted) bool { return m.Text == "Stop" }) {
			t.Errorf("message.posted %+v, want the words posted", posted)
		}
	})
}

// A vault value in an answer is masked before the answer is spoken; the
// speech endpoint never gets it.
func TestConverse_speaksOnlyScrubbedText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		value := b.vaultValue()
		b.model.Script(model.Text("Your key is " + value + "."))

		call := b.converse(port.VoicePipeline)
		defer call.end()

		call.say("What is my key")

		spoken := strings.Join(b.speech.Spoken(), " ")
		if !strings.Contains(spoken, "[secret]") || strings.Contains(spoken, value) {
			t.Errorf("the speech endpoint was asked to speak %q, want the value masked", spoken)
		}
	})
}

// A conversation ends with ErrUnauthenticated when its session ends.
func TestConverse_endsWithTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		call := b.converse(port.VoicePipeline)

		if err := b.app.SignOut(t.Context(), b.p); err != nil {
			t.Fatal(err)
		}

		wantCode(t, "a conversation whose session ended", call.result(), port.CodeUnauthenticated)
	})
}

// A server without a speech endpoint takes no voice, and one without a
// realtime model no realtime conversation; each names the fix.
func TestVoice_unavailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{})
		rec := port.Recording{Audio: speech.Say("hello")}

		_, err := b.app.Dictate(t.Context(), b.p, rec)
		wantFix(t, err, port.ErrNoSpeech)

		_, err = b.app.PostVoiceMemo(t.Context(), b.p, b.bot.ID, rec)
		wantFix(t, err, port.ErrNoSpeech)

		err = b.app.Converse(t.Context(), b.p, port.VoiceSetup{Bot: b.bot.ID, Mode: port.VoicePipeline}, nil)
		wantFix(t, err, port.ErrNoSpeech)

		s := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Speech: &speech.Speech{}})
		err = s.app.Converse(t.Context(), s.p, port.VoiceSetup{Bot: s.bot.ID, Mode: port.VoiceRealtime}, nil)
		wantFix(t, err, port.ErrNoRealtime)
	})
}

func wantFix(t *testing.T, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Errorf("error %v, want %v", err, want)
	}
}

// A speech endpoint that stops answering ends the conversation with
// unavailable.
func TestConverse_speechNotAnswering(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		b.speech.Fail(fmt.Errorf("fake speech: %w", port.ErrUnavailable))

		call := b.converse(port.VoicePipeline)
		call.say("Hello")

		wantCode(t, "a conversation whose speech endpoint fails", call.result(), port.CodeUnavailable)
	})
}

// Dictation returns the words with the owner's vault values masked and
// keeps nothing; a voice memo posts them, and one without words is refused.
func TestVoice_dictationAndMemos(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		value := b.vaultValue()
		before := len(storedEvents(t, b.repo))

		words, err := b.app.Dictate(t.Context(), b.p, port.Recording{Audio: speech.Say("my key is " + value)})
		if err != nil || words != "my key is [secret]" {
			t.Errorf("Dictate = %q, %v, want the words with the value masked", words, err)
		}

		if after := len(storedEvents(t, b.repo)); after != before {
			t.Errorf("dictation logged %d events, want none", after-before)
		}

		b.model.Script(model.Text("On it."))

		memo, err := b.app.PostVoiceMemo(t.Context(), b.p, b.bot.ID, port.Recording{Audio: speech.Say("Water the plants")})
		if err != nil || memo.Text != "Water the plants" || memo.Task == "" {
			t.Fatalf("PostVoiceMemo = %+v, %v", memo, err)
		}

		_, err = b.app.PostVoiceMemo(t.Context(), b.p, b.bot.ID, port.Recording{Audio: make(port.Audio, 480)})
		wantCode(t, "a memo without words", err, port.CodeInvalid)
	})
}

// A voice memo to another account's bot answers as one to an unknown bot,
// not_found, and its recording is not transcribed.
func TestVoice_memoToAnotherAccountsBot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVoiceBots(t, 0, nil)
		rec := port.Recording{Audio: speech.Say("Water the plants")}
		bob := b.rig.person("bob")

		for name, bot := range map[string]port.BotID{"another account's": b.bot.ID, "an unknown": "no-such-bot"} {
			_, err := b.app.PostVoiceMemo(t.Context(), bob, bot, rec)
			wantCode(t, "a memo to "+name+" bot", err, port.CodeNotFound)
		}

		if heard := b.speech.Heard(); len(heard) != 0 {
			t.Errorf("transcribed %d recordings, want none", len(heard))
		}
	})
}

// vaultValue stores a vault item of the person's and returns its value.
func (b *voiceBots) vaultValue() string {
	b.t.Helper()

	value := rand.Text()

	_, err := b.app.CreateVaultItem(b.t.Context(), b.p, port.VaultItemInput{
		Name: "API key", Kind: port.VaultCommandVariable, EnvName: "API_KEY",
		Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(value))},
	})
	if err != nil {
		b.t.Fatalf("CreateVaultItem: %v", err)
	}

	return value
}

func (b *voiceBots) modelCalls(task port.TaskID) int {
	b.t.Helper()

	var n int

	b.read(func(ctx context.Context, tx port.RepoTx) error {
		var err error

		n, err = tx.TaskModelCalls(ctx, task)

		return err
	})

	return n
}

func (b *voiceBots) monthTokens() port.TokenUsage {
	b.t.Helper()

	s, err := b.app.UsageSummary(b.t.Context(), b.p)
	if err != nil {
		b.t.Fatal(err)
	}

	return s.Tokens
}
