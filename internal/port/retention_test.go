package port_test

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestTranscriptCut_dropsTheLongestOldPrefixThatEndsBeforeATurn: the oracle
// tries every prefix length and keeps the largest whose messages are all
// older than the cutoff and after which a user message, or nothing, comes.
func TestTranscriptCut_dropsTheLongestOldPrefixThatEndsBeforeATurn(t *testing.T) {
	r := rand.New(rand.NewPCG(4, 2))
	roles := []port.MessageRole{port.MessageUser, port.MessageAssistant, port.MessageTool}
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	for range 5000 {
		n := r.IntN(9)
		msgs := make([]port.Message, n)
		appended := make([]time.Time, n)
		at := base
		for i := range msgs {
			msgs[i].Role = roles[r.IntN(len(roles))]
			at = at.Add(time.Duration(r.IntN(3)) * time.Hour)
			appended[i] = at
		}
		before := base.Add(time.Duration(r.IntN(2*n+2)) * time.Hour)

		if want := longestCut(msgs, appended, before); want != port.TranscriptCut(msgs, appended, before) {
			t.Fatalf("TranscriptCut(%v, %v, %v) = %d, want %d", msgs, appended, before, port.TranscriptCut(msgs, appended, before), want)
		}
	}
}

// longestCut tries every prefix length m and keeps the largest whose
// messages are all older than before and after which a user message, or
// nothing, comes.
func longestCut(msgs []port.Message, appended []time.Time, before time.Time) int {
	want := 0
	for m := range len(msgs) + 1 {
		old := !slices.ContainsFunc(appended[:m], func(a time.Time) bool { return !a.Before(before) })

		if old && (m == len(msgs) || msgs[m].Role == port.MessageUser) {
			want = m
		}
	}

	return want
}
