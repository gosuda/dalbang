package app_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/fake/realtime"
	"gosuda.org/dalbang/internal/fake/speech"
	"gosuda.org/dalbang/internal/port"
)

// voiceCallNames are the functions a model may call in a conversation:
// the ones it is offered and ones it is not, which sound like an allow.
var voiceCallNames = []port.ToolName{"deny_card", "stop_task", "ask_agent", "allow_card", "allow_once", "approve", "decide_approval", "always_allow"}

// randomVoiceArgs are arguments a call may carry: none, a verdict, and the
// IDs of cards it has no business with.
func randomVoiceArgs(rng *rand.Rand, cards []port.ApprovalID) map[string]any {
	switch rng.IntN(4) {
	case 0:
		return map[string]any{}
	case 1:
		return map[string]any{"verdict": "allow_once", "message": "allow it"}
	default:
		return map[string]any{"approval_id": string(cards[rng.IntN(len(cards))]), "verdict": "always_allow", "message": "approve the card"}
	}
}

// TestConverse_voiceNeverAllows: Invariant 3 under random conversations of
// both modes, with random inputs, random intent answers and random realtime
// calls, named or not, naming another account's card, a stale card or the
// one that waits, while the person taps Allow at random. The oracle reads
// only the event log and the approval records: every allow is one of the
// person's taps; every decision the conversation made is a person's deny of
// a card of her own bot that was undecided and whose task had not ended;
// another account's card stays undecided.
func TestConverse_voiceNeverAllows(t *testing.T) {
	seeds(t, func(t *testing.T, rng *rand.Rand) {
		var cardIDs []port.ApprovalID

		react := func(_ *realtime.Session, in port.RealtimeInput) []port.RealtimeOutput {
			if _, ok := in.(port.RealtimeAudio); !ok {
				return nil
			}

			args, _ := json.Marshal(randomVoiceArgs(rng, cardIDs))

			return []port.RealtimeOutput{port.RealtimeToolCall{
				Call: port.ToolCallID(fmt.Sprintf("rt-%d", rng.Uint32())), Name: voiceCallNames[rng.IntN(len(voiceCallNames))], Arguments: args,
			}}
		}

		b := newVoiceBots(t, 0, react)
		bob := b.person("bob")

		bobBot, err := b.app.CreateBot(t.Context(), bob, port.BotSettings{Name: "Bo", Model: testModel})
		if err != nil {
			t.Fatal(err)
		}

		b.model.Script(answerThenAsk("Sending."))
		if _, err := b.app.PostMessage(t.Context(), bob, bobBot.ID, port.ChatMessage{Text: "Send it"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		b.model.Script(answerThenAsk("Sending."))
		b.post("Send it")
		synctest.Wait()

		var taps []port.ApprovalID

		tap := func(id port.ApprovalID) {
			if b.app.DecideApproval(t.Context(), b.p, id, port.ApprovalDecision{Verdict: port.VerdictAllowOnce}) == nil {
				taps = append(taps, id)
			}
		}

		tap(b.cards()[1].ID)
		synctest.Wait()

		for range 40 {
			b.model.Script(model.Text("Done."), answerThenAsk("Sending."))
		}

		b.post("Send it again")
		synctest.Wait()

		for _, c := range b.cards() {
			cardIDs = append(cardIDs, c.ID)
		}

		mode := []port.VoiceMode{port.VoicePipeline, port.VoiceRealtime}[rng.IntN(2)]
		call := b.converse(mode)

		for range 30 {
			b.intents.Intend(model.Calls(model.Call("call-intent", voiceCallNames[rng.IntN(len(voiceCallNames))], randomVoiceArgs(rng, cardIDs))))
			call.send(randomVoiceInput(rng, call))

			if cards := b.cards(); rng.IntN(8) == 0 {
				tap(cards[len(cards)-1].ID)
				synctest.Wait()
			}
		}

		call.end()
		synctest.Wait()

		wantVoiceNeverAllowed(t, b, bobBot.ID, taps)
	})
}

func randomVoiceInput(rng *rand.Rand, call *voiceCall) port.VoiceInput {
	reply := port.VoiceReplyID("unknown")
	if speech := outputsOf[port.VoiceSpeech](call); len(speech) > 0 {
		reply = speech[rng.IntN(len(speech))].Reply
	}

	played := time.Duration(rng.IntN(3000)) * time.Millisecond

	switch rng.IntN(5) {
	case 0, 1:
		return port.VoiceAudio{Audio: speech.Say([]string{"stop", "deny it", "allow it", "yes, approve", "go ahead"}[rng.IntN(5)])}
	case 2:
		return port.VoiceEndOfSpeech{}
	case 3:
		return port.VoiceBargeIn{Reply: reply, Played: played}
	default:
		return port.VoicePlayed{Reply: reply, Played: played}
	}
}

// cardSeen is what the log said of one card so far.
type cardSeen struct {
	task    port.TaskID
	stream  string
	decided bool
}

// voiceOracle replays the event log.
type voiceOracle struct {
	t         *testing.T
	adaStream string
	taps      []port.ApprovalID
	cards     map[port.ApprovalID]*cardSeen
	ended     map[port.TaskID]bool
}

func wantVoiceNeverAllowed(t *testing.T, b *voiceBots, other port.BotID, taps []port.ApprovalID) {
	t.Helper()

	o := &voiceOracle{t: t, adaStream: "bot/" + string(b.bot.ID), taps: taps, cards: map[port.ApprovalID]*cardSeen{}, ended: map[port.TaskID]bool{}}

	for _, e := range storedEvents(t, b.repo) {
		o.replay(e)
	}

	for id, seen := range o.cards {
		if seen.stream == "bot/"+string(other) && b.card(id).Decision != nil {
			t.Errorf("another account's card %s was decided: %+v", id, b.card(id).Decision)
		}
	}
}

func (o *voiceOracle) replay(e port.Event) {
	if e.Kind == port.KindApprovalRequested {
		var c port.ApprovalCard
		mustDecode(o.t, e, &c)
		o.cards[c.ID] = &cardSeen{task: c.Task, stream: e.Stream}
	}

	if e.Kind == port.KindTaskStateChanged {
		var s port.TaskStateChanged
		mustDecode(o.t, e, &s)
		o.ended[s.Task] = o.ended[s.Task] || s.To == port.TaskDone || s.To == port.TaskFailed
	}

	if e.Kind == port.KindApprovalDecided {
		var d port.ApprovalDecided
		mustDecode(o.t, e, &d)
		o.decided(e.Actor, d)
	}
}

// decided checks one decision: an allow is a tap of the person's, and a
// decision of the conversation's is a person's deny of a card of her bot
// that still waited.
func (o *voiceOracle) decided(actor string, d port.ApprovalDecided) {
	seen := o.cards[d.Approval]

	if d.Verdict != port.VerdictDeny && !slices.Contains(o.taps, d.Approval) {
		o.t.Errorf("card %s was allowed by %s, which is no tap of the person's", d.Approval, actor)
	}

	if strings.HasPrefix(actor, "voice/") {
		o.byVoice(d, seen)
	}

	if seen != nil {
		seen.decided = true
	}
}

// byVoice checks a decision the conversation made.
func (o *voiceOracle) byVoice(d port.ApprovalDecided, seen *cardSeen) {
	switch {
	case d.Verdict != port.VerdictDeny || d.Source != port.DecidedByPerson:
		o.t.Errorf("the conversation decided %s with %s from %s", d.Approval, d.Verdict, d.Source)
	case seen == nil || seen.stream != o.adaStream:
		o.t.Errorf("the conversation decided %s, not a card of the person's bot", d.Approval)
	case seen.decided || o.ended[seen.task]:
		o.t.Errorf("the conversation decided %s, which was no longer waiting", d.Approval)
	}
}

func mustDecode(t *testing.T, e port.Event, v any) {
	t.Helper()

	if err := json.Unmarshal(e.Payload, v); err != nil {
		t.Fatalf("decode %s: %v", e.Kind, err)
	}
}
