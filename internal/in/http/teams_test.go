package http_test

import (
	"reflect"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func teamJSON(t port.Team) map[string]any {
	rules := []any{}
	for _, r := range t.Policy.Network.Rules {
		rules = append(rules, string(r))
	}

	return map[string]any{
		"id": string(t.ID), "name": t.Name, "created_at": t.CreatedAt.UTC().Format(time.RFC3339Nano),
		"policy": map[string]any{
			"network":       map[string]any{"mode": string(t.Policy.Network.Mode), "rules": rules},
			"root_commands": t.Policy.RootCommands,
			"retention": map[string]any{
				"messages_days": float64(t.Policy.Retention.MessagesDays), "computers_days": float64(t.Policy.Retention.ComputersDays),
			},
			"action_recording": t.Policy.ActionRecording,
		},
	}
}

func memberJSON(m port.Member) map[string]any {
	return map[string]any{
		"account_id": string(m.Membership.Account), "email": m.Email, "name": m.Name, "role": string(m.Membership.Role),
		"since": m.Membership.Since.UTC().Format(time.RFC3339Nano),
	}
}

// TestNew_teamRoutes: each team route hands its use case the team, member,
// bot and query the request names, and answers in the wire format of
// docs/api.md, every time in UTC.
func TestNew_teamRoutes(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	p := f.principal
	policy := map[string]any{
		"network":   map[string]any{"mode": "allowlist_only", "rules": []any{"example.com"}},
		"retention": map[string]any{"messages_days": 30, "computers_days": 0}, "root_commands": true, "action_recording": true,
	}
	wantPolicy := port.TeamPolicy{
		Network:      port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"example.com"}},
		RootCommands: true, Retention: port.RetentionPolicy{MessagesDays: 30}, ActionRecording: true,
	}
	self := memberJSON(port.Member{Membership: f.memberOut.Membership, Email: p.Account.Email, Name: p.Account.Name})
	audit := map[string]any{"events": []any{map[string]any{
		"seq": float64(12), "kind": "team.member_added", "time": f.auditEvents[0].Time.UTC().Format(time.RFC3339Nano),
		"actor": "account/account-ada", "payload": map[string]any{"account_id": "account-bo", "role": "manager"},
	}}}
	chat := map[string]any{
		"id": "bot-chat", "owner": "account-ada", "name": "Dal", "model": map[string]any{"provider": "xai", "id": "grok-4"},
		"instructions": "", "status": "active", "created_at": f.chat.CreatedAt.UTC().Format(time.RFC3339Nano), "team_bot_id": "bot-team",
	}

	cases := []struct {
		name, method, path string
		body               map[string]any
		wantStatus         int
		want               map[string]any
		wantCall           any
	}{
		{"create", "POST", "/v1/teams", map[string]any{"name": "Research", "owner_id": "account-bo"}, 201, teamJSON(f.teamOut), createTeamCall{p, port.TeamInput{Name: "Research", Owner: "account-bo"}}},
		{"list", "GET", "/v1/teams", nil, 200, map[string]any{"teams": []any{map[string]any{"id": "team-1", "name": "Research", "has_sso_provider": true}}}, listTeamsCall{p}},
		{"mine", "GET", "/v1/team", nil, 200, map[string]any{"team": teamJSON(f.teamOut), "membership": self}, nil},
		{"policy", "PUT", "/v1/teams/team-1/policy", map[string]any{"name": "Lab", "policy": policy}, 200, teamJSON(f.teamOut), setTeamPolicyCall{p, port.Team{ID: "team-1", Name: "Lab", Policy: wantPolicy}}},
		{"members", "GET", "/v1/teams/team-1/members", nil, 200, map[string]any{"members": []any{memberJSON(f.memberOut)}}, nil},
		{"role", "PUT", "/v1/teams/team-1/members/account-bo", map[string]any{"role": "member"}, 200, memberJSON(f.memberOut), setMemberRoleCall{p, port.Membership{Team: "team-1", Account: "account-bo", Role: port.TeamMember}}},
		{"remove", "DELETE", "/v1/teams/team-1/members/account-bo", nil, 204, nil, removeMemberCall{p, "team-1", "account-bo"}},
		{"join", "POST", "/v1/teams/join", map[string]any{"code": "code-1"}, 200, self, joinTeamCall{p, "code-1"}},
		{"audit", "GET", "/v1/teams/team-1/audit", nil, 200, audit, teamAuditCall{p, port.AuditQuery{Team: "team-1", Limit: 50}}},
		{"audit page", "GET", "/v1/teams/team-1/audit?after=12&limit=5", nil, 200, audit, teamAuditCall{p, port.AuditQuery{Team: "team-1", After: 12, Limit: 5}}},
		{"share", "POST", "/v1/bots/bot-1/share", map[string]any{"shared": true}, 200, chat, shareBotCall{p, "bot-1", true}},
		{"team bots", "GET", "/v1/team/bots", nil, 200, map[string]any{"bots": []any{chat}}, nil},
		{"open chat", "POST", "/v1/team/bots/bot-team/chat", nil, 200, chat, openTeamBotChatCall{p, "bot-team"}},
		{"team skills", "GET", "/v1/team/skills", nil, 200, map[string]any{"skills": []any{skillJSON(f.skill, nil)}}, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()

			body := ""
			if tc.body != nil {
				body = jsonObject(t, tc.body)
			}

			r := newRequest(t, tc.method, tc.path, body)
			r.Header.Set("Authorization", "Bearer "+f.accessToken)

			rec, got := serve(t, newHandler(t, f), r)

			if rec.Code != tc.wantStatus || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("answer %d %v, want %d %v", rec.Code, got, tc.wantStatus, tc.want)
			}

			if calls := f.recordedTeam(); tc.wantCall != nil && (len(calls) != 1 || !reflect.DeepEqual(calls[0], tc.wantCall)) {
				t.Errorf("the use cases got %+v, want %+v", calls, tc.wantCall)
			}
		})
	}
}

// TestNew_teamBotChatCreated: opening a chat answers 201 only when the call
// created it, and an audit page that is not a whole number is refused
// before the use case sees it.
func TestNew_teamBotChatCreated(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	f.chatCreated = true
	h := newHandler(t, f)

	r := newRequest(t, "POST", "/v1/team/bots/bot-team/chat", "")
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	if rec, _ := serve(t, h, r); rec.Code != 201 {
		t.Errorf("a new chat answered %d, want 201", rec.Code)
	}

	r = newRequest(t, "GET", "/v1/teams/team-1/audit?limit=many", "")
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	if rec, got := serve(t, h, r); rec.Code != 400 || got["field"] != "limit" {
		t.Errorf("a limit of many answered %d %v, want invalid limit", rec.Code, got)
	}

	if calls := f.recordedTeam(); len(calls) != 1 {
		t.Errorf("the use cases got %+v, want the chat's open only", calls)
	}
}
