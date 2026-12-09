package port_test

import (
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestCheckMemoryDecision_onlyPendingDecidedOnce: the owner's decision moves
// a pending entry to active or rejected and nothing else; any decision on a
// decided or active entry conflicts, so the first decision stands.
func TestCheckMemoryDecision_onlyPendingDecidedOnce(t *testing.T) {
	const ok, conflict, invalid = "ok", "conflict", "invalid"

	want := map[port.MemoryState]map[port.MemoryState]string{
		port.MemoryPending:  {port.MemoryPending: invalid, port.MemoryActive: ok, port.MemoryRejected: ok, "archived": invalid},
		port.MemoryActive:   {port.MemoryPending: invalid, port.MemoryActive: conflict, port.MemoryRejected: conflict, "archived": invalid},
		port.MemoryRejected: {port.MemoryPending: invalid, port.MemoryActive: conflict, port.MemoryRejected: conflict, "archived": invalid},
	}

	for from, row := range want {
		for to, outcome := range row {
			err := port.CheckMemoryDecision(from, to)

			got := ok
			if code, _ := port.Classify(err); err != nil {
				got = string(code)
			}

			if got != outcome {
				t.Errorf("decide %s to %s: %v, want %s", from, to, err, outcome)
			}
		}
	}
}

// TestInitialMemoryState_pendingForAnyoneButOwner: only the bot's owner
// writes its memory without approval.
func TestInitialMemoryState_pendingForAnyoneButOwner(t *testing.T) {
	if got := port.InitialMemoryState("acc-ada", "acc-ada"); got != port.MemoryActive {
		t.Errorf("the owner's own entry starts %s, want active", got)
	}

	if got := port.InitialMemoryState("acc-ada", "acc-grace"); got != port.MemoryPending {
		t.Errorf("another account's entry starts %s, want pending", got)
	}
}

// TestMemoryInput_Validate: every turn's context carries each entry, so
// text is bounded, and the kind is one of the four.
func TestMemoryInput_Validate(t *testing.T) {
	cases := []struct {
		in    port.MemoryInput
		field string
	}{
		{port.MemoryInput{Kind: port.MemoryWorkLog, Text: "Filed the expense report."}, ""},
		{port.MemoryInput{Kind: port.MemoryFact, Text: strings.Repeat("가", 1000)}, ""},
		{port.MemoryInput{Kind: port.MemoryFact, Text: strings.Repeat("가", 1001)}, "text"},
		{port.MemoryInput{Kind: port.MemoryRule, Text: ""}, "text"},
		{port.MemoryInput{Kind: port.MemoryRule, Text: "bell\a"}, "text"},
		{port.MemoryInput{Kind: "secret", Text: "x"}, "kind"},
	}

	for _, tc := range cases {
		checkField(t, tc.in.Validate(), tc.field)
	}
}

// TestMemorySource_Validate: a chat source names no call and a tool call
// source names one, so the source says which result the text came from.
func TestMemorySource_Validate(t *testing.T) {
	cases := []struct {
		s  port.MemorySource
		ok bool
	}{
		{port.MemorySource{Kind: port.SourceChat, Task: "task-1"}, true},
		{port.MemorySource{Kind: port.SourceToolCall, Task: "task-1", Call: "call-1"}, true},
		{port.MemorySource{Kind: port.SourceChat, Task: "task-1", Call: "call-1"}, false},
		{port.MemorySource{Kind: port.SourceToolCall, Task: "task-1"}, false},
		{port.MemorySource{Kind: port.SourceChat}, false},
		{port.MemorySource{Kind: "voice", Task: "task-1"}, false},
	}

	for _, tc := range cases {
		if err := tc.s.Validate(); (err == nil) != tc.ok {
			t.Errorf("%+v.Validate() = %v, want ok %v", tc.s, err, tc.ok)
		}
	}
}

// checkField reports an error unless err is nil for an empty field, or
// holds an *InvalidError for field first.
func checkField(t *testing.T, err error, field string) {
	t.Helper()

	if got := invalidField(err); got != field || field == "" && err != nil {
		t.Errorf("error %v, want an invalid field %q, or no error for none", err, field)
	}
}
