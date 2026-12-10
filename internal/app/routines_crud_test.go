package app_test

import (
	"errors"
	"fmt"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/port"
)

// TestUpdateRoutine_keepsWebhookKeys: a webhook named by ID keeps its key,
// and only a new webhook's key comes back, once.
func TestUpdateRoutine_keepsWebhookKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		in := webhookOnly("Hook")
		r, keys := b.createRoutine(in)

		in.Triggers = []port.TriggerInput{{ID: keys[0].Trigger, Spec: port.WebhookTrigger{}}, {Spec: port.WebhookTrigger{}}}

		_, added, err := b.app.UpdateRoutine(t.Context(), b.p, r.ID, in)
		if err != nil {
			t.Fatalf("UpdateRoutine: %v", err)
		}

		if len(added) != 1 || added[0].Trigger == keys[0].Trigger {
			t.Fatalf("the update returned keys %+v, want only the new webhook's", added)
		}

		for _, k := range []port.WebhookKey{keys[0], added[0]} {
			if _, err := b.app.FireWebhook(t.Context(), k.Trigger, k.Key, nil); err != nil {
				t.Errorf("FireWebhook %s: %v", k.Trigger, err)
			}

			synctest.Wait()
		}
	})
}

// TestCreateRoutine_invalidInputs: each input the routines refuse fails
// as invalid on the field the contract names.
func TestCreateRoutine_invalidInputs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Mail: newFakeMail()})

		item, err := b.app.CreateVaultItem(t.Context(), b.p, login("Shop", "correct horse battery"))
		if err != nil {
			t.Fatalf("CreateVaultItem: %v", err)
		}

		cases := []struct {
			name  string
			in    port.RoutineInput
			field string
		}{
			{"nine triggers", webhooks(9), "triggers"},
			{"an unreadable cron rule", scheduled(port.ScheduleCron, "61 * * * *"), "trigger.rule"},
			{"an RRULE whose times have passed", scheduled(port.ScheduleRRule, "FREQ=DAILY;UNTIL=19990101T000000Z"), "trigger.rule"},
			{"an RRULE every second", scheduled(port.ScheduleRRule, "FREQ=SECONDLY"), "trigger.rule"},
			{"a mailbox item for another site", mailRoutine(item.ID, "", ""), "trigger.mailbox_item"},
		}

		for _, tc := range cases {
			if _, _, err := b.app.CreateRoutine(t.Context(), b.p, b.bot.ID, tc.in); !isInvalid(err, tc.field) {
				t.Errorf("%s: CreateRoutine = %v, want invalid %s", tc.name, err, tc.field)
			}
		}
	})
}

func webhooks(n int) port.RoutineInput {
	in := webhookOnly("Hooks")
	for range n - 1 {
		in.Triggers = append(in.Triggers, port.TriggerInput{Spec: port.WebhookTrigger{}})
	}

	return in
}

func scheduled(syntax port.ScheduleSyntax, rule string) port.RoutineInput {
	return port.RoutineInput{Name: "Timed", Instructions: "Act.", Triggers: []port.TriggerInput{
		{Spec: port.ScheduleTrigger{Syntax: syntax, Rule: rule, TimeZone: "UTC"}},
	}}
}

// TestUpdateRoutine_refusals: an update naming a trigger the routine lacks,
// or changing a trigger's kind, is invalid; another account's routine is
// not found to it; and an archived bot's routine does not change.
func TestUpdateRoutine_refusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		r, keys := b.createRoutine(webhookOnly("Hook"))

		unknown := webhookOnly("Hook")
		unknown.Triggers[0].ID = "not-a-trigger-of-it"

		if _, _, err := b.app.UpdateRoutine(t.Context(), b.p, r.ID, unknown); !isInvalid(err, "trigger.id") {
			t.Errorf("an update naming a trigger the routine lacks: %v, want invalid trigger.id", err)
		}

		kind := scheduled(port.ScheduleCron, "0 9 * * *")
		kind.Triggers[0].ID = keys[0].Trigger

		if _, _, err := b.app.UpdateRoutine(t.Context(), b.p, r.ID, kind); !isInvalid(err, "trigger.kind") {
			t.Errorf("an update changing a trigger's kind: %v, want invalid trigger.kind", err)
		}

		eve := b.person("eve")
		if _, _, err := b.app.UpdateRoutine(t.Context(), eve, r.ID, webhookOnly("Mine")); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("another account's update: %v, want ErrNotFound", err)
		}

		if _, err := b.app.RoutineHistory(t.Context(), eve, r.ID, 10); !errors.Is(err, port.ErrNotFound) {
			t.Errorf("another account's history: %v, want ErrNotFound", err)
		}

		if _, err := b.app.ArchiveBot(t.Context(), b.p, b.bot.ID); err != nil {
			t.Fatalf("ArchiveBot: %v", err)
		}

		if err := b.app.DeleteRoutine(t.Context(), b.p, r.ID); !errors.Is(err, port.ErrConflict) {
			t.Errorf("deleting an archived bot's routine: %v, want ErrConflict", err)
		}
	})
}

func isInvalid(err error, field string) bool {
	invalid, ok := errors.AsType[*port.InvalidError](err)

	return ok && invalid.Field == field
}

// TestCreateRoutine_fiftyPerBot: a bot keeps at most 50 routines; another
// bot of the same owner has room of its own.
func TestCreateRoutine_fiftyPerBot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		for i := range 50 {
			b.createRoutine(webhookOnly(fmt.Sprint("Hook ", i)))
		}

		_, _, err := b.app.CreateRoutine(t.Context(), b.p, b.bot.ID, webhookOnly("Hook 50"))
		if limit, ok := errors.AsType[*port.RoutineLimitError](err); !ok || limit.Limit != port.LimitRoutinesPerBot || !errors.Is(err, port.ErrConflict) {
			t.Errorf("the 51st routine: %v, want the per-bot limit as a conflict", err)
		}

		other, err := b.app.CreateBot(t.Context(), b.p, port.BotSettings{Name: "Other", Model: testModel})
		if err != nil {
			t.Fatalf("CreateBot: %v", err)
		}

		b.createRoutineOf(other.ID, webhookOnly("Hook 50"))
	})
}

// TestCreateRoutine_emailNeedsVaultAndMail: a server without its vault
// identity, or without mail, refuses an email trigger as unavailable.
func TestCreateRoutine_emailNeedsVaultAndMail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{})
		in := port.RoutineInput{Name: "Mail", Instructions: "Act.", Triggers: []port.TriggerInput{
			{Spec: port.EmailTrigger{Mailbox: "item", Host: "imap.example.com", Port: 993, Folder: "INBOX"}},
		}}

		if _, _, err := b.app.CreateRoutine(t.Context(), b.p, b.bot.ID, in); !errors.Is(err, port.ErrUnavailable) {
			t.Errorf("an email trigger on a server that reads no mail: %v, want ErrUnavailable", err)
		}
	})
}
