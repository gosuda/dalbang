package porttest

import (
	"context"
	"errors"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var teamChecks = []check{
	{"TeamCreateMakesItsOwner", checkTeamCreateMakesItsOwner},
	{"TeamOneTeamPerAccount", checkTeamOneTeamPerAccount},
	{"TeamKeepsAnOwner", checkTeamKeepsAnOwner},
	{"TeamMemberWhoSharesStays", checkTeamMemberWhoSharesStays},
	{"TeamPolicyMustBeValid", checkTeamPolicyMustBeValid},
	{"TeamBotSharingAndChats", checkTeamBotSharingAndChats},
	{"TeamSkillsOfMembersOnly", checkTeamSkillsOfMembersOnly},
	{"InviteTeamPlacement", checkInviteTeamPlacement},
	{"SSOProviders", checkSSOProviders},
	{"SSOIdentitiesByIssuerAndSubject", checkSSOIdentities},
	{"SSOFlowsAndGrantsTakenOnce", checkSSOFlowsAndGrantsTakenOnce},
	{"LapsedSignInsDropped", checkLapsedSignInsDropped},
	{"ArchivedBotsStayPrivate", checkArchivedBotsStayPrivate},
	{"RetentionTranscriptPrefix", checkRetentionTranscriptPrefix},
	{"RetentionStreamEvents", checkRetentionStreamEvents},
	{"RetentionLastTaskStart", checkRetentionLastTaskStart},
	{"ExportCursorOnlyMovesOn", checkExportCursorOnlyMovesOn},
}

// policy has a rule, so a store that drops rules fails the round trip.
var policy = port.TeamPolicy{
	Network:         port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"*.example.com", "203.0.113.0/24"}},
	RootCommands:    true,
	Retention:       port.RetentionPolicy{MessagesDays: 90, ComputersDays: 365},
	ActionRecording: true,
}

func newTeam(id port.TeamID) port.Team {
	return port.Team{ID: id, Name: "Team " + string(id), Policy: policy, CreatedAt: created}
}

// addTeam stores team id with a new account as its owner, and returns the
// owner.
func addTeam(t *testing.T, repo port.Repo, id port.TeamID, owner port.AccountID) port.Account {
	t.Helper()

	a := addAccount(t, repo, owner, string(owner)+"@example.com")
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateTeam(ctx, newTeam(id), a.ID) })

	return a
}

// addMember stores m's account, new, and m.
func addMember(t *testing.T, repo port.Repo, m port.Membership) {
	t.Helper()

	addAccount(t, repo, m.Account, string(m.Account)+"@example.com")
	commit(t, repo, addMemberTx(m))
}

func addMemberTx(m port.Membership) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.AddMember(ctx, m) }
}

func membershipOf(account port.AccountID) func(ctx context.Context, tx port.RepoTx) (port.Membership, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.Membership, error) { return tx.Membership(ctx, account) }
}

func setRole(team port.TeamID, account port.AccountID, role port.TeamRole) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.SetMemberRole(ctx, team, account, role) }
}

func removeMember(team port.TeamID, account port.AccountID) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.RemoveMember(ctx, team, account) }
}

func setBotTeam(bot port.BotID, team port.TeamID) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.SetBotTeam(ctx, bot, team) }
}

// checkTeamCreateMakesItsOwner: a team comes back whole with its policy,
// its creator is its owner since its creation, its members come oldest
// first, and a taken ID conflicts.
func checkTeamCreateMakesItsOwner(t *testing.T, repo port.Repo) {
	owner := addTeam(t, repo, "team-1", "acc-owner")
	addMember(t, repo, port.Membership{Team: "team-1", Account: "acc-b", Role: port.TeamMember, Since: created.Add(time.Hour)})
	addMember(t, repo, port.Membership{Team: "team-1", Account: "acc-a", Role: port.TeamManager, Since: created.Add(time.Hour)})

	deepEqual(t, "team", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.Team, error) { return tx.Team(ctx, "team-1") }),
		newTeam("team-1"))
	deepEqual(t, "owner's membership", read(t, repo, membershipOf(owner.ID)),
		port.Membership{Team: "team-1", Account: owner.ID, Role: port.TeamOwner, Since: created})

	members := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Membership, error) { return tx.Members(ctx, "team-1") })
	order := make([]port.AccountID, len(members))
	for i, m := range members {
		order[i] = m.Account
	}
	deepEqual(t, "members in order", order, []port.AccountID{owner.ID, "acc-a", "acc-b"})

	other := addAccount(t, repo, "acc-other", "other@example.com")
	failsWith(t, repo, port.ErrConflict, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateTeam(ctx, newTeam("team-1"), other.ID)
	})
	failsWith(t, repo, port.ErrNotFound, onlyErr(membershipOf(other.ID)))
	failsWith(t, repo, port.ErrNotFound, onlyErr(func(ctx context.Context, tx port.RepoTx) (port.Team, error) { return tx.Team(ctx, "team-missing") }))
}

// checkTeamOneTeamPerAccount: an account in a team neither joins another
// nor founds one, and the refused team is not stored.
func checkTeamOneTeamPerAccount(t *testing.T, repo port.Repo) {
	addTeam(t, repo, "team-1", "acc-owner")
	addTeam(t, repo, "team-2", "acc-owner-2")

	failsWith(t, repo, port.ErrConflict, addMemberTx(port.Membership{Team: "team-2", Account: "acc-owner", Role: port.TeamMember, Since: created}))
	failsWith(t, repo, port.ErrConflict, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateTeam(ctx, newTeam("team-3"), "acc-owner")
	})
	failsWith(t, repo, port.ErrNotFound, onlyErr(func(ctx context.Context, tx port.RepoTx) (port.Team, error) { return tx.Team(ctx, "team-3") }))
	refused(t, repo, "AddMember of a missing account", addMemberTx(port.Membership{Team: "team-1", Account: "acc-missing", Role: port.TeamMember, Since: created}))
	addAccount(t, repo, "acc-x", "x@example.com")
	refused(t, repo, "AddMember to a missing team", addMemberTx(port.Membership{Team: "team-missing", Account: "acc-x", Role: port.TeamMember, Since: created}))
	refused(t, repo, "AddMember with a bad role", addMemberTx(port.Membership{Team: "team-1", Account: "acc-x", Role: "Owner", Since: created}))
}

// checkTeamKeepsAnOwner: the last owner is neither demoted nor removed; with
// a second owner both succeed; a member of another team is not found.
func checkTeamKeepsAnOwner(t *testing.T, repo port.Repo) {
	owner := addTeam(t, repo, "team-1", "acc-owner")

	failsWith(t, repo, port.ErrConflict, setRole("team-1", owner.ID, port.TeamManager))
	failsWith(t, repo, port.ErrConflict, removeMember("team-1", owner.ID))

	addMember(t, repo, port.Membership{Team: "team-1", Account: "acc-second", Role: port.TeamMember, Since: created})
	commit(t, repo, setRole("team-1", "acc-second", port.TeamOwner))
	commit(t, repo, setRole("team-1", owner.ID, port.TeamManager))
	commit(t, repo, removeMember("team-1", owner.ID))
	failsWith(t, repo, port.ErrNotFound, onlyErr(membershipOf(owner.ID)))
	failsWith(t, repo, port.ErrConflict, removeMember("team-1", "acc-second"))

	addTeam(t, repo, "team-2", "acc-owner-2")
	failsWith(t, repo, port.ErrNotFound, setRole("team-2", "acc-second", port.TeamMember))
	failsWith(t, repo, port.ErrNotFound, removeMember("team-2", "acc-second"))
}

// checkTeamMemberWhoSharesStays: a member who shares a bot or a skill is
// not removed until it shares neither.
func checkTeamMemberWhoSharesStays(t *testing.T, repo port.Repo) {
	addTeam(t, repo, "team-1", "acc-owner")
	addMember(t, repo, port.Membership{Team: "team-1", Account: "acc-m", Role: port.TeamMember, Since: created})

	commit(t, repo, createBot(newBot("bot-1", "acc-m", created)))
	commit(t, repo, setBotTeam("bot-1", "team-1"))
	failsWith(t, repo, port.ErrConflict, removeMember("team-1", "acc-m"))
	commit(t, repo, setBotTeam("bot-1", ""))

	s := newSkill("skill-1", "acc-m", "weekly-report")
	s.Team = "team-1"
	commit(t, repo, createSkill(s))
	failsWith(t, repo, port.ErrConflict, removeMember("team-1", "acc-m"))
	s.Team = ""
	commit(t, repo, updateSkill(s))

	commit(t, repo, removeMember("team-1", "acc-m"))
}

// checkTeamPolicyMustBeValid: a policy that fails Validate is refused on
// create and update, and an update keeps CreatedAt.
func checkTeamPolicyMustBeValid(t *testing.T, repo port.Repo) {
	addAccount(t, repo, "acc-owner", "owner@example.com")
	bad := newTeam("team-1")
	bad.Policy.Retention.MessagesDays = 7
	refused(t, repo, "CreateTeam with a 7-day retention", func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateTeam(ctx, bad, "acc-owner")
	})

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateTeam(ctx, newTeam("team-1"), "acc-owner")
	})
	refused(t, repo, "UpdateTeam with a 7-day retention", func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateTeam(ctx, bad) })

	next := newTeam("team-1")
	next.Name, next.CreatedAt = "Renamed", created.Add(time.Hour)
	next.Policy.Network = port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"bad.example.com"}}
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateTeam(ctx, next) })

	next.CreatedAt = created
	deepEqual(t, "updated team", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.Team, error) { return tx.Team(ctx, "team-1") }), next)
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateTeam(ctx, newTeam("team-missing")) })
}

// checkTeamBotSharingAndChats: only a member's bot is shared; each member
// opens one chat with a Team Bot of its team; a chat is never shared; an
// update keeps the team and the chat's Team Bot.
func checkTeamBotSharingAndChats(t *testing.T, repo port.Repo) {
	addTeam(t, repo, "team-1", "acc-owner")
	addMember(t, repo, port.Membership{Team: "team-1", Account: "acc-m", Role: port.TeamMember, Since: created})
	addTeam(t, repo, "team-2", "acc-stranger-owner")
	addMember(t, repo, port.Membership{Team: "team-2", Account: "acc-stranger", Role: port.TeamMember, Since: created})

	teamBot := newBot("bot-team", "acc-owner", created)
	commit(t, repo, createBot(teamBot))
	failsWith(t, repo, port.ErrConflict, setBotTeam(teamBot.ID, "team-2"))
	failsWith(t, repo, port.ErrNotFound, setBotTeam("bot-missing", "team-1"))

	chat := newBot("bot-chat", "acc-m", created)
	chat.TeamBot = teamBot.ID
	refused(t, repo, "CreateBot of a chat with a private bot", createBot(chat))

	commit(t, repo, setBotTeam(teamBot.ID, "team-1"))
	teamBot.Team = "team-1"
	deepEqual(t, "Team Bots", read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Bot, error) { return tx.TeamBots(ctx, "team-1") }),
		[]port.Bot{teamBot})

	commit(t, repo, createBot(chat))
	second := newBot("bot-chat-2", "acc-m", created)
	second.TeamBot = teamBot.ID
	failsWith(t, repo, port.ErrConflict, createBot(second))

	stranger := newBot("bot-stranger", "acc-stranger", created)
	stranger.TeamBot = teamBot.ID
	refused(t, repo, "CreateBot of a chat by another team's member", createBot(stranger))

	both := newBot("bot-both", "acc-m", created)
	both.TeamBot, both.Team = teamBot.ID, "team-1"
	refused(t, repo, "CreateBot both shared and a chat", createBot(both))
	refused(t, repo, "SetBotTeam of a chat", setBotTeam(chat.ID, "team-1"))

	renamed := chat
	renamed.Name, renamed.Team, renamed.TeamBot = "Renamed", "team-1", ""
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateBot(ctx, renamed) })
	chat.Name = "Renamed"
	deepEqual(t, "chat after an update", read(t, repo, botOf(chat.ID)), chat)
	deepEqual(t, "chats", read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Bot, error) { return tx.TeamBotChats(ctx, teamBot.ID) }),
		[]port.Bot{chat})

	// A chat's turn proposes to the Team Bot's memory, and waits for its
	// owner.
	commit(t, repo, createTask(newTask("task-chat", chat.ID, port.TaskDone)))
	proposed := port.MemoryEntry{
		ID: "mem-chat", Bot: teamBot.ID, Kind: port.MemoryFact, Text: "The team ships on Fridays.",
		Source: port.MemorySource{Kind: port.SourceChat, Task: "task-chat"}, ProposedBy: "acc-m", State: port.MemoryPending,
		CreatedAt: created, UpdatedAt: created,
	}
	commit(t, repo, createMemory(proposed))
	active := proposed
	active.ID, active.State = "mem-chat-active", port.MemoryActive
	refused(t, repo, "CreateMemoryEntry active from a chat", createMemory(active))
}

// checkTeamSkillsOfMembersOnly: a skill is published only to its owner's
// team, and a team's skills come by owner, then by name.
func checkTeamSkillsOfMembersOnly(t *testing.T, repo port.Repo) {
	addTeam(t, repo, "team-1", "acc-owner")
	addMember(t, repo, port.Membership{Team: "team-1", Account: "acc-a", Role: port.TeamMember, Since: created})
	addAccount(t, repo, "acc-outside", "outside@example.com")

	outside := newSkill("skill-out", "acc-outside", "weekly-report")
	outside.Team = "team-1"
	failsWith(t, repo, port.ErrConflict, createSkill(outside))
	outside.Team = ""
	commit(t, repo, createSkill(outside))
	outside.Team = "team-1"
	failsWith(t, repo, port.ErrConflict, updateSkill(outside))

	var want []port.Skill
	for _, s := range []port.Skill{newSkill("skill-1", "acc-a", "b-skill"), newSkill("skill-2", "acc-a", "a-skill"), newSkill("skill-3", "acc-owner", "c-skill")} {
		s.Team = "team-1"
		commit(t, repo, createSkill(s))
		want = append(want, s)
	}

	deepEqual(t, "team skills", read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Skill, error) { return tx.TeamSkills(ctx, "team-1") }),
		[]port.Skill{want[1], want[0], want[2]})
}

// checkInviteTeamPlacement: an invite into a team keeps its placement; one
// that would make an admin or an owner, or names a missing team, is
// refused.
func checkInviteTeamPlacement(t *testing.T, repo port.Repo) {
	owner := addTeam(t, repo, "team-1", "acc-owner")

	inv := newInvite("inv-1", owner.ID, "")
	inv.Team, inv.TeamRole = "team-1", port.TeamManager
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateInvite(ctx, inv) })
	equalInvite(t, "team invite", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.InviteRecord, error) {
		return tx.InviteByCode(ctx, inv.CodeHash)
	}), inv)

	for name, change := range map[string]func(*port.InviteRecord){
		"admin":        func(i *port.InviteRecord) { i.Role = port.RoleAdmin },
		"owner":        func(i *port.InviteRecord) { i.TeamRole = port.TeamOwner },
		"missing team": func(i *port.InviteRecord) { i.Team = "team-missing" },
		"no role":      func(i *port.InviteRecord) { i.TeamRole = "" },
	} {
		bad := newInvite(port.InviteID("inv-"+name), owner.ID, "")
		bad.Team, bad.TeamRole = "team-1", port.TeamMember
		change(&bad)
		refused(t, repo, "CreateInvite with "+name, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateInvite(ctx, bad) })
	}
}

func newProvider(team port.TeamID, domain string) port.SSOProvider {
	return port.SSOProvider{Team: team, Issuer: "https://idp." + domain, ClientID: "dalbang", ClientSecret: sealed(), EmailDomain: domain, UpdatedAt: created}
}

func putProvider(p port.SSOProvider) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.PutSSOProvider(ctx, p) }
}

// checkSSOProviders: a provider round-trips by team and by domain, a put
// replaces the team's own, a domain of another team conflicts, an unsealed
// secret or a missing team is refused, and a deleted one is gone.
func checkSSOProviders(t *testing.T, repo port.Repo) {
	addTeam(t, repo, "team-1", "acc-owner")
	addTeam(t, repo, "team-2", "acc-owner-2")

	p := newProvider("team-1", "example.com")
	commit(t, repo, putProvider(p))
	p = newProvider("team-1", "example.org")
	commit(t, repo, putProvider(p))
	deepEqual(t, "provider by team", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.SSOProvider, error) {
		return tx.SSOProvider(ctx, "team-1")
	}), p)
	deepEqual(t, "provider by domain", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.SSOProvider, error) {
		return tx.SSOProviderByDomain(ctx, "example.org")
	}), p)
	failsWith(t, repo, port.ErrNotFound, onlyErr(func(ctx context.Context, tx port.RepoTx) (port.SSOProvider, error) {
		return tx.SSOProviderByDomain(ctx, "example.com")
	}))

	failsWith(t, repo, port.ErrConflict, putProvider(newProvider("team-2", "example.org")))

	plain := newProvider("team-2", "example.net")
	plain.ClientSecret = port.Sealed("client-secret-in-the-clear")
	refused(t, repo, "PutSSOProvider with a plaintext secret", putProvider(plain))
	refused(t, repo, "PutSSOProvider of a missing team", putProvider(newProvider("team-missing", "example.net")))

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteSSOProvider(ctx, "team-1") })
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteSSOProvider(ctx, "team-1") })
}

// checkSSOIdentities: an identity is found by issuer and subject; a taken
// pair conflicts, so does a second identity of one account at one issuer,
// and a missing account is refused.
func checkSSOIdentities(t *testing.T, repo port.Repo) {
	a := addAccount(t, repo, "acc-a", "a@example.com")
	addAccount(t, repo, "acc-b", "b@example.com")
	create := func(id port.SSOIdentity) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateSSOIdentity(ctx, id) }
	}

	id := port.SSOIdentity{Issuer: "https://idp.example.com", Subject: "248289761001", Account: a.ID, CreatedAt: created}
	commit(t, repo, create(id))
	deepEqual(t, "identity", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.SSOIdentity, error) {
		return tx.SSOIdentity(ctx, id.Issuer, id.Subject)
	}), id)

	failsWith(t, repo, port.ErrConflict, create(port.SSOIdentity{Issuer: id.Issuer, Subject: id.Subject, Account: "acc-b", CreatedAt: created}))
	failsWith(t, repo, port.ErrConflict, create(port.SSOIdentity{Issuer: id.Issuer, Subject: "other", Account: a.ID, CreatedAt: created}))
	commit(t, repo, create(port.SSOIdentity{Issuer: "https://other.example.com", Subject: id.Subject, Account: a.ID, CreatedAt: created}))
	refused(t, repo, "CreateSSOIdentity of a missing account",
		create(port.SSOIdentity{Issuer: id.Issuer, Subject: "nobody", Account: "acc-missing", CreatedAt: created}))
	failsWith(t, repo, port.ErrNotFound, onlyErr(func(ctx context.Context, tx port.RepoTx) (port.SSOIdentity, error) {
		return tx.SSOIdentity(ctx, id.Issuer, "unknown")
	}))
}

// checkSSOFlowsAndGrantsTakenOnce: a flow and a grant each come back whole
// once and then are gone; a taken hash conflicts; an unsealed verifier is
// refused.
func checkSSOFlowsAndGrantsTakenOnce(t *testing.T, repo port.Repo) {
	addTeam(t, repo, "team-1", "acc-owner")
	challenge := "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"

	f := port.SSOFlow{
		StateHash: newHash(), Team: "team-1", Nonce: "n-0S6_WzA2Mj", Verifier: sealed(), ClientChallenge: challenge,
		Link: "acc-owner", ReturnTo: port.SSOReturnApp, ExpiresAt: created.Add(10 * time.Minute),
	}
	createFlow := func(f port.SSOFlow) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateSSOFlow(ctx, f) }
	}
	takeFlow := func(ctx context.Context, tx port.RepoTx) (port.SSOFlow, error) {
		return tx.TakeSSOFlow(ctx, f.StateHash)
	}

	commit(t, repo, createFlow(f))
	failsWith(t, repo, port.ErrConflict, createFlow(f))
	deepEqual(t, "flow", read(t, repo, takeFlow), f)
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeFlow))

	signIn := f
	signIn.StateHash, signIn.Link = newHash(), ""
	commit(t, repo, createFlow(signIn))
	deepEqual(t, "sign-in flow", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.SSOFlow, error) {
		return tx.TakeSSOFlow(ctx, signIn.StateHash)
	}), signIn)

	plain := f
	plain.StateHash, plain.Verifier = newHash(), port.Sealed("verifier-in-the-clear")
	refused(t, repo, "CreateSSOFlow with a plaintext verifier", createFlow(plain))

	g := port.SSOGrant{CodeHash: newHash(), Account: "acc-owner", ClientChallenge: challenge, ExpiresAt: created.Add(2 * time.Minute)}
	createGrant := func(ctx context.Context, tx port.RepoTx) error { return tx.CreateSSOGrant(ctx, g) }
	takeGrant := func(ctx context.Context, tx port.RepoTx) (port.SSOGrant, error) {
		return tx.TakeSSOGrant(ctx, g.CodeHash)
	}

	commit(t, repo, createGrant)
	failsWith(t, repo, port.ErrConflict, createGrant)
	deepEqual(t, "grant", read(t, repo, takeGrant), g)
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeGrant))
}

// checkArchivedBotsStayPrivate: a shared bot is not archived, an archived
// bot is not shared and none is stored both; a private bot archives.
func checkArchivedBotsStayPrivate(t *testing.T, repo port.Repo) {
	owner := addTeam(t, repo, "team-1", "acc-owner")
	shared := newBot("bot-shared", owner.ID, created)
	commit(t, repo, createBot(shared))
	commit(t, repo, setBotTeam(shared.ID, "team-1"))

	archived := shared
	archived.Status = port.BotArchived
	refused(t, repo, "UpdateBot archiving a shared bot", func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateBot(ctx, archived) })

	commit(t, repo, setBotTeam(shared.ID, ""))
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateBot(ctx, archived) })
	refused(t, repo, "SetBotTeam of an archived bot", setBotTeam(shared.ID, "team-1"))

	born := newBot("bot-born", owner.ID, created)
	born.Status, born.Team = port.BotArchived, "team-1"
	refused(t, repo, "CreateBot of an archived shared bot", createBot(born))
}

// checkLapsedSignInsDropped: the flows and grants whose ExpiresAt is not
// after the time given go, and later ones stay.
func checkLapsedSignInsDropped(t *testing.T, repo port.Repo) {
	addTeam(t, repo, "team-1", "acc-owner")
	challenge := "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	flow := func(expires time.Time) port.SSOFlow {
		return port.SSOFlow{
			StateHash: newHash(), Team: "team-1", Nonce: "n", Verifier: sealed(), ClientChallenge: challenge,
			ReturnTo: port.SSOReturnWeb, ExpiresAt: expires,
		}
	}
	grant := func(expires time.Time) port.SSOGrant {
		return port.SSOGrant{CodeHash: newHash(), Account: "acc-owner", ClientChallenge: challenge, ExpiresAt: expires}
	}

	lapsedFlow, lapsedGrant := flow(created), grant(created.Add(-time.Second))
	liveFlow, liveGrant := flow(created.Add(time.Second)), grant(created.Add(time.Minute))
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.CreateSSOFlow(ctx, lapsedFlow), tx.CreateSSOFlow(ctx, liveFlow),
			tx.CreateSSOGrant(ctx, lapsedGrant), tx.CreateSSOGrant(ctx, liveGrant))
	})

	equal(t, "sign-ins dropped", read(t, repo, func(ctx context.Context, tx port.RepoTx) (int, error) {
		return tx.DropLapsedSignIns(ctx, created)
	}), 2)

	failsWith(t, repo, port.ErrNotFound, onlyErr(func(ctx context.Context, tx port.RepoTx) (port.SSOFlow, error) {
		return tx.TakeSSOFlow(ctx, lapsedFlow.StateHash)
	}))
	failsWith(t, repo, port.ErrNotFound, onlyErr(func(ctx context.Context, tx port.RepoTx) (port.SSOGrant, error) {
		return tx.TakeSSOGrant(ctx, lapsedGrant.CodeHash)
	}))
	deepEqual(t, "live flow", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.SSOFlow, error) {
		return tx.TakeSSOFlow(ctx, liveFlow.StateHash)
	}), liveFlow)
	deepEqual(t, "live grant", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.SSOGrant, error) {
		return tx.TakeSSOGrant(ctx, liveGrant.CodeHash)
	}), liveGrant)
}

// checkRetentionTranscriptPrefix: each append, held messages included, is
// stamped with a time inside its call; a prefix drop keeps the rest in
// order; a drop past the end is refused and drops nothing.
func checkRetentionTranscriptPrefix(t *testing.T, repo port.Repo) {
	b := addBot(t, repo)
	msgs := sampleTranscript()
	timesOf := func(ctx context.Context, tx port.RepoTx) ([]time.Time, error) {
		return tx.TranscriptAppendTimes(ctx, b.ID)
	}

	before := time.Now()
	commit(t, repo, appendMessages(b.ID, msgs[:2]...))
	commit(t, repo, holdMessage(b.ID, msgs[2]))
	_ = read(t, repo, appendHeld(b.ID))
	commit(t, repo, appendMessages(b.ID, msgs[3:]...))
	after := time.Now()

	times := read(t, repo, timesOf)
	if len(times) != len(msgs) {
		t.Fatalf("%d append times for %d messages", len(times), len(msgs))
	}
	for i, at := range times {
		if at.Before(before) || at.After(after) || (i > 0 && at.Before(times[i-1])) {
			t.Errorf("append time %d = %v, want within [%v, %v] and after the one before", i, at, before, after)
		}
	}

	refused(t, repo, "DropTranscriptPrefix past the end", func(ctx context.Context, tx port.RepoTx) error {
		return tx.DropTranscriptPrefix(ctx, b.ID, len(msgs)+1)
	})
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DropTranscriptPrefix(ctx, b.ID, 2) })

	deepEqual(t, "transcript after the drop", read(t, repo, transcriptOf(b.ID)), msgs[2:])
	deepEqual(t, "append times after the drop", read(t, repo, timesOf), times[2:])
	failsWith(t, repo, port.ErrNotFound, onlyErr(func(ctx context.Context, tx port.RepoTx) ([]time.Time, error) {
		return tx.TranscriptAppendTimes(ctx, "bot-missing")
	}))
}

// checkRetentionStreamEvents: only the stream's events before the time and
// at or below upTo go; the rest keep their order.
func checkRetentionStreamEvents(t *testing.T, repo port.Repo) {
	events := newEvents(5)
	for i := range events {
		events[i].Time = created.Add(time.Duration(i) * time.Hour)
	}
	events[3].Stream = "account/acc-other"
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.AppendEvents(ctx, events...) })

	all := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Event, error) { return tx.Events(ctx, 0, 10) })
	upTo := all[1].Seq

	dropped := read(t, repo, func(ctx context.Context, tx port.RepoTx) (int, error) {
		return tx.DropStreamEvents(ctx, "account/acc-ada", created.Add(4*time.Hour), upTo)
	})
	equal(t, "events dropped", dropped, 2)

	kept := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Event, error) { return tx.Events(ctx, 0, 10) })
	ids := make([]port.EventID, len(kept))
	for i, e := range kept {
		ids[i] = e.ID
	}
	deepEqual(t, "events kept", ids, []port.EventID{"evt-2", "evt-3", "evt-4"})
}

// checkRetentionLastTaskStart: the latest start of any task of the owner's
// bots, and none for an owner without tasks.
func checkRetentionLastTaskStart(t *testing.T, repo port.Repo) {
	b := addBot(t, repo)
	last := func(ctx context.Context, tx port.RepoTx) (time.Time, error) { return tx.LastTaskStart(ctx, b.Owner) }
	failsWith(t, repo, port.ErrNotFound, onlyErr(last))

	second := newBot("bot-2", b.Owner, created)
	commit(t, repo, createBot(second))
	for i, rec := range []port.TaskRecord{newTask("task-1", b.ID, port.TaskDone), newTask("task-2", second.ID, port.TaskDone), newTask("task-3", b.ID, port.TaskDone)} {
		rec.CreatedAt = created.Add([]time.Duration{time.Hour, 3 * time.Hour, 2 * time.Hour}[i])
		commit(t, repo, createTask(rec))
	}

	if got := read(t, repo, last); !got.Equal(created.Add(3 * time.Hour)) {
		t.Errorf("LastTaskStart = %v, want %v", got, created.Add(3*time.Hour))
	}
}

// checkExportCursorOnlyMovesOn: the cursor starts at zero and never moves
// back.
func checkExportCursorOnlyMovesOn(t *testing.T, repo port.Repo) {
	cursor := func(ctx context.Context, tx port.RepoTx) (int64, error) { return tx.ExportCursor(ctx) }
	move := func(seq int64) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error { return tx.SetExportCursor(ctx, seq) }
	}

	equal(t, "first cursor", read(t, repo, cursor), int64(0))
	commit(t, repo, move(42))
	commit(t, repo, move(42))
	failsWith(t, repo, port.ErrConflict, move(41))
	equal(t, "cursor", read(t, repo, cursor), int64(42))
}
