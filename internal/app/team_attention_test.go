package app_test

import (
	"slices"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// TestChatMemory_aProposalRaisesTheTeamBotOwnersAttention: the entry a
// member's chat proposes waits for the Team Bot's owner, so the attention of
// state-table row 25 is the Team Bot's, whose owner it asks, and not the
// member's chat's. The owner's decision resolves it.
func TestChatMemory_aProposalRaisesTheTeamBotOwnersAttention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tm := newTeam(t, port.TeamMember)
		ctx := t.Context()

		tm.model.Script(model.Calls(remembering("call-1", port.MemoryFact, "Bob reviews the release notes.")), model.Text("Noted."))
		must(tm.app.PostMessage(ctx, tm.bob, tm.chat.ID, port.ChatMessage{Text: "Remember that I review the notes"}))(t, "PostMessage")
		synctest.Wait()

		entries := tm.memory()
		i := slices.IndexFunc(entries, func(e port.MemoryEntry) bool { return e.Text == "Bob reviews the release notes." })
		if i < 0 {
			t.Fatalf("the Team Bot's memory %+v lacks the proposal", entries)
		}

		entry := entries[i].ID
		wantRaised(t, tm.bots, port.AttentionRaised{Kind: port.AttentionMemoryEntry, Subject: string(entry), Title: tm.bot.Name + " has a memory entry to approve"})

		at := tm.attentionOf(port.AttentionMemoryEntry)
		if at.Bot != tm.bot.ID || at.Stage != port.StageNotified || at.End != nil {
			t.Errorf("attention %+v, want the Team Bot's, open and notified", at)
		}

		must(tm.app.DecideMemoryEntry(ctx, tm.p, entry, true))(t, "DecideMemoryEntry")
		wantResolved(t, tm.bots, at.ID)
	})
}
