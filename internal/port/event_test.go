package port_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestEvent_setPayloadStampsKind: stored events are decoded by kind and kind
// version, so each payload type must stamp its own kind at version 1, carry
// its fields as JSON and leave the envelope alone.
func TestEvent_setPayloadStampsKind(t *testing.T) {
	cases := []struct {
		payload port.EventPayload
		kind    string
	}{
		{port.SetupClaimed{AccountID: "acc-1"}, "setup.claimed"},
		{port.AccountCreated{AccountID: "acc-1", Email: "ada@example.com", Name: "Ada", Role: port.RoleAdmin}, "account.created"},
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
	}

	for _, tc := range cases {
		e := port.Event{ID: "evt-1", Stream: "account/acc-1"}
		if err := e.SetPayload(tc.payload); err != nil {
			t.Fatalf("SetPayload(%#v): %v", tc.payload, err)
		}

		if string(e.Kind) != tc.kind || e.KindVersion != 1 || e.ID != "evt-1" || e.Stream != "account/acc-1" {
			t.Errorf("SetPayload(%#v) gave kind %q version %d id %q stream %q, want kind %q version 1 and the envelope kept",
				tc.payload, e.Kind, e.KindVersion, e.ID, e.Stream, tc.kind)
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
