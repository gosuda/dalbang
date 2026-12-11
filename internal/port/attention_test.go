package port_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestAttentionKind_ladder: the kinds that wait on a person climb to email,
// the others stop at Web Push, and an unknown kind has no ladder.
func TestAttentionKind_ladder(t *testing.T) {
	toEmail := []port.AttentionStage{port.StageNotified, port.StagePushed, port.StageEmailed}
	toPush := []port.AttentionStage{port.StageNotified, port.StagePushed}

	want := map[port.AttentionKind][]port.AttentionStage{
		port.AttentionApproval:      toEmail,
		port.AttentionSecureForm:    toEmail,
		port.AttentionMCPQuestion:   toEmail,
		port.AttentionMemoryEntry:   toEmail,
		port.AttentionTaskFailed:    toPush,
		port.AttentionRoutinePaused: toPush,
		port.AttentionRoutineFailed: toPush,
		port.AttentionMessage:       toPush,
		"computer_failed":           nil,
	}
	for kind, ladder := range want {
		if got := kind.Ladder(); !slices.Equal(got, ladder) {
			t.Errorf("%s: ladder %v, want %v", kind, got, ladder)
		}
	}

	if next, ok := port.NextStage(port.AttentionMessage, port.StagePushed); ok {
		t.Errorf("a message climbs past Web Push to %q", next)
	}

	if next, ok := port.NextStage(port.AttentionApproval, port.StagePushed); !ok || next != port.StageEmailed {
		t.Errorf("after the push of a card: %q, %v; want emailed", next, ok)
	}
}

// TestEscalationOptions: the defaults are a push after a minute and an
// email after ten, an email must come after the push, and each rung is due
// its delay after the raise, not after the rung before, or sooner for an
// attention that lapses within the delay.
func TestEscalationOptions(t *testing.T) {
	o, err := port.EscalationOptions{}.Resolve()
	if err != nil || o.PushAfter != time.Minute || o.EmailAfter != 10*time.Minute {
		t.Fatalf("defaults = %+v, %v", o, err)
	}

	for _, bad := range []port.EscalationOptions{
		{PushAfter: -time.Second},
		{EmailAfter: -time.Second},
		{PushAfter: 10 * time.Minute, EmailAfter: 10 * time.Minute},
		{PushAfter: time.Hour},
	} {
		if _, err := bad.Resolve(); err == nil {
			t.Errorf("%+v resolved, want refused", bad)
		}
	}

	raised := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		kind   port.AttentionKind
		stage  port.AttentionStage
		lapses time.Time
		want   time.Time
	}{
		{port.AttentionApproval, port.StageNotified, time.Time{}, raised.Add(time.Minute)},
		{port.AttentionApproval, port.StagePushed, time.Time{}, raised.Add(10 * time.Minute)},
		{port.AttentionApproval, port.StageEmailed, time.Time{}, time.Time{}},
		{port.AttentionTaskFailed, port.StagePushed, time.Time{}, time.Time{}},
		// A question with its call's five minutes left: the push by a third of them, the email by two thirds.
		{port.AttentionMCPQuestion, port.StageNotified, raised.Add(5 * time.Minute), raised.Add(time.Minute)},
		{port.AttentionMCPQuestion, port.StagePushed, raised.Add(5 * time.Minute), raised.Add(200 * time.Second)},
		// With two minutes left, both rungs come sooner than their delays.
		{port.AttentionMCPQuestion, port.StageNotified, raised.Add(2 * time.Minute), raised.Add(40 * time.Second)},
		{port.AttentionMCPQuestion, port.StagePushed, raised.Add(2 * time.Minute), raised.Add(80 * time.Second)},
		// A card with 30 minutes keeps the delays it has.
		{port.AttentionApproval, port.StagePushed, raised.Add(30 * time.Minute), raised.Add(10 * time.Minute)},
		{port.AttentionMCPQuestion, port.StageEmailed, raised.Add(5 * time.Minute), time.Time{}},
	}
	for _, c := range cases {
		if got := o.NextAt(c.kind, c.stage, raised, c.lapses); !got.Equal(c.want) {
			t.Errorf("%s at %s lapsing at %v: next %v, want %v", c.kind, c.stage, c.lapses, got, c.want)
		}
	}
}

// TestEscalationOptions_rungsComeBeforeTheLapse: whatever time an attention
// has, whether a day or none, and whatever the delays, each rung is due
// within it, the push no later than the email, neither before the raise, and
// both before the lapse while some time is left.
func TestEscalationOptions_rungsComeBeforeTheLapse(t *testing.T) {
	for _, o := range []port.EscalationOptions{
		{},
		{PushAfter: 20 * time.Millisecond, EmailAfter: 40 * time.Millisecond},
		{PushAfter: 4 * time.Minute, EmailAfter: 8 * time.Minute},
	} {
		o, err := o.Resolve()
		if err != nil {
			t.Fatal(err)
		}

		for _, left := range []time.Duration{-time.Hour, 0, time.Microsecond, time.Second, 90 * time.Second, 5 * time.Minute, 30 * time.Minute, 24 * time.Hour} {
			wantRungsWithin(t, o, left)
		}
	}
}

// wantRungsWithin fails the test unless the rungs of a question raised with
// left of its time to go fall as TestEscalationOptions_rungsComeBeforeTheLapse says.
func wantRungsWithin(t *testing.T, o port.EscalationOptions, left time.Duration) {
	t.Helper()

	raised := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	lapses := raised.Add(left)
	push := o.NextAt(port.AttentionMCPQuestion, port.StageNotified, raised, lapses)
	email := o.NextAt(port.AttentionMCPQuestion, port.StagePushed, raised, lapses)

	switch {
	case push.Before(raised), push.After(email):
		t.Errorf("%+v with %v left: push at %v, email at %v; want neither before the raise at %v, the push first", o, left, push, email, raised)
	case left > 0 && !email.Before(lapses):
		t.Errorf("%+v with %v left: the email is due at %v, not before the lapse at %v", o, left, email, lapses)
	case left <= 0 && !email.Equal(raised):
		t.Errorf("%+v with %v left: the email is due at %v, want it at the raise, %v", o, left, email, raised)
	}
}

func openCard() port.Attention {
	raised := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

	return port.Attention{
		ID: "att-1", Bot: "bot-1", Kind: port.AttentionApproval, Subject: "apr-1",
		Title: "Scout needs your approval: Send an email", Body: "To ada@example.com",
		Stage: port.StageNotified, RaisedAt: raised, NextAt: raised.Add(time.Minute),
	}
}

// TestAttention_check: an attention's stage is on its kind's ladder, its
// next time is set exactly when a rung follows, except that the email rung
// may follow without one, its words are bounded, and an acknowledgement
// names the session that made it.
func TestAttention_check(t *testing.T) {
	if err := openCard().Check(); err != nil {
		t.Fatal(err)
	}

	// The ladder of an address the server does not mail stops at the push.
	stopped := openCard()
	stopped.Stage, stopped.NextAt = port.StagePushed, time.Time{}

	if err := stopped.Check(); err != nil {
		t.Errorf("a card whose ladder stops at the push fails Check: %v", err)
	}

	spoiled := map[string]func(*port.Attention){
		"stage off the ladder": func(a *port.Attention) {
			a.Kind, a.Stage, a.NextAt = port.AttentionMessage, port.StageEmailed, time.Time{}
		},
		"no next with a rung":    func(a *port.Attention) { a.NextAt = time.Time{} },
		"a next on the last":     func(a *port.Attention) { a.Stage = port.StageEmailed },
		"two-line title":         func(a *port.Attention) { a.Title = "Scout\nneeds you" },
		"long body":              func(a *port.Attention) { a.Body = strings.Repeat("가", 401) },
		"long title":             func(a *port.Attention) { a.Title = strings.Repeat("가", 121) },
		"long subject":           func(a *port.Attention) { a.Subject = strings.Repeat("s", 65) },
		"no subject":             func(a *port.Attention) { a.Subject = "" },
		"anonymous acknowledged": func(a *port.Attention) { a.End = &port.AttentionEnd{Outcome: port.AttentionAcknowledged} },
		"resolution by someone": func(a *port.Attention) {
			a.End = &port.AttentionEnd{Outcome: port.AttentionResolved, By: "ses-1"}
		},
	}
	for name, spoil := range spoiled {
		a := openCard()
		spoil(&a)

		if a.Check() == nil {
			t.Errorf("%s passes Check", name)
		}
	}
}

// TestAttentionEvents_wire: each attention event stamps its kind at version
// 1 and carries the fields docs/api.md names.
func TestAttentionEvents_wire(t *testing.T) {
	cases := []struct {
		payload port.EventPayload
		kind    string
		json    string
	}{
		{
			port.AttentionRaised{Attention: "att-1", Kind: port.AttentionApproval, Subject: "apr-1", Title: "Scout needs your approval: Send an email", Body: "To ada@example.com"},
			"attention.raised",
			`{"attention_id":"att-1","kind":"approval","subject_id":"apr-1","title":"Scout needs your approval: Send an email","body":"To ada@example.com"}`,
		},
		{
			port.AttentionEscalated{Attention: "att-1", Stage: port.StagePushed},
			"attention.escalated",
			`{"attention_id":"att-1","stage":"pushed"}`,
		},
		{
			port.AttentionEnded{Attention: "att-1", Subject: "apr-1", Outcome: port.AttentionAcknowledged},
			"attention.ended",
			`{"attention_id":"att-1","subject_id":"apr-1","outcome":"acknowledged"}`,
		},
		{
			port.AttentionEnded{Attention: "att-1", Subject: "apr-1", Outcome: port.AttentionResolved},
			"attention.ended",
			`{"attention_id":"att-1","subject_id":"apr-1","outcome":"resolved"}`,
		},
	}
	for _, c := range cases {
		var e port.Event
		if err := e.SetPayload(c.payload); err != nil {
			t.Fatal(err)
		}

		if string(e.Kind) != c.kind || e.KindVersion != 1 {
			t.Errorf("%T: kind %s v%d, want %s v1", c.payload, e.Kind, e.KindVersion, c.kind)
		}

		if !sameJSONText(t, e.Payload, c.json) {
			t.Errorf("%T: payload %s, want %s", c.payload, e.Payload, c.json)
		}
	}
}

// TestAttention_fitsOnePush: the largest attention Check accepts, in the
// runes JSON escapes longest, still fits one push.
func TestAttention_fitsOnePush(t *testing.T) {
	id := func(c string) string { return strings.Repeat(c, 64) }
	lineSeparator := string(rune(0x2028))
	a := port.Attention{
		ID: port.AttentionID(id("a")), Bot: port.BotID(id("b")), Kind: port.AttentionMemoryEntry, Subject: id("s"),
		Title: strings.Repeat("<", port.MaxAttentionTitleRunes), Body: strings.Repeat(lineSeparator, port.MaxAttentionBodyRunes),
		Stage: port.StageNotified, RaisedAt: time.Now(), NextAt: time.Now().Add(time.Minute),
	}
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}

	var plain bytes.Buffer
	if err := port.WriteJSON(&plain, a.Push()); err != nil {
		t.Fatal(err)
	}

	if plain.Len() > port.MaxPushPayload {
		t.Errorf("the largest attention's push is %d bytes, over %d", plain.Len(), port.MaxPushPayload)
	}
}

// TestAttentionPush_wire: the push plaintext the service worker reads.
func TestAttentionPush_wire(t *testing.T) {
	got, err := json.Marshal(port.AttentionPush{
		Attention: "att-1", Bot: "bot-1", Kind: port.AttentionMCPQuestion, Subject: "eli-1", Title: "Scout: Docs needs your answer", Body: "Which space?",
	})
	if err != nil {
		t.Fatal(err)
	}

	want := `{"attention_id":"att-1","bot_id":"bot-1","kind":"mcp_question","subject_id":"eli-1","title":"Scout: Docs needs your answer","body":"Which space?"}`
	if !sameJSONText(t, got, want) {
		t.Errorf("push = %s, want %s", got, want)
	}
}

func sameJSONText(t *testing.T, got []byte, want string) bool {
	t.Helper()

	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatal(err)
	}

	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}

	return reflect.DeepEqual(g, w)
}
