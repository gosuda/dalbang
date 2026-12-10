package http_test

import (
	"context"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeTeams is a port.Teams, TeamMembers and TeamBots whose answers each
// test sets. Every use case records its call.
type fakeTeams struct {
	teamList    []port.TeamSummary
	teamOut     port.Team
	memberOut   port.Member
	auditEvents []port.Event
	chat        port.Bot
	chatCreated bool
	// teamErr fails every use case.
	teamErr error

	mu sync.Mutex
	// +checklocks:mu
	teamCalls []any
}

type (
	createTeamCall struct {
		p  port.Principal
		in port.TeamInput
	}
	listTeamsCall     struct{ p port.Principal }
	setTeamPolicyCall struct {
		p port.Principal
		t port.Team
	}
	teamAuditCall struct {
		p port.Principal
		q port.AuditQuery
	}
	setMemberRoleCall struct {
		p port.Principal
		m port.Membership
	}
	removeMemberCall struct {
		p       port.Principal
		team    port.TeamID
		account port.AccountID
	}
	joinTeamCall struct {
		p    port.Principal
		code string
	}
	shareBotCall struct {
		p     port.Principal
		bot   port.BotID
		share bool
	}
	openTeamBotChatCall struct {
		p   port.Principal
		bot port.BotID
	}
)

func newFakeTeams() *fakeTeams {
	created := time.Date(2026, 12, 10, 18, 30, 0, 0, seoul)

	return &fakeTeams{
		teamList: []port.TeamSummary{{ID: "team-1", Name: "Research", HasSSOProvider: true}},
		teamOut: port.Team{
			ID: "team-1", Name: "Research", CreatedAt: created,
			Policy: port.TeamPolicy{
				Network:   port.NetworkPolicy{Mode: port.NetworkDefaultsAndAllowlist, Rules: []port.NetworkRule{"*.example.com"}},
				Retention: port.RetentionPolicy{MessagesDays: 90},
			},
		},
		memberOut: port.Member{
			Membership: port.Membership{Team: "team-1", Account: "account-bo", Role: port.TeamManager, Since: created},
			Email:      "bo@example.com", Name: "Bo",
		},
		auditEvents: []port.Event{{
			Seq: 12, ID: "event-1", Stream: "team/team-1", Kind: port.KindTeamMemberAdded, KindVersion: 1, Time: created,
			Actor: "account/account-ada", Payload: []byte(`{"account_id":"account-bo","role":"manager"}`),
		}},
		chat: port.Bot{
			ID: "bot-chat", Owner: "account-ada", Name: "Dal", Model: port.ModelRef{Provider: port.ProviderXAI, ID: "grok-4"},
			Status: port.BotActive, CreatedAt: created, TeamBot: "bot-team",
		},
	}
}

func (f *fakeTeams) recordTeam(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.teamCalls = append(f.teamCalls, call)
}

func (f *fakeTeams) recordedTeam() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.teamCalls...)
}

func (f *fakeTeams) CreateTeam(_ context.Context, p port.Principal, in port.TeamInput) (port.Team, error) {
	f.recordTeam(createTeamCall{p, in})

	return f.teamOut, f.teamErr
}

func (f *fakeTeams) ListTeams(_ context.Context, p port.Principal) ([]port.TeamSummary, error) {
	f.recordTeam(listTeamsCall{p})

	return f.teamList, f.teamErr
}

func (f *fakeTeams) MyTeam(context.Context, port.Principal) (port.Team, port.Membership, error) {
	return f.teamOut, f.memberOut.Membership, f.teamErr
}

func (f *fakeTeams) SetTeamPolicy(_ context.Context, p port.Principal, t port.Team) (port.Team, error) {
	f.recordTeam(setTeamPolicyCall{p, t})

	return f.teamOut, f.teamErr
}

func (f *fakeTeams) TeamAudit(_ context.Context, p port.Principal, q port.AuditQuery) ([]port.Event, error) {
	f.recordTeam(teamAuditCall{p, q})

	return f.auditEvents, f.teamErr
}

func (f *fakeTeams) ListMembers(context.Context, port.Principal, port.TeamID) ([]port.Member, error) {
	return []port.Member{f.memberOut}, f.teamErr
}

func (f *fakeTeams) SetMemberRole(_ context.Context, p port.Principal, m port.Membership) (port.Member, error) {
	f.recordTeam(setMemberRoleCall{p, m})

	return f.memberOut, f.teamErr
}

func (f *fakeTeams) RemoveMember(_ context.Context, p port.Principal, team port.TeamID, account port.AccountID) error {
	f.recordTeam(removeMemberCall{p, team, account})

	return f.teamErr
}

func (f *fakeTeams) JoinTeam(_ context.Context, p port.Principal, code string) (port.Membership, error) {
	f.recordTeam(joinTeamCall{p, code})

	return f.memberOut.Membership, f.teamErr
}

func (f *fakeTeams) ShareBot(_ context.Context, p port.Principal, bot port.BotID, share bool) (port.Bot, error) {
	f.recordTeam(shareBotCall{p, bot, share})

	return f.chat, f.teamErr
}

func (f *fakeTeams) ListTeamBots(context.Context, port.Principal) ([]port.Bot, error) {
	return []port.Bot{f.chat}, f.teamErr
}

func (f *fakeTeams) OpenTeamBotChat(_ context.Context, p port.Principal, bot port.BotID) (port.Bot, bool, error) {
	f.recordTeam(openTeamBotChatCall{p, bot})

	return f.chat, f.chatCreated, f.teamErr
}
