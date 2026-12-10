package http_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

// listedTeams reads the answer of GET /v1/teams as root, the instance
// admin, with the keys of each team it shows.
func (o *org) listedTeams() (raw []byte, teams []map[string]any) {
	o.t.Helper()

	status, raw := o.do("root", "GET", "/v1/teams", "")
	if status != 200 {
		o.t.Fatalf("GET /v1/teams as the admin: %d %s, want 200", status, raw)
	}

	var body struct {
		Teams []map[string]any `json:"teams"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		o.t.Fatalf("decode %s: %v", raw, err)
	}

	return raw, body.Teams
}

// TestTeamList_showsTheAdminOnlyWhatItNeeds: the admin lists every team
// with its ID, its name and whether it has a sign-in provider, and with no
// other key; setting and removing a provider moves the last. The repo's
// contract orders the list, and teams made in one instant have no order
// but their IDs, so the test sorts them by name.
func TestTeamList_showsTheAdminOnlyWhatItNeeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())

		want := func(a, b bool) []map[string]any {
			return []map[string]any{
				{"id": string(o.team["A"]), "name": "Team A", "has_sso_provider": a},
				{"id": string(o.team["B"]), "name": "Team B", "has_sso_provider": b},
			}
		}

		check := func(when string, wantA, wantB bool) {
			t.Helper()

			_, got := o.listedTeams()
			slices.SortFunc(got, func(a, b map[string]any) int { return cmp.Compare(fmt.Sprint(a["name"]), fmt.Sprint(b["name"])) })

			if !jsonEqual(got, want(wantA, wantB)) {
				t.Errorf("%s the list is %v, want %v", when, got, want(wantA, wantB))
			}
		}

		check("with a provider for team A", true, false)

		provider := fmt.Sprintf(`{"issuer":"https://idp.example","client_id":"dalbang","client_secret":%q,"email_domain":"b.example.com"}`, "secret-b")
		o.wantJSON("root", call{"PUT", "/v1/teams/" + string(o.team["B"]) + "/sso", provider}, 200, nil)
		check("once team B has one too", true, true)

		o.wantJSON("root", call{"DELETE", "/v1/teams/" + string(o.team["A"]) + "/sso", ""}, 204, nil)
		check("once team A's was removed", false, true)
	})
}

func jsonEqual(a, b any) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)

	return errA == nil && errB == nil && string(left) == string(right)
}

// TestTeamList_isBlindToWhatTheTeamHolds: nothing the people of a team do
// changes the answer but its name: members joining, a Team Bot and a
// published skill, a new policy and the audit log's growth leave its bytes
// as they were, so the list reveals no member and no data, while a new
// name shows.
func TestTeamList_isBlindToWhatTheTeamHolds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrg(t, memrepo.New())
		before, teams := o.listedTeams()

		for _, team := range teams {
			if keys := slices.Sorted(maps.Keys(team)); !slices.Equal(keys, []string{"has_sso_provider", "id", "name"}) {
				t.Fatalf("a listed team carries the keys %v, want its id, name and has_sso_provider only", keys)
			}
		}

		teamID := string(o.team["A"])
		policy := port.DefaultTeamPolicy
		policy.RootCommands, policy.ActionRecording, policy.Retention.MessagesDays = true, true, 30
		encoded, err := json.Marshal(policy)
		if err != nil {
			t.Fatal(err)
		}

		o.person("late", port.RoleMember)
		o.wantJSON("late", call{"POST", "/v1/teams/join", fmt.Sprintf(`{"code":%q}`, o.invite("ownerA", port.TeamManager))}, 200, nil)

		var bot struct {
			ID port.BotID `json:"id"`
		}
		o.wantJSON("memberA", call{"POST", "/v1/bots", `{"name":"Extra","model":{"provider":"xai","id":"grok-team"},"instructions":""}`}, 201, &bot)
		o.wantJSON("memberA", call{"POST", "/v1/bots/" + string(bot.ID) + "/share", `{"shared":true}`}, 200, nil)
		o.wantJSON("ownerA", call{"PUT", "/v1/teams/" + teamID + "/policy", fmt.Sprintf(`{"name":"Team A","policy":%s}`, encoded)}, 200, nil)

		if after, _ := o.listedTeams(); string(after) != string(before) {
			t.Errorf("after the team's people acted the list is %s, want %s", after, before)
		}

		o.wantJSON("ownerA", call{"PUT", "/v1/teams/" + teamID + "/policy", fmt.Sprintf(`{"name":"Renamed","policy":%s}`, encoded)}, 200, nil)

		if renamed, _ := o.listedTeams(); string(renamed) == string(before) {
			t.Error("a team's new name did not reach the list")
		}
	})
}
