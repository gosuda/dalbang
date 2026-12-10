package port_test

import (
	"errors"
	"slices"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestTeamRole_allowsByTheDecisionTable: the oracle is the table as the
// product states it, written out cell by cell, so a change to any one
// role's rights fails here.
func TestTeamRole_allowsByTheDecisionTable(t *testing.T) {
	// Columns: owner, manager, member.
	table := map[port.TeamAction][3]bool{
		port.ViewTeam:      {true, true, true},
		port.UseTeamBot:    {true, true, true},
		port.ShareBot:      {true, true, true},
		port.PublishSkill:  {true, true, true},
		port.LeaveTeam:     {true, true, true},
		port.InviteMembers: {true, true, false},
		port.ManageMembers: {true, true, false},
		port.ViewAudit:     {true, true, false},
		port.SetPolicy:     {true, false, false},
	}

	if len(table) != len(port.TeamActions) {
		t.Fatalf("the oracle has %d actions, port.TeamActions %d", len(table), len(port.TeamActions))
	}

	roles := [3]port.TeamRole{port.TeamOwner, port.TeamManager, port.TeamMember}
	for _, a := range port.TeamActions {
		want, ok := table[a]
		if !ok {
			t.Fatalf("the oracle lacks %s", a)
		}

		for i, r := range roles {
			if got := r.Allows(a); got != want[i] {
				t.Errorf("%s allows %s = %v, want %v", r, a, got, want[i])
			}
		}

		if port.TeamRole("Owner").Allows(a) || port.TeamRole("").Allows(a) {
			t.Errorf("an unknown role allows %s", a)
		}
	}
}

// TestAuthorizeTeam_neverReachesAnotherTeam: for every role and action,
// another team's data is not found, whatever the role allows, and an
// account in no team is told so with the code of not found.
func TestAuthorizeTeam_neverReachesAnotherTeam(t *testing.T) {
	for _, role := range []port.TeamRole{port.TeamOwner, port.TeamManager, port.TeamMember} {
		m := &port.Membership{Team: "team-a", Account: "acc-1", Role: role}

		for _, a := range port.TeamActions {
			if err := port.AuthorizeTeam(m, "team-b", a); !errors.Is(err, port.ErrNotFound) {
				t.Errorf("a %s of team-a doing %s in team-b: %v, want not found", role, a, err)
			}

			err := port.AuthorizeTeam(m, "team-a", a)
			if role.Allows(a) != (err == nil) || (err != nil && !errors.Is(err, port.ErrForbidden)) {
				t.Errorf("a %s doing %s in its own team: %v", role, a, err)
			}

			if code, _ := port.Classify(port.AuthorizeTeam(nil, "team-a", a)); code != port.CodeNotFound {
				t.Errorf("an account in no team doing %s: code %s, want not_found", a, code)
			}
		}
	}
}

// memberChange is one move CheckMemberChange decides.
type memberChange struct {
	actor, from, to port.TeamRole
}

// allowed is the oracle: an owner makes every change; a manager only keeps,
// demotes to member or removes a member.
func (c memberChange) allowed() bool {
	managerMayTouch := c.from == port.TeamMember && (c.to == port.TeamMember || c.to == "")

	return c.actor == port.TeamOwner || (c.actor == port.TeamManager && managerMayTouch)
}

// allMemberChanges lists every actor, current role and new role, a removal
// ("") included.
func allMemberChanges() []memberChange {
	roles := []port.TeamRole{port.TeamOwner, port.TeamManager, port.TeamMember}

	var changes []memberChange
	for _, actor := range roles {
		for _, from := range roles {
			for _, to := range append(slices.Clone(roles), "") {
				changes = append(changes, memberChange{actor, from, to})
			}
		}
	}

	return changes
}

// TestCheckMemberChange_managersChangeMembersOnly: an owner makes every
// change; a manager only keeps, demotes to member or removes a member; a
// member changes no one.
func TestCheckMemberChange_managersChangeMembersOnly(t *testing.T) {
	for _, c := range allMemberChanges() {
		want := c.allowed()

		err := port.CheckMemberChange(c.actor, c.from, c.to)
		if c.to == "" {
			err = port.CheckMemberRemoval(c.actor, c.from)
		}

		if (err == nil) != want || (err != nil && !errors.Is(err, port.ErrForbidden)) {
			t.Errorf("a %s moving a %s to %q: %v, want allowed %v", c.actor, c.from, c.to, err, want)
		}
	}

	var invalid *port.InvalidError
	for _, to := range []port.TeamRole{"admin", ""} {
		if err := port.CheckMemberChange(port.TeamOwner, port.TeamMember, to); !errors.As(err, &invalid) {
			t.Errorf("a move to role %q: %v, want invalid", to, err)
		}
	}
}

// TestExported_auditAlwaysActionsOnlyWhenRecorded: message text never
// leaves; audit kinds always do; action kinds only for a recording team.
func TestExported_auditAlwaysActionsOnlyWhenRecorded(t *testing.T) {
	for _, tc := range []struct {
		kind             port.EventKind
		off, onRecording bool
	}{
		{port.KindTeamPolicyChanged, true, true},
		{port.KindSessionStarted, true, true},
		{port.KindAccountEmailChanged, true, true},
		{port.KindAccountEmailConfirmed, true, true},
		{port.KindToolCalled, false, true},
		{port.KindApprovalDecided, false, true},
		{port.KindMessagePosted, false, false},
		{port.KindApprovalRequested, false, false},
		{port.KindMemoryProposed, false, false},
	} {
		if got := port.Exported(tc.kind, false); got != tc.off {
			t.Errorf("Exported(%s, recording off) = %v, want %v", tc.kind, got, tc.off)
		}

		if got := port.Exported(tc.kind, true); got != tc.onRecording {
			t.Errorf("Exported(%s, recording on) = %v, want %v", tc.kind, got, tc.onRecording)
		}
	}
}
