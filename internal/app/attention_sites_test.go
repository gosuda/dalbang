package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// raised returns the attention.raised payloads b's bot logged of kind.
func raised(b *bots, kind port.AttentionKind) []port.AttentionRaised {
	return slices.DeleteFunc(payloads[port.AttentionRaised](b.rig, port.KindAttentionRaised),
		func(r port.AttentionRaised) bool { return r.Kind != kind })
}

// wantRaised fails the test unless b's bot raised one attention of want's
// kind, about its subject with its title, and returns it.
func wantRaised(t *testing.T, b *bots, want port.AttentionRaised) port.AttentionRaised {
	t.Helper()

	got := raised(b, want.Kind)
	if len(got) != 1 || got[0].Subject != want.Subject || got[0].Title != want.Title {
		t.Fatalf("raised %+v of kind %s, want one about %s titled %q", got, want.Kind, want.Subject, want.Title)
	}

	return got[0]
}

// wantResolved fails the test unless attention id ended resolved.
func wantResolved(t *testing.T, b *bots, id port.AttentionID) {
	t.Helper()

	for _, e := range payloads[port.AttentionEnded](b.rig, port.KindAttentionEnded) {
		if e.Attention == id && e.Outcome == port.AttentionResolved {
			return
		}
	}

	t.Errorf("attention %s did not end resolved", id)
}

// TestAttention_cardLapseResolves: a background card raises its attention,
// and its lapse resolves it.
func TestAttention_cardLapseResolves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		b.model.Script(model.Calls(sendToBob), model.Text("Bob was not told."))
		b.postBackground("Tell Bob")
		synctest.Wait()

		card := b.cards()[0]
		at := wantRaised(t, b, port.AttentionRaised{Kind: port.AttentionApproval, Subject: string(card.ID), Title: "Dal needs your approval: " + card.Action})

		time.Sleep(time.Until(card.ExpiresAt))
		synctest.Wait()
		wantResolved(t, b, at.Attention)
	})
}

// TestAttention_secureFormCloseResolves: a Secure Form raises its
// attention, and its decline, or its task's stop, resolves it.
func TestAttention_secureFormCloseResolves(t *testing.T) {
	for name, closeForm := range map[string]func(b *bots, form port.SecureFormRequest, task port.TaskID){
		"declined": func(b *bots, form port.SecureFormRequest, _ port.TaskID) {
			if err := b.app.DeclineSecureForm(b.t.Context(), b.p, form.ID); err != nil {
				b.t.Fatalf("DeclineSecureForm: %v", err)
			}
		},
		"stopped": func(b *bots, _ port.SecureFormRequest, task port.TaskID) { b.stop(task) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newVaultBots(t, nil, &fillingBrowser{})
				b.model.Script(model.Calls(secureForm), model.Text("I could not sign in."))
				task := b.post("Sign in to the shop")
				synctest.Wait()

				form := payloads[port.SecureFormRequest](b.rig, port.KindSecureFormRequested)[0]
				at := wantRaised(t, b, port.AttentionRaised{Kind: port.AttentionSecureForm, Subject: string(form.ID), Title: "Dal asks for " + string(form.Name)})

				closeForm(b, form, task)
				synctest.Wait()
				wantResolved(t, b, at.Attention)
			})
		})
	}
}

// TestAttention_mcpAnswerResolves: an MCP server's question raises its
// attention, and the person's answer resolves it.
func TestAttention_mcpAnswerResolves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		b, questions := asked(t, f, repoForm)
		q := questions[0]
		at := wantRaised(t, b, port.AttentionRaised{Kind: port.AttentionMCPQuestion, Subject: string(q.ID), Title: "Dal: " + string(q.Server) + " needs your answer"})

		answer := port.MCPElicitAnswer{Action: port.ElicitDecline}
		if err := b.app.AnswerMCPElicitation(t.Context(), b.p, q.ID, answer); err != nil {
			t.Fatalf("AnswerMCPElicitation: %v", err)
		}

		synctest.Wait()
		wantResolved(t, b, at.Attention)
	})
}

// TestAttention_taskFailed: a task that fails raises the attention of its
// row, in the words of its problem.
func TestAttention_taskFailed(t *testing.T) {
	refusal := model.Answer{Events: []port.ModelEvent{model.Usage, port.StopRefusal}}

	for name, tc := range map[string]struct {
		budget port.TokenBudget
		answer model.Answer
		title  string
	}{
		"refused":     {0, refusal, "Dal could not finish"},
		"over budget": {100, model.Calls(model.Call("call-1", "fetch", map[string]string{"url": "https://example.com"})), "Dal stopped: the monthly budget is used up"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBots(t, nil, tc.budget)
				b.model.Script(tc.answer)
				task := b.post("Do it")
				synctest.Wait()

				if got := b.status(task).State; got != port.TaskFailed {
					t.Fatalf("the task is %s, want failed", got)
				}

				wantRaised(t, b, port.AttentionRaised{Kind: port.AttentionTaskFailed, Subject: string(task), Title: tc.title})
			})
		})
	}
}

// TestAttention_routinePausedByALimit: a pause for the budget raises the
// routine's attention, and an owner's pause raises none.
func TestAttention_routinePausedByALimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 200)
		b.model.Script(model.Text("one"), model.Text("two"))
		b.post("Spend")
		synctest.Wait()
		b.post("Spend more")
		synctest.Wait()

		r, keys := b.createRoutine(webhookOnly("Hook"))
		wantSkipped(t, b.fire(keys[0], "go"), port.SkippedForBudget)
		wantRaised(t, b, port.AttentionRaised{Kind: port.AttentionRoutinePaused, Subject: string(r.ID), Title: "Dal: Hook is paused"})

		owned, _ := b.createRoutine(webhookOnly("Owned"))
		in := webhookOnly("Owned")
		in.Paused = true

		if _, _, err := b.app.UpdateRoutine(t.Context(), b.p, owned.ID, in); err != nil {
			t.Fatalf("UpdateRoutine: %v", err)
		}

		if got := raised(b, port.AttentionRoutinePaused); len(got) != 1 {
			t.Errorf("raised %+v, want only the budget's pause", got)
		}
	})
}

// TestAttention_routinePauseEndsWithThePause: the attention of a limit's
// pause is resolved when that pause ends, whether its owner edits the
// routine, a later firing finds the limit clear, or the routine is deleted,
// so no push says a running routine is paused.
func TestAttention_routinePauseEndsWithThePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 200)
		b.model.Script(model.Text("one"), model.Text("two"))
		b.post("Spend")
		synctest.Wait()
		b.post("Spend more")
		synctest.Wait()

		attentionOf := map[port.RoutineID]port.AttentionID{}
		routines := map[string]port.Routine{}
		keys := map[string]port.WebhookKey{}

		for _, name := range []string{"Edited", "Deleted", "Resumed"} {
			r, k := b.createRoutine(webhookOnly(name))
			wantSkipped(t, b.fire(k[0], "go"), port.SkippedForBudget)
			routines[name], keys[name] = r, k[0]
		}

		for _, at := range raised(b, port.AttentionRoutinePaused) {
			attentionOf[port.RoutineID(at.Subject)] = at.Attention
		}

		if len(attentionOf) != 3 {
			t.Fatalf("raised %+v, want one attention for each paused routine", raised(b, port.AttentionRoutinePaused))
		}

		if _, _, err := b.app.UpdateRoutine(t.Context(), b.p, routines["Edited"].ID, webhookOnly("Edited")); err != nil {
			t.Fatalf("UpdateRoutine: %v", err)
		}

		if err := b.app.DeleteRoutine(t.Context(), b.p, routines["Deleted"].ID); err != nil {
			t.Fatalf("DeleteRoutine: %v", err)
		}

		_, end := port.UsageMonth(time.Now())
		time.Sleep(time.Until(end))
		b.model.Script(model.Text("a new month"))
		wantRunning(t, b.fire(keys["Resumed"], "go"))
		synctest.Wait()

		for _, r := range routines {
			wantResolved(t, b, attentionOf[r.ID])
		}

		wantEndedBeforeChange(t, b, routines["Edited"].ID, attentionOf[routines["Edited"].ID])
	})
}

// wantEndedBeforeChange checks that the end of attention, which the pause
// of routine raised, is logged before the routine.pause_changed that ended
// that pause, so a device dismisses the old pause's notice before it reads
// the new pause.
func wantEndedBeforeChange(t *testing.T, b *bots, routine port.RoutineID, attention port.AttentionID) {
	t.Helper()

	events := storedEvents(t, b.repo)
	ended := eventIndex(events, port.KindAttentionEnded, func(p port.AttentionEnded) bool { return p.Attention == attention })
	changed := eventIndex(events, port.KindRoutinePauseChanged, func(p port.RoutinePauseChanged) bool { return p.Routine == routine && p.Paused == "" })

	if ended < 0 || changed < 0 || ended > changed {
		t.Errorf("attention.ended at %d and routine.pause_changed at %d, want the end first", ended, changed)
	}
}

// eventIndex is the index in events of the first of kind whose payload
// match accepts, or -1.
func eventIndex[T any](events []port.Event, kind port.EventKind, match func(T) bool) int {
	for i, e := range events {
		var p T
		if e.Kind == kind && json.Unmarshal(e.Payload, &p) == nil && match(p) {
			return i
		}
	}

	return -1
}

// TestAttention_routineRunFailed: a run that fails, on its task or before
// one on its source, raises the run's attention.
func TestAttention_routineRunFailed(t *testing.T) {
	t.Run("on its task", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newBots(t, nil, 100)
			b.model.Script(model.Calls(model.Call("call-1", "fetch", map[string]string{"url": "https://example.com"})))
			r, keys := b.createRoutine(webhookOnly("Hook"))
			b.fire(keys[0], "go")
			synctest.Wait()

			run := b.history(r.ID)[0]
			wantRaised(t, b, port.AttentionRaised{Kind: port.AttentionRoutineFailed, Subject: string(run.ID), Title: "Dal: Hook failed"})
		})
	})

	t.Run("on its source", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			page := &watchedPage{}
			page.set("", port.ErrUnavailable)
			b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Web: page, Scheduler: newScheduler(t)})
			r, _ := b.createRoutine(pageWatch(port.ChangeText, ""))
			b.startRoutines()
			synctest.Wait()

			runs := b.history(r.ID)
			if len(runs) != 1 || runs[0].Task != "" {
				t.Fatalf("runs %+v, want one failed before any task", runs)
			}

			wantRaised(t, b, port.AttentionRaised{Kind: port.AttentionRoutineFailed, Subject: string(runs[0].ID), Title: "Dal: " + r.Name + " failed"})
		})
	})
}

// TestAttention_memoryProposalRaisesAndItsEndResolves: a member's chat with
// a Team Bot proposes a memory entry, which raises its attention for the
// Team Bot's owner on the Team Bot, not on the chat; the owner's decision,
// or the entry's deletion, resolves it.
func TestAttention_memoryProposalRaisesAndItsEndResolves(t *testing.T) {
	for name, end := range map[string]func(tm *team, id port.MemoryEntryID){
		"decided": func(tm *team, id port.MemoryEntryID) {
			must(tm.app.DecideMemoryEntry(tm.t.Context(), tm.p, id, true))(tm.t, "DecideMemoryEntry")
		},
		"deleted": func(tm *team, id port.MemoryEntryID) {
			mustDo(tm.t, "DeleteMemoryEntry", tm.app.DeleteMemoryEntry(tm.t.Context(), tm.p, id))
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tm := newTeam(t, port.TeamMember)
				tm.model.Script(model.Calls(remembering("call-1", port.MemoryFact, "Bob reviews the release notes.")), model.Text("Noted."))
				task := must(tm.app.PostMessage(t.Context(), tm.bob, tm.chat.ID, port.ChatMessage{Text: "Remember that I review the notes"}))(t, "PostMessage")
				synctest.Wait()

				proposal := tm.wantProposal(task, "Bob reviews the release notes.")
				at := wantRaised(t, tm.bots, port.AttentionRaised{
					Kind: port.AttentionMemoryEntry, Subject: string(proposal), Title: tm.bot.Name + " has a memory entry to approve",
				})

				var stored port.Attention

				tm.read(func(ctx context.Context, tx port.RepoTx) error {
					var err error

					stored, err = tx.Attention(ctx, at.Attention)

					return err
				})

				if stored.Bot != tm.bot.ID || stored.End != nil {
					t.Errorf("attention %+v, want open on the Team Bot %s, whose owner decides", stored, tm.bot.ID)
				}

				end(tm, proposal)
				synctest.Wait()
				wantResolved(t, tm.bots, at.Attention)
			})
		})
	}
}

// TestAttention_failedComputerIsNotEscalated: a computer that fails raises
// no attention, so nothing is pushed or emailed for it; its clients learn
// it from computer.state_changed.
func TestAttention_failedComputerIsNotEscalated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		subscribe(t, n.app, n.p)
		n.host.FailNext(computer.OpBoot, errors.New("injected boot failure"))

		status, err := n.app.WakeComputer(t.Context(), n.p)
		if err != nil || status.State != port.StateFailed {
			t.Fatalf("WakeComputer: %+v, %v; want a failed computer", status, err)
		}

		time.Sleep(time.Hour)
		synctest.Wait()

		if got := payloads[port.AttentionRaised](n.rig, port.KindAttentionRaised); len(got) != 0 {
			t.Errorf("a failed computer raised %+v", got)
		}

		if p, e := n.pusher.pushes(), n.mailer.emails(); len(p)+len(e) != 0 {
			t.Errorf("a failed computer was pushed %d and emailed %d times", len(p), len(e))
		}
	})
}

// TestEscalation_sendsOnlyAfterTheRungCommits: when a push goes out, the
// rung it sends is already stored, so the send cannot precede the commit
// that took it.
func TestEscalation_sendsOnlyAfterTheRungCommits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNoticed(t, app.Agent{})
		subscribe(t, n.app, n.p)

		var stages []port.AttentionStage

		n.pusher.onPush = func(p port.AttentionPush) {
			n.read(func(ctx context.Context, tx port.RepoTx) error {
				at, err := tx.Attention(ctx, p.Attention)
				stages = append(stages, at.Stage)

				return err
			})
		}

		raiseCard(t, n)
		time.Sleep(time.Minute)
		synctest.Wait()

		if !slices.Equal(stages, []port.AttentionStage{port.StagePushed}) {
			t.Errorf("the push saw the stored rung %v, want pushed", stages)
		}
	})
}
