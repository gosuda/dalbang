package app_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	mcpout "gosuda.org/dalbang/internal/out/mcp"
	"gosuda.org/dalbang/internal/port"
)

// TestMCP_changedReachDropsWhatWasLearned: moving a signed-in server to
// stdio and back drops its grant and the tools it listed, whose effects
// held for the old transport: the server is stored failed while the
// computer sleeps, then needs a new sign-in with a new client.
func TestMCP_changedReachDropsWhatWasLearned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, p := mcpOwner(t, f)
		server := signedIn(t, r.app, f, p)

		stdio := oauthInput
		stdio.Transport, stdio.Auth = port.MCPTransport{Kind: port.TransportStdio, Command: []string{"notes"}}, port.MCPAuth{Kind: port.AuthNone}

		conn, err := r.app.UpdateMCPServer(t.Context(), p, server.ID, stdio)
		if err != nil || conn.Server.State != port.MCPFailed || len(conn.Server.Tools) != 0 {
			t.Fatalf("UpdateMCPServer to stdio = %+v, %v; want a failed server with no tools", conn.Server, err)
		}

		conn, err = r.app.UpdateMCPServer(t.Context(), p, server.ID, oauthInput)
		if err != nil || conn.Server.State != port.MCPNeedsSignIn {
			t.Fatalf("UpdateMCPServer back = %+v, %v; want a server that needs a sign-in", conn.Server, err)
		}

		f.mu.Lock()
		defer f.mu.Unlock()

		if f.clients != 2 {
			t.Errorf("%d clients registered, want a new one once the grant was dropped", f.clients)
		}
	})
}

// TestMCP_anotherAccountsServerIsNotFound: a server of another account's
// is not found by update, delete, connect or list.
func TestMCP_anotherAccountsServerIsNotFound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		server := signedIn(t, r.app, f, ada)
		bob := r.person("bob")

		_, err := r.app.UpdateMCPServer(t.Context(), bob, server.ID, oauthInput)
		wantCode(t, "bob's update", err, port.CodeNotFound)

		_, err = r.app.ConnectMCPServer(t.Context(), bob, server.ID, port.MCPReturnWeb)
		wantCode(t, "bob's connection", err, port.CodeNotFound)

		wantCode(t, "bob's delete", r.app.DeleteMCPServer(t.Context(), bob, server.ID), port.CodeNotFound)

		if servers, err := r.app.ListMCPServers(t.Context(), bob); err != nil || len(servers) != 0 {
			t.Errorf("bob lists %+v, %v", servers, err)
		}
	})
}

// TestMCP_signInFinishesForItsOwnerAlone: the handoff of ada's sign-in,
// brought back by bob's session, as when ada led bob to her sign-in URL so
// that his authorization reaches her server, is not found whole, secret
// and all: the code is not exchanged and ada's server keeps waiting for its
// sign-in. The landing is spent, so ada's own session cannot finish it with
// the handoff bob's browser holds either; a new connection starts a new
// sign-in.
func TestMCP_signInFinishesForItsOwnerAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		bob := r.person("bob")

		conn, err := r.app.CreateMCPServer(t.Context(), ada, oauthInput)
		if err != nil {
			t.Fatal(err)
		}

		h, _ := returned(t, r.app, f, conn.SignInURL)

		_, err = r.app.FinishMCPSignIn(t.Context(), bob, h)
		wantCode(t, "bob finishing ada's sign-in", err, port.CodeNotFound)

		if servers, err := r.app.ListMCPServers(t.Context(), ada); err != nil || len(servers) != 1 || servers[0].State != port.MCPNeedsSignIn || len(f.secrets()) != 0 {
			t.Fatalf("ada's servers %+v, %v, %d tokens issued; want her server waiting for its sign-in and no exchange", servers, err, len(f.secrets()))
		}

		_, err = r.app.FinishMCPSignIn(t.Context(), ada, h)
		wantCode(t, "ada finishing the sign-in bob brought back", err, port.CodeNotFound)

		if conn, err = r.app.ConnectMCPServer(t.Context(), ada, conn.Server.ID, port.MCPReturnWeb); err != nil || conn.SignInURL == "" {
			t.Fatalf("ConnectMCPServer after the spent sign-in = %+v, %v; want a new sign-in", conn, err)
		}
	})
}

// TestMCP_othersLapsedSignInIsNotFound: on a lapsed landing of ada's, bob
// gets not found, as on any landing of hers, and ada's session with a wrong
// secret too, not expired, so a session that does not hold the handoff
// learns nothing of the sign-in.
func TestMCP_othersLapsedSignInIsNotFound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		bob := r.person("bob")

		conn, err := r.app.CreateMCPServer(t.Context(), ada, oauthInput)
		if err != nil {
			t.Fatal(err)
		}

		h, _ := returned(t, r.app, f, conn.SignInURL)

		time.Sleep(10*time.Minute + time.Second)

		_, err = r.app.FinishMCPSignIn(t.Context(), bob, h)
		wantCode(t, "bob finishing ada's lapsed sign-in", err, port.CodeNotFound)

		conn, err = r.app.ConnectMCPServer(t.Context(), ada, conn.Server.ID, port.MCPReturnWeb)
		if err != nil {
			t.Fatal(err)
		}

		h, _ = returned(t, r.app, f, conn.SignInURL)

		time.Sleep(10*time.Minute + time.Second)

		_, err = r.app.FinishMCPSignIn(t.Context(), ada, port.MCPHandoff{State: h.State, Secret: port.NewSecret([]byte(rand.Text()))})
		wantCode(t, "ada finishing her lapsed sign-in without its secret", err, port.CodeNotFound)
	})
}

// TestMCP_refreshesBeforeExpiry: an access token within a minute of its
// expiry is refreshed before a connection uses it.
func TestMCP_refreshesBeforeExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, p := mcpOwner(t, f)
		server := signedIn(t, r.app, f, p)

		time.Sleep(time.Hour - 30*time.Second)

		if conn, err := r.app.ConnectMCPServer(t.Context(), p, server.ID, port.MCPReturnWeb); err != nil || conn.Server.State != port.MCPReady {
			t.Fatalf("ConnectMCPServer = %+v, %v", conn.Server, err)
		}

		f.mu.Lock()
		defer f.mu.Unlock()

		if f.refreshes != 1 {
			t.Errorf("%d refreshes, want one before the token expired", f.refreshes)
		}
	})
}

// TestMCP_offersOnlyReadyEnabledTools: a model sees the tools of an
// enabled, Ready server, but none of a turned-off server, and no tool whose
// name does not fit a tool name.
func TestMCP_offersOnlyReadyEnabledTools(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		badName := searchTool
		badName.Name = "search issues"
		f := newFakeMCP(searchTool, badName)
		b := newBotsOn(t, nil, port.ComputerFunctions, f.agent())
		server := signedIn(t, b.app, f, b.p)

		b.model.Script(model.Text("ok"), model.Text("ok"))
		b.post("Hi")
		synctest.Wait()

		off := oauthInput
		off.Enabled = false

		if _, err := b.app.UpdateMCPServer(t.Context(), b.p, server.ID, off); err != nil {
			t.Fatal(err)
		}

		b.post("Hi again")
		synctest.Wait()

		reqs := b.model.Requests()
		if len(reqs) != 2 || !slices.Equal(mcpToolsOf(reqs[0]), []port.ToolName{"mcp_github_search"}) || len(mcpToolsOf(reqs[1])) != 0 {
			t.Errorf("the model was offered %v, then %v; want the one fitting tool, then none", mcpToolsOf(reqs[0]), mcpToolsOf(reqs[len(reqs)-1]))
		}
	})
}

func mcpToolsOf(req port.ModelRequest) []port.ToolName {
	var names []port.ToolName

	for _, s := range req.Tools {
		if len(s.Name) > 4 && s.Name[:4] == "mcp_" {
			names = append(names, s.Name)
		}
	}

	return names
}

// TestMCP_stdioToolCallRunsInTheGuest: a task's call of a stdio server's
// tool, once its card is allowed, starts the server's command in the
// computer for that call alone, and the command has ended once the call's
// result is in.
func TestMCP_stdioToolCallRunsInTheGuest(t *testing.T) {
	guest := &guestMCPServer{}
	client := mcpout.New(http.DefaultTransport, "test")
	b := newBotsOn(t, guest.exec, port.ComputerFunctions, app.Agent{MCP: app.MCP{Client: client, OAuth: client}})
	b.wake(b.p)

	conn, err := b.app.CreateMCPServer(t.Context(), b.p, port.MCPServerInput{
		Name: "notes", Transport: port.MCPTransport{Kind: port.TransportStdio, Command: []string{"mcp-notes"}}, Auth: port.MCPAuth{Kind: port.AuthNone}, Enabled: true,
		Return: port.MCPReturnWeb,
	})
	if err != nil || conn.Server.State != port.MCPReady {
		t.Fatalf("CreateMCPServer = %+v, %v", conn.Server, err)
	}

	allowEveryCard(t, b)
	b.model.Script(model.Calls(model.Call("call-note", "mcp_notes_add_note", map[string]any{})), model.Text("Noted."))
	task := b.post("Add a note")
	waitEnded(t, b, task)

	if res, ok := lastResult(b.transcript(), "call-note"); !ok || res.Failed || !res.Untrusted {
		t.Errorf("the call's result is %+v, want an untrusted success", res)
	}

	guest.mu.Lock()
	defer guest.mu.Unlock()

	if len(guest.specs) != 2 || guest.running.Load() != 0 {
		t.Errorf("the guest ran %d commands, %d still running; want one for the connection and one for the call, both ended", len(guest.specs), guest.running.Load())
	}
}

// allowEveryCard allows each card b's bot raises until the test ends.
func allowEveryCard(t *testing.T, b *bots) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())

	var watch sync.WaitGroup
	t.Cleanup(func() { cancel(); watch.Wait() })

	watch.Go(func() {
		_ = b.app.WatchBot(ctx, b.p, port.BotCursor{Bot: b.bot.ID}, func(e port.Event) error {
			if e.Kind != port.KindApprovalRequested {
				return nil
			}

			var card port.ApprovalCard
			if err := json.Unmarshal(e.Payload, &card); err != nil {
				return err
			}

			return b.app.DecideApproval(ctx, b.p, card.ID, port.ApprovalDecision{Verdict: port.VerdictAllowOnce})
		})
	})
}

// waitEnded waits up to a minute for task to end.
func waitEnded(t *testing.T, b *bots, task port.TaskID) {
	t.Helper()

	for deadline := time.Now().Add(time.Minute); !b.status(task).State.Ended(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the task did not end: %+v", b.status(task))
		}
	}
}
