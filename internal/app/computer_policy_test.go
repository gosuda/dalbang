package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/app/approval"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// joinTeam stores team "team-1" with policy, whose owner is owner.
func joinTeam(t *testing.T, repo port.Repo, owner port.AccountID, policy port.TeamPolicy) {
	t.Helper()

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateTeam(ctx, port.Team{ID: "team-1", Name: "Research", Policy: policy, CreatedAt: time.Now()}, owner)
	})
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
}

// setPolicy makes policy team id's policy, as its owner would.
func setPolicy(t *testing.T, repo port.Repo, id port.TeamID, policy port.TeamPolicy) {
	t.Helper()

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.UpdateTeam(ctx, port.Team{ID: id, Name: "Research", Policy: policy})
	})
	if err != nil {
		t.Fatalf("UpdateTeam: %v", err)
	}
}

var (
	allowlistPolicy = port.TeamPolicy{Network: port.NetworkPolicy{Mode: port.NetworkAllowlistOnly, Rules: []port.NetworkRule{"example.com"}}}
	rootPolicy      = port.TeamPolicy{Network: port.NetworkPolicy{Mode: port.NetworkDenyListed, Rules: []port.NetworkRule{"203.0.113.0/24"}}, RootCommands: true}
)

// TestComputer_runsUnderThePolicyOfItsStart: a computer gets its owner's
// team policy, or the default one outside a team, when it starts, by any
// start: a first wake, a restore and a reset. A later change of the policy
// reaches it at its next start, not while it runs.
func TestComputer_runsUnderThePolicyOfItsStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ada, bo := r.person("ada"), r.person("bo")
		joinTeam(t, r.repo, ada.Account.ID, allowlistPolicy)

		policyOf := func(p port.Principal, when string, want port.TeamPolicy) {
			t.Helper()

			if got := r.running(p).Spec().Policy; !samePolicy(got, want) {
				t.Errorf("%s: the computer runs under %+v, want %+v", when, got, want)
			}
		}

		r.wake(ada)
		policyOf(ada, "first wake", allowlistPolicy)

		r.wake(bo)
		policyOf(bo, "first wake outside a team", port.DefaultTeamPolicy)

		setPolicy(t, r.repo, "team-1", rootPolicy)
		policyOf(ada, "after the change, still running", allowlistPolicy)

		r.hibernate(ada)
		r.wake(ada)

		if r.running(ada).RestoredFrom() == "" {
			t.Fatal("the wake did not restore, so it proves nothing of a restore")
		}

		policyOf(ada, "restore after the change", rootPolicy)

		setPolicy(t, r.repo, "team-1", allowlistPolicy)

		if _, err := r.app.ResetComputer(t.Context(), ada); err != nil {
			t.Fatalf("ResetComputer: %v", err)
		}

		policyOf(ada, "reset after the second change", allowlistPolicy)
	})
}

func samePolicy(a, b port.TeamPolicy) bool {
	return a.Network.Mode == b.Network.Mode && slices.Equal(a.Network.Rules, b.Network.Rules) &&
		a.RootCommands == b.RootCommands && a.Retention == b.Retention && a.ActionRecording == b.ActionRecording
}

// TestRootShell_neverRunsWithoutAPerson: Invariant 4 of the lane. Whatever
// the command, the rules that cover it, the taint of the turn and Auto
// Review's verdict, a command as root is never run by the decision table
// and never offers always_allow: only a person's allow_once on its own card
// runs it.
func TestRootShell_neverRunsWithoutAPerson(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 9))
	words := []string{"ls", "id -u", "cat /root/.vnc/passwd", "apt-get install -y jq", "echo hi", "true", "rm -rf /tmp/x", "curl https://example.com/"}
	reviews := []*port.AutoReview{nil, {Verdict: port.ReviewAllow, Reason: "fine"}, {Verdict: port.ReviewAsk, Reason: "check"}, {Verdict: port.ReviewDeny, Reason: "no"}}

	for range 500 {
		args, err := json.Marshal(map[string]any{"command": words[rng.IntN(len(words))], "as_root": true, "timeout_seconds": 1 + rng.IntN(600)})
		if err != nil {
			t.Fatal(err)
		}

		scope, err := app.RootShellScope(string(args))
		if err != nil {
			t.Fatalf("RootShellScope(%s): %v", args, err)
		}

		c := approval.Call{
			Digest:       port.CallDigest{byte(rng.IntN(256))},
			Effect:       scope.Effect,
			Match:        []port.RuleKind{"", port.RuleAllow, port.RuleAskFirst}[rng.IntN(3)],
			Tainted:      rng.IntN(2) == 0,
			WritesMemory: rng.IntN(2) == 0,
		}
		review := reviews[rng.IntN(len(reviews))]

		got := approval.Rule(c, review)
		if got.Outcome == approval.Run || got.Offer || got.Grant.Covers(c.Digest) || c.Reviewed() {
			t.Fatalf("%s as %+v reviewed %v: outcome %v, offer %v, reviewed %v; a root command must always ask a person", args, c, review, got.Outcome, got.Offer, c.Reviewed())
		}
	}
}

// TestRootShell_isOfferedOnlyUnderRootCommands: a team without root
// commands gets the shell without as_root, which refuses the argument
// rather than run the command as the desktop user.
func TestRootShell_isOfferedOnlyUnderRootCommands(t *testing.T) {
	if _, err := app.ScopeOf("shell", `{"command":"id -u","as_root":true}`); err == nil {
		t.Error("the shell without root commands took as_root")
	}

	if scope, err := app.RootShellScope(`{"command":"ls"}`); err != nil || scope.Effect != port.EffectExternal {
		t.Errorf("a command not as root = %q, %v; want the shell's usual effect", scope.Effect, err)
	}
}

// rootGuest records the guest commands of a computer and answers each.
type rootGuest struct {
	mu sync.Mutex
	// +checklocks:mu
	specs []port.ExecSpec
}

func (g *rootGuest) exec(_ context.Context, spec port.ExecSpec) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.specs = append(g.specs, spec)

	if spec.Stdout != nil {
		_, _ = fmt.Fprint(spec.Stdout, "0")
	}

	return 0, nil
}

func (g *rootGuest) asRoot() []port.ExecSpec {
	g.mu.Lock()
	defer g.mu.Unlock()

	return slices.DeleteFunc(slices.Clone(g.specs), func(s port.ExecSpec) bool { return s.User != "root" })
}

// allowCards allows every card the bot raises, once each, as a person
// would.
func (b *bots) allowCards() {
	b.t.Helper()

	var watch sync.WaitGroup
	b.t.Cleanup(watch.Wait)

	watch.Go(func() {
		_ = b.app.WatchBot(b.t.Context(), b.p, port.BotCursor{Bot: b.bot.ID}, func(e port.Event) error {
			if e.Kind != port.KindApprovalRequested {
				return nil
			}

			var card port.ApprovalCard
			if err := json.Unmarshal(e.Payload, &card); err != nil {
				return err
			}

			return b.app.DecideApproval(b.t.Context(), b.p, card.ID, port.ApprovalDecision{Verdict: port.VerdictAllowOnce})
		})
	})
}

var rootCall = model.Call("call-1", "shell", map[string]any{"command": "id -u", "as_root": true})

// TestRootShell_runsAsRootOnAComputerStartedUnderIt: under root commands a
// person's allow runs the command as root, in a bash that reads no
// start-up file the desktop user could have planted and finds programs
// only in the image's own folders.
func TestRootShell_runsAsRootOnAComputerStartedUnderIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		guest := &rootGuest{}
		b := newBots(t, guest.exec, 0)
		joinTeam(t, b.repo, b.p.Account.ID, rootPolicy)
		b.allowCards()
		b.model.Script(model.Calls(rootCall), model.Text("Done."))

		b.post("Who am I as root?")
		synctest.Wait()

		if n := len(b.cards()); n != 1 {
			t.Errorf("%d cards, want the root command's own", n)
		}

		ran := guest.asRoot()
		if len(ran) != 1 {
			t.Fatalf("%d commands ran as root, want 1", len(ran))
		}

		want := []string{"/bin/bash", "--noprofile", "--norc", "-c", "id -u"}
		if !slices.Equal(ran[0].Argv, want) || !slices.Contains(ran[0].Env, "HOME=/root") || !slices.ContainsFunc(ran[0].Env, func(e string) bool { return strings.HasPrefix(e, "PATH=/usr/local/sbin:") }) {
			t.Errorf("the root command ran as %q with %q, want %q in root's home with the system path", ran[0].Argv, ran[0].Env, want)
		}
	})
}

// TestRootShell_refusedOnAComputerStartedWithout: Invariant 5 of the lane.
// A computer started while the team allowed no root commands runs none,
// even once the team allows them and a person allows the call: the
// computer keeps the policy it started with.
func TestRootShell_refusedOnAComputerStartedWithout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		guest := &rootGuest{}
		b := newBots(t, guest.exec, 0)
		joinTeam(t, b.repo, b.p.Account.ID, allowlistPolicy)
		b.wake(b.p)

		setPolicy(t, b.repo, "team-1", rootPolicy)
		b.allowCards()
		b.model.Script(model.Calls(rootCall), model.Text("Done."))

		b.post("Who am I as root?")
		synctest.Wait()

		if ran := guest.asRoot(); len(ran) != 0 {
			t.Errorf("%d commands ran as root on a computer started without root commands", len(ran))
		}

		res, ok := lastResult(b.transcript(), "call-1")
		if !ok || !res.Failed || !strings.Contains(resultText(res), "allowed no root commands") {
			t.Errorf("the root call's result is %+v, want it refused for the start policy", res)
		}
	})
}
