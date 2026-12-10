package port

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// TeamID identifies a team; like every ID here it is opaque.
type TeamID string

// TeamRole is an account's role in its team.
type TeamRole string

// The team roles, from the most to the least trusted. Every team keeps at
// least one owner, which storage enforces.
const (
	TeamOwner   TeamRole = "owner"
	TeamManager TeamRole = "manager"
	TeamMember  TeamRole = "member"
)

// Validate accepts the three roles; letter case counts.
func (r TeamRole) Validate() error {
	switch r {
	case TeamOwner, TeamManager, TeamMember:
		return nil
	default:
		return &InvalidError{Field: "role", Reason: "must be owner, manager or member"}
	}
}

// Team is an organisation: a group of accounts on one server and the policy
// over its members' computers and data. An account belongs to at most one
// team, which storage enforces, so a team's policy never meets another
// team's on one computer.
type Team struct {
	ID        TeamID
	Name      string
	Policy    TeamPolicy
	CreatedAt time.Time
}

// Validate reports every invalid field of the name and policy an owner sets;
// Classify shows the first.
func (t Team) Validate() error {
	return errors.Join(checkName(t.Name), t.Policy.Validate())
}

// TeamSummary is what the instance admin sees of a team it is not in, in the
// list that keeps its way back to the team's sign-in provider: who the team
// is, and whether it has a provider, and nothing of its members, bots,
// skills, policy or audit log.
type TeamSummary struct {
	ID             TeamID
	Name           string
	HasSSOProvider bool
}

// Membership is an account's place in its team.
type Membership struct {
	Team    TeamID
	Account AccountID
	Role    TeamRole
	Since   time.Time
}

// TeamInput is what the instance admin names to create a team: its name
// and the account that becomes its first owner.
type TeamInput struct {
	Name  string
	Owner AccountID
}

// Validate reports every invalid field; Classify shows the first.
func (in TeamInput) Validate() error {
	return errors.Join(checkName(in.Name), required("owner", string(in.Owner)))
}

// TeamAction is what a member asks to do in a team: the rows of the
// decision table that TeamRole.Allows reads.
type TeamAction string

const (
	// ViewTeam: read the team, its members, its Team Bots and its skills.
	ViewTeam TeamAction = "view_team"
	// UseTeamBot: open a chat with a Team Bot and send it requests.
	UseTeamBot TeamAction = "use_team_bot"
	// ShareBot: share one of the member's own bots with the team, or stop.
	ShareBot TeamAction = "share_bot"
	// PublishSkill: publish one of the member's own skills to the team, or
	// take it back.
	PublishSkill TeamAction = "publish_skill"
	// LeaveTeam: leave the team.
	LeaveTeam TeamAction = "leave_team"
	// InviteMembers: invite people into the team.
	InviteMembers TeamAction = "invite_members"
	// ManageMembers: change the roles of members and remove them, as
	// CheckMemberChange and CheckMemberRemoval bound.
	ManageMembers TeamAction = "manage_members"
	// ViewAudit: read the team's audit log.
	ViewAudit TeamAction = "view_audit"
	// SetPolicy: change the team's name and policy.
	SetPolicy TeamAction = "set_policy"
)

// TeamActions lists every action, so a test can walk the whole table.
var TeamActions = []TeamAction{
	ViewTeam, UseTeamBot, ShareBot, PublishSkill, LeaveTeam, InviteMembers, ManageMembers,
	ViewAudit, SetPolicy,
}

// Allows is the decision table of team roles: every role views, uses Team
// Bots, shares its own bots and skills and leaves; managers and owners also
// invite, manage members and read the audit log; only owners set the policy.
func (r TeamRole) Allows(a TeamAction) bool {
	switch a {
	case ViewTeam, UseTeamBot, ShareBot, PublishSkill, LeaveTeam:
		return r == TeamOwner || r == TeamManager || r == TeamMember
	case InviteMembers, ManageMembers, ViewAudit:
		return r == TeamOwner || r == TeamManager
	case SetPolicy:
		return r == TeamOwner
	default:
		return false
	}
}

// ErrNoTeam refuses a team use case to an account in no team. It has the
// code of ErrNotFound: to such an account no team exists.
var ErrNoTeam error = &codeError{code: CodeNotFound, text: "the account is in no team"}

// AuthorizeTeam decides whether the account with membership m may do a in
// team. m is nil for an account in no team. Another team's data fails as an
// unknown one does, with ErrNotFound, so no member learns what another team
// holds; a role the table does not allow fails with ErrForbidden.
func AuthorizeTeam(m *Membership, team TeamID, a TeamAction) error {
	switch {
	case m == nil:
		return ErrNoTeam
	case m.Team != team:
		return fmt.Errorf("team %s: %w", team, ErrNotFound)
	case !m.Role.Allows(a):
		return fmt.Errorf("a team %s may not %s: %w", m.Role, a, ErrForbidden)
	default:
		return nil
	}
}

// CheckMemberChange decides whether actor may move a member of its team
// from role from to role to, which must be a role. An owner may make any
// change. A manager may add and keep members only: it may not touch an
// owner or another manager, nor make anyone a manager or owner. A member
// may change no one. The last owner's demotion is storage's to refuse.
func CheckMemberChange(actor, from, to TeamRole) error {
	if err := to.Validate(); err != nil {
		return err
	}

	if actor == TeamManager && to != TeamMember {
		return fmt.Errorf("a manager makes members only: %w", ErrForbidden)
	}

	return CheckMemberRemoval(actor, from)
}

// CheckMemberRemoval decides whether actor may remove a member of its team
// whose role is from: an owner anyone, a manager members only, a member no
// one. The last owner's removal is storage's to refuse.
func CheckMemberRemoval(actor, from TeamRole) error {
	switch {
	case actor == TeamOwner, actor == TeamManager && from == TeamMember:
		return nil
	case actor == TeamManager:
		return fmt.Errorf("a manager changes members only: %w", ErrForbidden)
	default:
		return fmt.Errorf("a team %s changes no one: %w", actor, ErrForbidden)
	}
}

// TeamStore keeps teams.
type TeamStore interface {
	// CreateTeam stores t with owner as its first owner, since Since
	// t.CreatedAt. It fails with ErrConflict when t.ID is taken or owner is
	// in a team already, and with a storage failure when t.Policy fails its
	// Validate.
	CreateTeam(ctx context.Context, t Team, owner AccountID) error

	Team(ctx context.Context, id TeamID) (Team, error)

	// Teams returns every team, oldest first: by CreatedAt, then by ID's
	// byte order.
	Teams(ctx context.Context) ([]Team, error)

	// UpdateTeam replaces the name and policy of the stored team t.ID with
	// t's; CreatedAt stays. A policy that fails its Validate is a storage
	// failure.
	UpdateTeam(ctx context.Context, t Team) error
}

// MemberStore keeps teams' memberships. Each names a stored team and a
// stored account, and a write naming a missing one fails with a storage
// failure.
type MemberStore interface {
	// Membership returns account's membership, and fails with ErrNotFound
	// when account is in no team.
	Membership(ctx context.Context, account AccountID) (Membership, error)

	// Members returns team's memberships, oldest first: by Since, then by
	// Account's byte order. A team with none, stored or not, has an empty
	// list.
	Members(ctx context.Context, team TeamID) ([]Membership, error)

	// AddMember stores m. It fails with ErrConflict when m.Account is in a
	// team already, and with a storage failure for a role that fails its
	// Validate.
	AddMember(ctx context.Context, m Membership) error

	// SetMemberRole makes role the role of account in team. It fails with
	// ErrNotFound when account is not in team, and with ErrConflict when the
	// change would leave team without an owner.
	SetMemberRole(ctx context.Context, team TeamID, account AccountID, role TeamRole) error

	// RemoveMember takes account out of team. It fails with ErrNotFound when
	// account is not in team, and with ErrConflict when account is team's
	// last owner, or still shares a bot or a skill with team: what a member
	// shared goes back to private before the member goes.
	RemoveMember(ctx context.Context, team TeamID, account AccountID) error
}

// SharingStore keeps what members share with their team: Team Bots, the
// chats members open with them, and published skills. The rules a shared
// bot, a chat and a published skill keep are BotStore's and SkillStore's.
type SharingStore interface {
	// SetBotTeam shares bot id with team, or makes it private when team is
	// empty. It fails with ErrConflict when the bot's owner is not in team,
	// and with a storage failure for a chat (Bot.TeamBot set).
	SetBotTeam(ctx context.Context, id BotID, team TeamID) error

	// TeamBots returns the bots shared with team, oldest first, as Bots
	// orders them. A team with none, stored or not, has an empty list.
	TeamBots(ctx context.Context, team TeamID) ([]Bot, error)

	// TeamBotChats returns every chat with teamBot, archived ones too,
	// oldest first. A Team Bot with none, stored or not, has an empty list.
	TeamBotChats(ctx context.Context, teamBot BotID) ([]Bot, error)

	// TeamSkills returns the skills published to team, by owner then by
	// name, each in byte order. A team with none, stored or not, has an
	// empty list.
	TeamSkills(ctx context.Context, team TeamID) ([]Skill, error)
}

// Teams is how accounts run teams. Every use case that names a team checks
// p's membership with AuthorizeTeam first, so a team that is not p's fails
// with ErrNotFound. Each change logs its team event to the stream
// team/<id>, which is the team's audit log.
type Teams interface {
	// CreateTeam creates a team with in.Owner as its owner. Only the
	// instance admin creates teams, since a team's managers invite people
	// onto the server: any other role fails with ErrForbidden. An owner in
	// a team already fails with ErrConflict.
	CreateTeam(ctx context.Context, p Principal, in TeamInput) (Team, error)

	// MyTeam returns p's team and p's membership in it, or ErrNoTeam.
	MyTeam(ctx context.Context, p Principal) (Team, Membership, error)

	// ListTeams returns every team, oldest first, as a TeamSummary, for the
	// instance admin alone, so that it finds the way back to the sign-in
	// provider of a team it is not in. Any other caller fails with
	// ErrForbidden, whatever its team role.
	ListTeams(ctx context.Context, p Principal) ([]TeamSummary, error)

	// SetTeamPolicy replaces the name and policy of p's team t.ID with t's;
	// only an owner may. Network and sudo changes reach each member's
	// computer at its next start: a computer runs under the policy it
	// started with.
	SetTeamPolicy(ctx context.Context, p Principal, t Team) (Team, error)

	// TeamAudit returns up to q.Limit events of the audit log of team q.Team
	// after seq q.After, for an owner or a manager.
	TeamAudit(ctx context.Context, p Principal, q AuditQuery) ([]Event, error)
}

// TeamMembers is how a team's members come, change role and go. Each use
// case checks p's membership as Teams does.
type TeamMembers interface {
	// ListMembers returns the members of p's team with their accounts,
	// oldest member first.
	ListMembers(ctx context.Context, p Principal, team TeamID) ([]Member, error)

	// SetMemberRole makes m.Role the role of member m.Account of team m.Team
	// as CheckMemberChange allows; m.Since is ignored. The last owner's
	// demotion fails with ErrConflict.
	SetMemberRole(ctx context.Context, p Principal, m Membership) (Member, error)

	// RemoveMember takes a member out of p's team as CheckMemberRemoval
	// allows. The member's shared bots and skills go back to private, and
	// its chats with the team's Team Bots are archived, in the same
	// transaction. Removing p is leaving, which LeaveTeam allows to every
	// role; the last owner fails with ErrConflict.
	RemoveMember(ctx context.Context, p Principal, team TeamID, account AccountID) error

	// JoinTeam makes p a member of the team an invite places into, by the
	// invite's code, and uses the invite up. It fails as AcceptInvite does
	// for the code and the email, with ErrNotFound for an invite onto the
	// server alone, and with ErrConflict when p is in a team already or the
	// invite's creator may no longer add a member of its role.
	JoinTeam(ctx context.Context, p Principal, code string) (Membership, error)
}

// TeamBots shares bots with a team and opens members' chats with them. A
// bot that is not p's to share fails as an unknown one does, with
// ErrNotFound, and so does a Team Bot of another team.
type TeamBots interface {
	// ShareBot shares p's own active bot with p's team, or makes it private
	// again when share is false, and logs bot.sharing_changed on the team's
	// stream. A chat cannot be shared: it fails with ErrConflict. Making a
	// Team Bot private archives every member's chat with it.
	ShareBot(ctx context.Context, p Principal, bot BotID, share bool) (Bot, error)

	// ListTeamBots returns the Team Bots of p's team, oldest first.
	ListTeamBots(ctx context.Context, p Principal) ([]Bot, error)

	// OpenTeamBotChat returns p's chat with a Team Bot of p's team, and
	// whether this call created it, on first use. A chat archived when the
	// Team Bot stopped being shared, or p left the team, comes back active
	// with the Team Bot's settings and its history. For the Team Bot's own
	// owner it returns the Team Bot itself. An archived bot is shared with
	// no team, so it fails with ErrNotFound as any bot outside p's team does.
	OpenTeamBotChat(ctx context.Context, p Principal, teamBot BotID) (Bot, bool, error)
}

// AuditQuery is one page of a team's audit log: up to Limit events after
// the Seq After.
type AuditQuery struct {
	Team  TeamID
	After int64
	Limit int
}

// Member is a membership with the account it names, as a team's member
// list shows it.
type Member struct {
	Membership Membership
	Email      string
	Name       string
}
