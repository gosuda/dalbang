package port

import (
	"context"
	"slices"
	"time"
)

// The team event kinds, each at version 1. They go to the stream TeamStream
// names, which is the team's audit log.
const (
	KindTeamCreated           EventKind = "team.created"
	KindTeamMemberAdded       EventKind = "team.member_added"
	KindTeamMemberRoleChanged EventKind = "team.member_role_changed"
	KindTeamMemberRemoved     EventKind = "team.member_removed"
	KindTeamPolicyChanged     EventKind = "team.policy_changed"
	KindTeamSSOChanged        EventKind = "team.sso_changed"
	KindBotSharingChanged     EventKind = "bot.sharing_changed"
	KindRetentionSwept        EventKind = "retention.swept"
)

// TeamStream is the stream of team's events: its audit log.
func TeamStream(team TeamID) string { return "team/" + string(team) }

// TeamCreated is the payload of team.created; the actor is the admin who
// created it.
type TeamCreated struct {
	Team  TeamID    `json:"team_id"`
	Name  string    `json:"name"`
	Owner AccountID `json:"owner"`
}

// TeamMemberAdded is the payload of team.member_added. Invite is the invite
// the member joined or signed up with, and empty for an account SSO
// created.
type TeamMemberAdded struct {
	Account AccountID `json:"account_id"`
	Role    TeamRole  `json:"role"`
	Invite  InviteID  `json:"invite_id,omitempty"`
}

// TeamMemberRoleChanged is the payload of team.member_role_changed.
type TeamMemberRoleChanged struct {
	Account AccountID `json:"account_id"`
	From    TeamRole  `json:"from"`
	To      TeamRole  `json:"to"`
}

// TeamMemberRemoved is the payload of team.member_removed; the actor is the
// member itself when it left.
type TeamMemberRemoved struct {
	Account AccountID `json:"account_id"`
	Role    TeamRole  `json:"role"`
}

// TeamPolicyChanged is the payload of team.policy_changed: the whole new
// name and policy, so the log alone tells what held when.
type TeamPolicyChanged struct {
	Name   string     `json:"name"`
	Policy TeamPolicy `json:"policy"`
}

// TeamSSOChanged is the payload of team.sso_changed: the provider the
// team's members sign in with, or none when Issuer is empty. It never
// carries the client secret.
type TeamSSOChanged struct {
	Issuer      string `json:"issuer,omitempty"`
	ClientID    string `json:"client_id,omitempty"`
	EmailDomain string `json:"email_domain,omitempty"`
}

// BotSharingChanged is the payload of bot.sharing_changed, logged on the
// team's stream: Bot is shared with the team, or private again when Shared
// is false.
type BotSharingChanged struct {
	Bot    BotID `json:"bot_id"`
	Shared bool  `json:"shared"`
}

// RetentionSwept is the payload of retention.swept: what one sweep of the
// team's retention policy removed, logged once for each sweep that removed
// anything. The computers' pass logs one for each computer it destroys,
// in the transaction that records the destroy.
type RetentionSwept struct {
	Messages  int         `json:"messages"`
	Events    int         `json:"events"`
	Computers []AccountID `json:"computers,omitempty"`
}

func (TeamCreated) kindVersion() (EventKind, int)           { return KindTeamCreated, 1 }
func (TeamMemberAdded) kindVersion() (EventKind, int)       { return KindTeamMemberAdded, 1 }
func (TeamMemberRoleChanged) kindVersion() (EventKind, int) { return KindTeamMemberRoleChanged, 1 }
func (TeamMemberRemoved) kindVersion() (EventKind, int)     { return KindTeamMemberRemoved, 1 }
func (TeamPolicyChanged) kindVersion() (EventKind, int)     { return KindTeamPolicyChanged, 1 }
func (TeamSSOChanged) kindVersion() (EventKind, int)        { return KindTeamSSOChanged, 1 }
func (BotSharingChanged) kindVersion() (EventKind, int)     { return KindBotSharingChanged, 1 }
func (RetentionSwept) kindVersion() (EventKind, int)        { return KindRetentionSwept, 1 }

// AuditKinds are the administrative, security and sign-in events the audit
// export sends, whatever team they concern.
var AuditKinds = []EventKind{
	KindSetupClaimed, KindAccountCreated, KindAccountEmailChanged, KindAccountEmailConfirmed, KindSessionStarted, KindSessionRevoked,
	KindInviteCreated, KindInviteAccepted, KindTeamCreated, KindTeamMemberAdded, KindTeamMemberRoleChanged, KindTeamMemberRemoved,
	KindTeamPolicyChanged, KindTeamSSOChanged, KindBotSharingChanged, KindRetentionSwept,
}

// ActionKinds are the events Action Recording exports for the bots of a team
// whose policy turns it on: every tool call, how it ended and the decision
// that allowed or refused it. Their payloads carry no arguments, results or
// message text.
var ActionKinds = []EventKind{KindToolCalled, KindToolFinished, KindApprovalDecided, KindReviewDenied}

// Exported reports whether the telemetry export sends e: an audit event
// always, and an action event when recording is on for the team of its
// bot's owner.
func Exported(kind EventKind, recording bool) bool {
	return slices.Contains(AuditKinds, kind) || (recording && slices.Contains(ActionKinds, kind))
}

// TelemetryRecord is one event as the export sends it: metadata, never a
// payload the record does not name.
type TelemetryRecord struct {
	Seq    int64
	Time   time.Time
	Kind   EventKind
	Stream string
	Actor  string
	// Team is the team the event concerns, empty for none.
	Team TeamID
	// Attributes are the payload fields of Kind that hold IDs, names of
	// states and kinds, roles, counts and times: never free text, which a
	// page or a person may have written, such as review.denied's Action,
	// Target and Reason.
	Attributes map[string]string
}

// TelemetryExporter sends records to the operator's collector, implemented
// by internal/out/otel over OTLP. A call that fails sent none of them for
// certain, so the caller sends them again.
type TelemetryExporter interface {
	ExportTelemetry(ctx context.Context, records []TelemetryRecord) error
}

// ExportCursorStore keeps how far the telemetry export has read the event
// log, so a restart sends no event twice and skips none, and retention drops
// no exported kind before the export has sent it.
type ExportCursorStore interface {
	// ExportCursor returns the Seq of the last event the export has handled,
	// zero before the first.
	ExportCursor(ctx context.Context) (int64, error)

	// SetExportCursor moves the cursor to seq. A seq below the stored one
	// fails with ErrConflict, so two exporters cannot move it back.
	SetExportCursor(ctx context.Context, seq int64) error
}
