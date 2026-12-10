package app_test

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

// exportedFields is the oracle of what the export may say of each kind:
// the payload fields that hold IDs, states, kinds, roles, counts and
// times, written by hand from the payload types, never from the code under
// test. A kind the export sends that has no row fails the test.
var exportedFields = map[port.EventKind][]string{
	port.KindSetupClaimed:          {"account_id"},
	port.KindAccountCreated:        {"account_id", "role"},
	port.KindAccountEmailChanged:   {"account_id"},
	port.KindAccountEmailConfirmed: {"account_id"},
	port.KindSessionStarted:        {"session_id", "account_id"},
	port.KindSessionRevoked:        {"session_id", "reason"},
	port.KindInviteCreated:         {"invite_id", "role", "expires_at"},
	port.KindInviteAccepted:        {"invite_id", "account_id"},
	port.KindTeamCreated:           {"team_id", "owner"},
	port.KindTeamMemberAdded:       {"account_id", "role", "invite_id"},
	port.KindTeamMemberRoleChanged: {"account_id", "from", "to"},
	port.KindTeamMemberRemoved:     {"account_id", "role"},
	port.KindTeamPolicyChanged:     {"network_mode", "network_rules", "root_commands", "messages_days", "computers_days", "action_recording"},
	port.KindTeamSSOChanged:        {"client_id"},
	port.KindBotSharingChanged:     {"bot_id", "shared"},
	port.KindRetentionSwept:        {"messages", "events", "computers"},
	port.KindToolCalled:            {"task_id", "call_id", "tool", "effect", "digest"},
	port.KindToolFinished:          {"task_id", "call_id", "status", "result_bytes"},
	port.KindApprovalDecided:       {"approval_id", "digest", "verdict", "source", "rule_id"},
	port.KindReviewDenied:          {"task_id", "call_id", "tool", "digest"},
}

func TestExportedFields_coverEveryExportedKind(t *testing.T) {
	for _, kind := range slices.Concat(port.AuditKinds, port.ActionKinds) {
		if _, ok := exportedFields[kind]; !ok {
			t.Errorf("the oracle has no row for %s, which the export sends", kind)
		}
	}
}

// fakeCollector is a TelemetryExporter whose collector keeps every batch
// it received, and fails the next calls failures says: before it receives
// the batch, or after, as when the acknowledgement is lost.
type fakeCollector struct {
	mu sync.Mutex
	// +checklocks:mu
	batches [][]port.TelemetryRecord
	// +checklocks:mu
	failures []failure
	// +checklocks:mu
	calls []time.Time
}

type failure int

const (
	refused failure = iota + 1
	ackLost
)

func (c *fakeCollector) ExportTelemetry(_ context.Context, records []port.TelemetryRecord) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.calls = append(c.calls, time.Now())

	var f failure
	if len(c.failures) > 0 {
		f, c.failures = c.failures[0], c.failures[1:]
	}

	if f == refused {
		return errors.New("the collector refused the batch")
	}

	c.batches = append(c.batches, slices.Clone(records))
	if f == ackLost {
		return errors.New("the collector's acknowledgement was lost")
	}

	return nil
}

func (c *fakeCollector) received() []port.TelemetryRecord {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Concat(c.batches...)
}

// exportWorld is an event log of every exported kind and some others: the
// admin's team, which records actions, and a member in no team, each with
// a bot whose tool calls are logged. Every free-text field holds a marker
// the export must never send.
type exportWorld struct {
	repo   *memrepo.Repo
	marker string
	// recorded are the action events of the team's bot; unrecorded those of
	// the bot of the account in no team.
	recorded, unrecorded []int64
}

func newExportWorld(t *testing.T) exportWorld {
	t.Helper()

	w := exportWorld{repo: memrepo.New(), marker: "free-" + rand.Text()}
	now := time.Now()
	admin := port.Account{ID: "acc-admin", Email: "ada@example.com", Name: w.marker, Role: port.RoleAdmin, CreatedAt: now}
	loner := port.Account{ID: "acc-loner", Email: "lo@example.com", Name: w.marker, Role: port.RoleMember, CreatedAt: now}

	policy := port.DefaultTeamPolicy
	policy.ActionRecording = true

	err := w.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		for _, a := range []port.Account{admin, loner} {
			if err := tx.CreateAccount(ctx, a, "$argon2id$x"); err != nil {
				return err
			}
		}

		if err := tx.CreateTeam(ctx, port.Team{ID: "team-1", Name: w.marker, Policy: policy, CreatedAt: now}, admin.ID); err != nil {
			return err
		}

		for id, owner := range map[port.BotID]port.AccountID{"bot-team": admin.ID, "bot-loner": loner.ID} {
			b := port.Bot{ID: id, Owner: owner, Name: w.marker, Model: port.ModelRef{Provider: port.ProviderXAI, ID: "grok"}, Status: port.BotActive, CreatedAt: now}
			if err := tx.CreateBot(ctx, b); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	w.append(t, "account/acc-admin", "instance", port.SetupClaimed{AccountID: admin.ID})
	w.append(t, "account/acc-admin", "account/acc-admin", port.AccountCreated{AccountID: admin.ID, Email: w.marker + "@example.com", Name: w.marker, Role: port.RoleAdmin})
	w.append(t, "account/acc-admin", "account/acc-admin", port.AccountEmailChanged{AccountID: admin.ID, Email: w.marker + "@example.org"})
	w.append(t, "account/acc-admin", "account/acc-admin", port.AccountEmailConfirmed{AccountID: admin.ID, Email: w.marker + "@example.org"})
	w.append(t, "invite/inv-1", "account/acc-admin", port.InviteCreated{InviteID: "inv-1", Email: w.marker + "@example.com", Role: port.RoleMember, ExpiresAt: now})
	w.append(t, port.TeamStream("team-1"), "account/acc-admin", port.TeamCreated{Team: "team-1", Name: w.marker, Owner: admin.ID})
	w.append(t, port.TeamStream("team-1"), "account/acc-admin", port.TeamPolicyChanged{Name: w.marker, Policy: policy})
	w.append(t, "bot/bot-team", "account/acc-admin", port.MessagePosted{Task: "task-1", From: port.MessageUser, Text: w.marker})
	w.append(t, "session/s-1", "account/acc-admin", port.SessionStarted{SessionID: "s-1", AccountID: admin.ID})
	w.append(t, "session/s-1", "account/acc-admin", port.SessionRevoked{SessionID: "s-1", Reason: port.RevokedBySignOut})
	w.append(t, "invite/inv-1", "account/acc-admin", port.InviteAccepted{InviteID: "inv-1", AccountID: admin.ID})

	team := port.TeamStream("team-1")
	for _, p := range []port.EventPayload{
		port.TeamMemberAdded{Account: admin.ID, Role: port.TeamOwner},
		port.TeamMemberRoleChanged{Account: admin.ID, From: port.TeamMember, To: port.TeamManager},
		port.TeamMemberRemoved{Account: admin.ID, Role: port.TeamManager},
		port.TeamSSOChanged{Issuer: "https://idp.example.com", ClientID: "dalbang", EmailDomain: "example.com"},
		port.BotSharingChanged{Bot: "bot-team", Shared: true},
		port.RetentionSwept{Messages: 3, Events: 4, Computers: []port.AccountID{admin.ID}},
	} {
		w.append(t, team, "account/acc-admin", p)
	}

	for _, bot := range []string{"bot-team", "bot-loner"} {
		seqs := []int64{
			w.append(t, "bot/"+bot, "bot/"+bot, port.ToolCalled{Task: "task-1", Call: "call-1", Tool: "shell", Effect: port.EffectExternal}),
			w.append(t, "bot/"+bot, "bot/"+bot, port.ReviewDenied{Task: "task-1", Call: "call-1", Tool: "shell", Action: w.marker, Target: w.marker, Reason: w.marker}),
			w.append(t, "bot/"+bot, "bot/"+bot, port.ToolFinished{Task: "task-1", Call: "call-1", Status: port.ToolCallStatus("denied")}),
			w.append(t, "bot/"+bot, "account/acc-admin", port.ApprovalDecided{Approval: "ap-1", Verdict: port.Verdict("deny"), Source: port.DecisionSource("card")}),
		}

		if bot == "bot-team" {
			w.recorded = seqs
		} else {
			w.unrecorded = seqs
		}
	}

	return w
}

func (w exportWorld) append(t *testing.T, stream, actor string, p port.EventPayload) int64 {
	t.Helper()

	var seq int64

	err := w.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		e := port.Event{ID: port.EventID(rand.Text()), Stream: stream, Actor: actor, Time: time.Now()}
		if err := e.SetPayload(p); err != nil {
			return err
		}

		// Stamped as the app stamps an event when it happens: every event
		// but the loner's concerns team-1, which records actions.
		if stream != "account/acc-loner" && stream != "bot/bot-loner" {
			e.Team, e.Recorded = "team-1", true
		}

		if err := tx.AppendEvents(ctx, e); err != nil {
			return err
		}

		events, err := tx.Events(ctx, 0, 1000)
		seq = events[len(events)-1].Seq

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return seq
}

// wantExported is the oracle of which events the export sends: an audit
// kind always, an action kind of the recording team's bot.
func (w exportWorld) wantExported(t *testing.T) []int64 {
	t.Helper()

	var want []int64

	for _, e := range storedEvents(t, w.repo) {
		if slices.Contains(port.AuditKinds, e.Kind) || slices.Contains(w.recorded, e.Seq) {
			want = append(want, e.Seq)
		}
	}

	return want
}

// export runs the export on an App over w until its cursor has passed the
// last event, then stops it.
func export(t *testing.T, w exportWorld, c *fakeCollector) {
	t.Helper()

	a := appWith(t, w.repo, app.Computers{}, app.Agent{Telemetry: c})
	events := storedEvents(t, w.repo)
	last := events[len(events)-1].Seq

	ctx, cancel := context.WithCancel(t.Context())

	var (
		running sync.WaitGroup
		err     error
	)

	running.Go(func() { err = a.ExportTelemetry(ctx, func(error) {}) })

	for cursor(t, w.repo) != last {
		time.Sleep(time.Second)
	}

	cancel()
	running.Wait()

	if err != nil {
		t.Errorf("ExportTelemetry returned %v after its context ended, want nil", err)
	}
}

func cursor(t *testing.T, repo port.Repo) int64 {
	t.Helper()

	var seq int64

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		seq, err = tx.ExportCursor(ctx)

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return seq
}

// wantAllowed checks r against the oracle: only the fields its kind's row
// allows, no free text, and the team of the account it concerns.
func (w exportWorld) wantAllowed(t *testing.T, r port.TelemetryRecord) {
	t.Helper()

	fields, ok := exportedFields[r.Kind]
	if !ok {
		t.Errorf("the export sent %s, which no row allows", r.Kind)
	}

	for k, v := range r.Attributes {
		if !slices.Contains(fields, k) {
			t.Errorf("the record of %s carries %s, which the oracle does not allow", r.Kind, k)
		}

		if strings.Contains(v, w.marker) {
			t.Errorf("the record of %s carries free text in %s", r.Kind, k)
		}
	}

	wantTeam := port.TeamID("")
	if r.Stream != "account/acc-loner" && r.Stream != "bot/bot-loner" {
		wantTeam = "team-1"
	}

	if r.Team != wantTeam {
		t.Errorf("the record of %s on %s names team %q, want %q", r.Kind, r.Stream, r.Team, wantTeam)
	}
}

func TestExportTelemetry_sendsTheExportedKindsWithoutFreeText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newExportWorld(t)
		c := &fakeCollector{}
		export(t, w, c)

		var (
			seqs []int64
			sent []port.EventKind
		)

		for _, r := range c.received() {
			seqs = append(seqs, r.Seq)
			sent = append(sent, r.Kind)
			w.wantAllowed(t, r)
		}

		for _, kind := range slices.Concat(port.AuditKinds, port.ActionKinds) {
			if !slices.Contains(sent, kind) {
				t.Errorf("the export sent no record of %s", kind)
			}
		}

		if want := w.wantExported(t); !slices.Equal(seqs, want) {
			t.Errorf("the export sent events %v, want %v", seqs, want)
		}
	})
}

// TestExportTelemetry_isAtLeastOnce: a refused batch moves no cursor and
// comes again; a batch whose acknowledgement was lost comes again whole,
// and the collector drops the copies by Seq; a restart sends nothing that
// was acknowledged and skips nothing.
func TestExportTelemetry_isAtLeastOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newExportWorld(t)
		c := &fakeCollector{failures: []failure{refused, ackLost}}
		export(t, w, c)

		want := w.wantExported(t)
		bySeq := map[int64]int{}

		for _, r := range c.received() {
			bySeq[r.Seq]++
		}

		for _, s := range want {
			if bySeq[s] != 2 {
				t.Errorf("event %d reached the collector %d times, want twice: once lost, once acknowledged", s, bySeq[s])
			}
		}

		more := w.append(t, "account/acc-admin", "account/acc-admin", port.SessionStarted{SessionID: "s-2", AccountID: "acc-admin"})
		restarted := &fakeCollector{}
		export(t, w, restarted)

		if got := restarted.received(); len(got) != 1 || got[0].Seq != more {
			t.Errorf("after a restart the export sent %d records, want only the new event %d", len(got), more)
		}
	})
}

// TestExportTelemetry_backsOffAfterFailures: failures in a row wait 2, 4,
// 8 seconds and so on, up to a minute, and a success starts again at 2.
func TestExportTelemetry_backsOffAfterFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newExportWorld(t)
		failures := make([]failure, 8)
		for i := range failures {
			failures[i] = refused
		}

		c := &fakeCollector{failures: failures}
		start := time.Now()
		export(t, w, c)

		c.mu.Lock()
		calls := slices.Clone(c.calls)
		c.mu.Unlock()

		s := time.Second
		want := []time.Duration{0, 2 * s, 6 * s, 14 * s, 30 * s, 62 * s, 122 * s, 182 * s, 242 * s}
		for i, at := range calls[:len(want)] {
			if got := at.Sub(start); got != want[i] {
				t.Errorf("call %d came %v after the start, want %v", i, got, want[i])
			}
		}
	})
}
