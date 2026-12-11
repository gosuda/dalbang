package port_test

import (
	"cmp"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestEvent_setPayloadStampsKind: stored events are decoded by kind and kind
// version, so each payload type must stamp its own kind at its version, 1
// but for the cards, decisions and usage at 2, carry
// its fields as JSON and leave the envelope alone.
func TestEvent_setPayloadStampsKind(t *testing.T) {
	var digest port.CallDigest
	copy(digest[:], "a digest of thirty-two bytes....")

	cases := []struct {
		payload port.EventPayload
		kind    string
	}{
		{port.SetupClaimed{AccountID: "acc-1"}, "setup.claimed"},
		{port.AccountCreated{AccountID: "acc-1", Email: "ada@example.com", Name: "Ada", Role: port.RoleAdmin}, "account.created"},
		{port.AccountEmailChanged{AccountID: "acc-1", Email: "ada@lovelace.example"}, "account.email_changed"},
		{port.AccountEmailConfirmed{AccountID: "acc-1", Email: "ada@lovelace.example"}, "account.email_confirmed"},
		{port.SessionStarted{SessionID: "ses-1", AccountID: "acc-1"}, "session.started"},
		{port.SessionRevoked{SessionID: "ses-1", Reason: port.RevokedByRefreshReuse}, "session.revoked"},
		{port.InviteCreated{InviteID: "inv-1", Role: port.RoleMember, ExpiresAt: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)}, "invite.created"},
		{port.InviteAccepted{InviteID: "inv-1", AccountID: "acc-2"}, "invite.accepted"},
		{port.ComputerStateChanged{From: port.StateReady, To: port.StateHibernated, Cause: port.CauseIdle}, "computer.state_changed"},
		{port.ComputerStateChanged{
			From: port.StateBooting, To: port.StateReady, Cause: port.CauseFinished, Detail: port.DetailColdBootFallback,
		}, "computer.state_changed"},
		{port.ComputerStateChanged{
			From: port.StateReady, To: port.StateFailed, Cause: port.CauseFailed,
			Failure: &port.ComputerFailure{Cause: port.FailedRunning, Fix: "raise the memory cap, then recover the computer"},
		}, "computer.state_changed"},
		{port.ScreenLeaseAcquired{Holder: "session/ses-1"}, "screen.lease_acquired"},
		{port.ScreenLeaseReleased{Holder: "session/ses-1", Reason: port.ReleasedByTakeover}, "screen.lease_released"},
		{port.ScreenHumanChanged{Holder: "session/ses-1"}, "screen.human_changed"},
		{port.MessagePosted{Task: "task-1", From: port.MessageUser, Text: "열어 줘: example.com"}, "message.posted"},
		{port.TaskStateChanged{Task: "task-1", From: port.TaskWorking, To: port.TaskDone, Stopped: true}, "task.state_changed"},
		{port.TaskStateChanged{Task: "task-1", From: port.TaskThinking, To: port.TaskBlocked, Problem: port.ProblemModel}, "task.state_changed"},
		{port.ToolCalled{Task: "task-1", Call: "call-1", Tool: "browser", Effect: port.EffectRead, Digest: digest}, "tool.called"},
		{port.ToolFinished{Task: "task-1", Call: "call-1", Status: port.CallSucceeded, ResultBytes: 48213}, "tool.finished"},
		{port.ApprovalCard{
			ID: "apr-1", Task: "task-1", Call: "call-2", Tool: "mail_send", Digest: digest,
			Action: "Send an email", Target: "ada@example.com", ExpiresAt: time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC),
		}, "approval.requested"},
		{port.ApprovalDecided{Approval: "apr-1", Digest: digest, Verdict: port.VerdictDeny, Source: port.DecidedOnExpiry}, "approval.decided"},
		{port.ApprovalDecided{Approval: "apr-2", Digest: digest, Verdict: port.VerdictAlwaysAllow, Source: port.DecidedByPerson, Rule: "rule-1"}, "approval.decided"},
		{port.ReviewDenied{
			Task: "task-1", Call: "call-3", Tool: "shell", Digest: digest, Action: "Run a command", Target: "rm -rf ~",
			Reason: "It deletes the home folder.",
		}, "review.denied"},
		{port.SecureFormRequest{
			ID: "form-1", Task: "task-1", Kind: port.VaultLogin, Name: "Shop", Origins: []port.Origin{"https://shop.example.com"},
			Reason: "The shop asks for a sign-in.",
		}, "secure_form.requested"},
		{port.SecureFormClosure{ID: "form-1", Task: "task-1", Outcome: port.FormSubmitted, Item: "item-1", At: time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)}, "secure_form.closed"},
		{port.UsageRecord{
			Bot: "bot-1", Account: "acc-1", Task: "task-1",
			Model:  port.ModelRef{Provider: port.ProviderAnthropic, ID: "claude-opus-5-5"},
			Tokens: port.TokenUsage{Input: 12045, CachedInput: 11000, Output: 812},
		}, "usage.recorded"},
		{port.UsageRecord{
			Bot: "bot-1", Account: "acc-1", Session: "voc-1",
			Model:  port.ModelRef{Provider: port.ProviderXAI, ID: "grok-voice-3.0"},
			Tokens: port.TokenUsage{Input: 3000, Output: 450},
		}, "usage.recorded"},
		{port.RoutineRunStarted{Routine: "rtn-1", Run: "run-1", Trigger: "trg-1", Task: "task-2"}, "routine.run_started"},
		{port.RoutineRunStarted{Routine: "rtn-1", Run: "run-2", Test: true, Task: "task-3"}, "routine.run_started"},
		{port.RoutineRunFinished{
			Routine: "rtn-1", Run: "run-1", Outcome: port.RunFailed,
			Failure: &port.RunFailure{Cause: port.RunFailedCredentials, Fix: "choose a mailbox login that lists the IMAP host"},
		}, "routine.run_finished"},
		{port.RoutineRunFinished{Routine: "rtn-1", Run: "run-3", Outcome: port.RunSkipped, Skip: port.SkippedForGap}, "routine.run_finished"},
		{port.RoutinePauseChanged{Routine: "rtn-1", Paused: port.PausedByBudget}, "routine.pause_changed"},
		{port.RoutinePauseChanged{Routine: "rtn-1"}, "routine.pause_changed"},
		{port.MemoryProposed{Entry: "mem-1", Kind: port.MemoryRule, ProposedBy: "acc-2"}, "memory.proposed"},
		{port.MemoryDecided{Entry: "mem-1", State: port.MemoryRejected}, "memory.decided"},
		{port.TeamCreated{Team: "team-1", Name: "Research", Owner: "acc-1"}, "team.created"},
		{port.TeamMemberAdded{Account: "acc-2", Role: port.TeamMember, Invite: "inv-1"}, "team.member_added"},
		{port.TeamMemberRoleChanged{Account: "acc-2", From: port.TeamMember, To: port.TeamManager}, "team.member_role_changed"},
		{port.TeamMemberRemoved{Account: "acc-2", Role: port.TeamManager}, "team.member_removed"},
		{port.TeamPolicyChanged{Name: "Research", Policy: port.DefaultTeamPolicy}, "team.policy_changed"},
		{port.TeamSSOChanged{Issuer: "https://idp.example.com", ClientID: "dalbang", EmailDomain: "example.com"}, "team.sso_changed"},
		{port.BotSharingChanged{Bot: "bot-1", Shared: true}, "bot.sharing_changed"},
		{port.RetentionSwept{Messages: 120, Events: 340, Computers: []port.AccountID{"acc-3"}}, "retention.swept"},
		{port.MCPElicitationRequested{
			ID: "eli-1", Task: "task-1", Server: "github", Mode: port.ElicitForm, Message: "Which repository?",
			Fields: json.RawMessage(`{"type":"object","properties":{"repo":{"type":"string"}}}`), ExpiresAt: time.Date(2026, 12, 9, 9, 35, 0, 0, time.UTC),
		}, "mcp.elicitation_requested"},
		{port.MCPElicitationClosed{ID: "eli-1", Task: "task-1", Outcome: port.ElicitationAccepted}, "mcp.elicitation_closed"},
		{port.VoiceTranscript{Session: "voc-1", From: port.MessageAssistant, Text: "내일 아침 아홉 시에", Cut: true}, "voice.transcript"},
		{port.ChannelStateChanged{Channel: "chn-1", Kind: port.ChannelSlack, State: port.ChannelFailed, Problem: port.ProblemChannelCredentials}, "channel.state_changed"},
		{port.ChannelTaskStarted{Channel: "chn-1", Kind: port.ChannelMailbox, Message: "cmsg-1", Task: "task-4", From: "Ada <ada@example.com>"}, "channel.task_started"},
	}

	for _, tc := range cases {
		e := port.Event{ID: "evt-1", Stream: "account/acc-1"}
		if err := e.SetPayload(tc.payload); err != nil {
			t.Fatalf("SetPayload(%#v): %v", tc.payload, err)
		}

		version := cmp.Or(map[string]int{"approval.requested": 2, "approval.decided": 2, "usage.recorded": 2}[tc.kind], 1)

		if string(e.Kind) != tc.kind || e.KindVersion != version || e.ID != "evt-1" || e.Stream != "account/acc-1" {
			t.Errorf("SetPayload(%#v) gave kind %q version %d id %q stream %q, want kind %q version %d and the envelope kept",
				tc.payload, e.Kind, e.KindVersion, e.ID, e.Stream, tc.kind, version)
		}

		decoded := reflect.New(reflect.TypeOf(tc.payload))
		if err := json.Unmarshal(e.Payload, decoded.Interface()); err != nil {
			t.Fatalf("decode %s payload %s: %v", tc.kind, e.Payload, err)
		}

		if got := decoded.Elem().Interface(); !reflect.DeepEqual(got, tc.payload) {
			t.Errorf("%s payload %s decodes to %#v, want %#v", tc.kind, e.Payload, got, tc.payload)
		}
	}
}

// TestEvent_setPayloadWritesTimesInUTC: the API's times are UTC, so a time
// made on a host in another zone goes into the payload at its instant in
// UTC, without the zone's offset.
func TestEvent_setPayloadWritesTimesInUTC(t *testing.T) {
	seoul := time.FixedZone("KST", 9*60*60)
	expires := time.Date(2026, 12, 9, 1, 1, 20, 195316726, seoul)

	var e port.Event
	if err := e.SetPayload(port.ApprovalCard{ID: "apr-1", ExpiresAt: expires}); err != nil {
		t.Fatalf("SetPayload: %v", err)
	}

	var got struct {
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(e.Payload, &got); err != nil {
		t.Fatalf("decode %s: %v", e.Payload, err)
	}

	if want := "2026-12-08T16:01:20.195316726Z"; got.ExpiresAt != want {
		t.Errorf("expires_at = %q, want %q", got.ExpiresAt, want)
	}
}
