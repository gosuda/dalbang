package port_test

import (
	"errors"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestAdmitRun_limits: a routine starts at most one run every five
// minutes, and an account's routines at most 300 runs an hour; the
// boundaries are admitted exactly at five minutes and below 300.
func TestAdmitRun_limits(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		ledger port.RunLedger
		want   port.RoutineLimit
	}{
		{"first run", port.RunLedger{}, ""},
		{"one nanosecond short of the gap", port.RunLedger{LastStart: now.Add(-5*time.Minute + time.Nanosecond)}, port.LimitRunGap},
		{"exactly the gap", port.RunLedger{LastStart: now.Add(-5 * time.Minute)}, ""},
		{"a start in the future", port.RunLedger{LastStart: now.Add(time.Minute)}, port.LimitRunGap},
		{"299 runs this hour", port.RunLedger{RunsInHour: 299}, ""},
		{"300 runs this hour", port.RunLedger{RunsInHour: 300}, port.LimitRunsPerHour},
		{"both", port.RunLedger{LastStart: now, RunsInHour: 300}, port.LimitRunGap},
	}

	for _, tc := range cases {
		err := port.AdmitRun(tc.ledger, now)
		limit, ok := errors.AsType[*port.RoutineLimitError](err)

		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v, want it admitted", tc.name, err)
		case tc.want != "" && (!ok || limit.Limit != tc.want):
			t.Errorf("%s: %v, want the %s limit", tc.name, err, tc.want)
		case ok && port.RunSkip(tc.want) != limit.Skip():
			t.Errorf("%s: skip %q, want %q", tc.name, limit.Skip(), tc.want)
		}
	}
}

// TestCheckRoutineCount_fiftyPerBot: the 50th routine is the last a bot
// keeps.
func TestCheckRoutineCount_fiftyPerBot(t *testing.T) {
	if err := port.CheckRoutineCount(49); err != nil {
		t.Errorf("CheckRoutineCount(49) = %v, want the 50th allowed", err)
	}

	if limit, ok := errors.AsType[*port.RoutineLimitError](port.CheckRoutineCount(50)); !ok || limit.Limit != port.LimitRoutinesPerBot {
		t.Errorf("CheckRoutineCount(50) = %v, want the routines-per-bot limit", limit)
	}
}

var (
	cron    = port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: "*/15 9-18 * * MON-FRI", TimeZone: "Asia/Seoul"}
	rrule   = port.ScheduleTrigger{Syntax: port.ScheduleRRule, Rule: "FREQ=WEEKLY;BYDAY=MO,WE;BYHOUR=9;BYMINUTE=0", TimeZone: "UTC"}
	watch   = port.PageWatchTrigger{URL: "https://status.example.com/", Every: 15 * time.Minute, Change: port.ChangeText}
	mailbox = port.EmailTrigger{Mailbox: "item-1", Host: "imap.example.com", Port: 993, Folder: "INBOX", From: "@example.com"}
)

// TestTriggerSpec_Validate: each kind accepts what its trigger can run on
// and names the field of what it cannot.
func TestTriggerSpec_Validate(t *testing.T) {
	mail := func(change func(*port.EmailTrigger)) port.EmailTrigger {
		m := mailbox
		change(&m)

		return m
	}

	cases := []struct {
		spec  port.TriggerSpec
		field string
	}{
		{cron, ""},
		{rrule, ""},
		{port.WebhookTrigger{}, ""},
		{watch, ""},
		{mailbox, ""},
		{port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: "0 9 * *", TimeZone: "UTC"}, "trigger.rule"},
		{port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: "0 9 * * 1; rm -rf ~", TimeZone: "UTC"}, "trigger.rule"},
		{port.ScheduleTrigger{Syntax: port.ScheduleRRule, Rule: "RRULE:FREQ=DAILY", TimeZone: "UTC"}, "trigger.rule"},
		{port.ScheduleTrigger{Syntax: port.ScheduleRRule, Rule: "BYHOUR=9", TimeZone: "UTC"}, "trigger.rule"},
		{port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: cron.Rule, TimeZone: "Local"}, "trigger.time_zone"},
		{port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: cron.Rule, TimeZone: "Mars/Olympus"}, "trigger.time_zone"},
		{port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: cron.Rule}, "trigger.time_zone"},
		{port.ScheduleTrigger{Syntax: "every", Rule: cron.Rule, TimeZone: "UTC"}, "trigger.syntax"},
		{port.PageWatchTrigger{URL: watch.URL, Every: 15*time.Minute - time.Second, Change: port.ChangeText}, "trigger.every"},
		{port.PageWatchTrigger{URL: "http://status.example.com/", Every: time.Hour, Change: port.ChangeText}, "trigger.url"},
		{port.PageWatchTrigger{URL: "https://user:pw@status.example.com/", Every: time.Hour, Change: port.ChangeText}, "trigger.url"},
		{port.PageWatchTrigger{URL: watch.URL, Every: time.Hour, Change: port.ChangeAppears}, "trigger.text"},
		{port.PageWatchTrigger{URL: watch.URL, Every: time.Hour, Change: port.ChangeText, Text: "outage"}, "trigger.text"},
		{port.PageWatchTrigger{URL: watch.URL, Every: time.Hour, Change: "any"}, "trigger.change"},
		{mail(func(m *port.EmailTrigger) { m.Mailbox = "" }), "trigger.mailbox_item"},
		{mail(func(m *port.EmailTrigger) { m.Host = "IMAP.example.com" }), "trigger.host"},
		{mail(func(m *port.EmailTrigger) { m.Port = 0 }), "trigger.port"},
		{mail(func(m *port.EmailTrigger) { m.Folder = "" }), "trigger.folder"},
		{mail(func(m *port.EmailTrigger) { m.From = "Boss <b@example.com>" }), "trigger.from"},
	}

	for _, tc := range cases {
		t.Run(string(tc.spec.Kind()), func(t *testing.T) {
			checkField(t, tc.spec.Validate(), tc.field)
		})
	}
}

// TestRoutineInput_Validate: a routine has 1 to 8 triggers, names each
// existing trigger once, and a name and instructions.
func TestRoutineInput_Validate(t *testing.T) {
	triggers := func(n int) []port.TriggerInput {
		out := make([]port.TriggerInput, n)
		for i := range out {
			out[i] = port.TriggerInput{Spec: cron}
		}

		return out
	}

	cases := []struct {
		in    port.RoutineInput
		field string
	}{
		{port.RoutineInput{Name: "Brief", Instructions: "Summarize.", Triggers: triggers(8)}, ""},
		{port.RoutineInput{Name: "Brief", Instructions: "Summarize.", Triggers: triggers(9)}, "triggers"},
		{port.RoutineInput{Name: "Brief", Instructions: "Summarize."}, "triggers"},
		{port.RoutineInput{Name: "Brief", Instructions: "Summarize.", Triggers: []port.TriggerInput{{}}}, "trigger.kind"},
		{port.RoutineInput{Name: "Brief", Instructions: "Summarize.", Triggers: []port.TriggerInput{
			{ID: "trg-1", Spec: cron}, {ID: "trg-1", Spec: rrule},
		}}, "trigger.id"},
		{port.RoutineInput{Name: "Brief", Instructions: "Summarize.", Triggers: []port.TriggerInput{{Spec: watch}, {Spec: watch}}}, ""},
		{port.RoutineInput{Name: " ", Instructions: "Summarize.", Triggers: triggers(1)}, "name"},
		{port.RoutineInput{Name: "Brief", Triggers: triggers(1)}, "instructions"},
	}

	for _, tc := range cases {
		checkField(t, tc.in.Validate(), tc.field)
	}
}

// TestRoutine_Check: storage keeps a routine whose triggers have distinct
// IDs and distinct, set webhook key hashes.
func TestRoutine_Check(t *testing.T) {
	key := port.WebhookTrigger{KeyHash: port.TokenHash{1}}
	routine := func(triggers ...port.Trigger) port.Routine { return port.Routine{ID: "rtn-1", Triggers: triggers} }

	cases := []struct {
		name string
		r    port.Routine
		ok   bool
	}{
		{"one of each", routine(port.Trigger{ID: "a", Spec: cron}, port.Trigger{ID: "b", Spec: key}), true},
		{"none", routine(), false},
		{"no ID", routine(port.Trigger{Spec: cron}), false},
		{"a repeated ID", routine(port.Trigger{ID: "a", Spec: cron}, port.Trigger{ID: "a", Spec: rrule}), false},
		{"a zero key", routine(port.Trigger{ID: "a", Spec: port.WebhookTrigger{}}), false},
		{"a repeated key", routine(port.Trigger{ID: "a", Spec: key}, port.Trigger{ID: "b", Spec: key}), false},
		{"an invalid spec", routine(port.Trigger{ID: "a", Spec: port.PageWatchTrigger{}}), false},
		{"an unknown pause", port.Routine{Triggers: []port.Trigger{{ID: "a", Spec: cron}}, Paused: "nap"}, false},
	}

	for _, tc := range cases {
		if err := tc.r.Check(); (err == nil) != tc.ok {
			t.Errorf("%s: Check() = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

// TestRoutineRun_Check: a run's outcome decides which of task, end,
// failure and skip it carries.
func TestRoutineRun_Check(t *testing.T) {
	start := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	fix := "sign in to the mailbox again"

	cases := []struct {
		name string
		run  port.RoutineRun
		ok   bool
	}{
		{"running", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, Outcome: port.RunRunning}, true},
		{"test", port.RoutineRun{Test: true, Task: "k", StartedAt: start, Outcome: port.RunRunning}, true},
		{"succeeded", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: port.RunSucceeded}, true},
		{"stopped", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: port.RunStopped}, true},
		{"failed task", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: port.RunFailed, Failure: &port.RunFailure{Cause: port.RunFailedStepLimit, Fix: fix}}, true},
		{"failed source", port.RoutineRun{Trigger: "t", StartedAt: start, EndedAt: start, Outcome: port.RunFailed, Failure: &port.RunFailure{Cause: port.RunFailedCredentials, Fix: fix}}, true},
		{"skipped", port.RoutineRun{Trigger: "t", StartedAt: start, EndedAt: start, Outcome: port.RunSkipped, Skip: port.SkippedWhilePaused}, true},
		{"test naming a trigger", port.RoutineRun{Test: true, Trigger: "t", Task: "k", StartedAt: start, Outcome: port.RunRunning}, false},
		{"neither test nor trigger", port.RoutineRun{Task: "k", StartedAt: start, Outcome: port.RunRunning}, false},
		{"running without a task", port.RoutineRun{Trigger: "t", StartedAt: start, Outcome: port.RunRunning}, false},
		{"running with an end", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: port.RunRunning}, false},
		{"ended without an end", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, Outcome: port.RunSucceeded}, false},
		{"ended before it started", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: end, EndedAt: start, Outcome: port.RunSucceeded}, false},
		{"failed without a failure", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: port.RunFailed}, false},
		{"failed without a fix", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: port.RunFailed, Failure: &port.RunFailure{Cause: port.RunFailedModel}}, false},
		{"failed for no known cause", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: port.RunFailed, Failure: &port.RunFailure{Cause: "gremlins", Fix: fix}}, false},
		{"task failure without a task", port.RoutineRun{Trigger: "t", StartedAt: start, EndedAt: end, Outcome: port.RunFailed, Failure: &port.RunFailure{Cause: port.RunFailedModel, Fix: fix}}, false},
		{"source failure with a task", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: port.RunFailed, Failure: &port.RunFailure{Cause: port.RunFailedSource, Fix: fix}}, false},
		{"succeeded with a failure", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: port.RunSucceeded, Failure: &port.RunFailure{Cause: port.RunFailedModel, Fix: fix}}, false},
		{"skipped with a task", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: start, Outcome: port.RunSkipped, Skip: port.SkippedForGap}, false},
		{"skipped for no reason", port.RoutineRun{Trigger: "t", StartedAt: start, EndedAt: start, Outcome: port.RunSkipped}, false},
		{"skipped for an unknown reason", port.RoutineRun{Trigger: "t", StartedAt: start, EndedAt: start, Outcome: port.RunSkipped, Skip: "mood"}, false},
		{"a skip on a success", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: port.RunSucceeded, Skip: port.SkippedForGap}, false},
		{"an unknown outcome", port.RoutineRun{Trigger: "t", Task: "k", StartedAt: start, EndedAt: end, Outcome: "maybe"}, false},
	}

	for _, tc := range cases {
		if err := tc.run.Check(); (err == nil) != tc.ok {
			t.Errorf("%s: Check() = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}
