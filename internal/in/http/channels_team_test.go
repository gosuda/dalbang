package http_test

import (
	"fmt"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/fake/memrepo"
)

// TestChannels_aChatWithATeamBotHoldsNone: a member's chat with a Team Bot
// takes no channel and no X link, which answer conflict, since its team
// archives it when the Team Bot stops being shared and brings it back, and
// a channel would pass over what came meanwhile. The Team Bot's owner is
// not refused on the Team Bot itself.
func TestChannels_aChatWithATeamBotHoldsNone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())

		for _, c := range []struct{ what, path, body string }{
			{"channel", "/v1/bots/%s/channels", o.bodyOf("POST /v1/bots/{id}/channels")},
			{"X link", "/v1/bots/%s/x-link", ""},
		} {
			status, raw := o.do("memberA", "POST", fmt.Sprintf(c.path, o.chat["A"]), c.body)
			if codeOf(status, raw) != "conflict" {
				t.Errorf("a %s on memberA's chat: %s, want conflict", c.what, errorOf(status, raw))
			}

			status, raw = o.do("ownerA", "POST", fmt.Sprintf(c.path, o.teamBot["A"]), c.body)
			if codeOf(status, raw) == "conflict" {
				t.Errorf("a %s on the Team Bot itself: %s, want it not refused as a chat", c.what, errorOf(status, raw))
			}
		}
	})
}
