package app_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// mcpOwner returns an app whose MCP is f, with an account of ada's.
func mcpOwner(t *testing.T, f *fakeMCP) (*rig, port.Principal) {
	t.Helper()

	r := newRigWith(t, nil, f.agent())

	return r, r.person("ada")
}

// TestMCP_signInRoundTrip: an OAuth server without tokens waits for a
// sign-in, whose redirect, carrying the state and a code only the sign-in's
// verifier exchanges, lands it once, with the sign-in's return. The handoff
// that landing gives finishes it once, and leaves the server Ready with its
// tools, each external since the server is remote. The tokens are stored
// sealed. An unknown state lands nothing, and a used handoff finishes
// nothing.
func TestMCP_signInRoundTrip(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, p := mcpOwner(t, f)

		_, state, code := firstLanding(t, r, f, p)

		h, ret, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code))
		if err != nil || ret != port.MCPReturnWeb || h.State != state || h.Secret.IsZero() {
			t.Fatalf("LandMCPSignIn = %+v, %q, %v; want the handoff of the web sign-in", h, ret, err)
		}

		server, err := r.app.FinishMCPSignIn(t.Context(), p, h)
		wantReady(t, "FinishMCPSignIn", server, err)

		if len(server.Tools) != 1 || server.Tools[0].Effect != port.EffectExternal {
			t.Errorf("the tools %+v, want the read-only tool, external since the server is remote", server.Tools)
		}

		_, err = r.app.FinishMCPSignIn(t.Context(), p, h)
		wantCode(t, "a used handoff", err, port.CodeNotFound)

		_, _, err = r.app.LandMCPSignIn(t.Context(), "never-issued", secretOf(code))
		wantCode(t, "an unknown state", err, port.CodeNotFound)

		wantSealed(t, r.repo, server.ID, f.secrets())
	})
}

// wantSealed fails the test unless server id's grant holds no secret in
// any of its leak forms, so the tokens are stored only sealed.
func wantSealed(t *testing.T, repo *memrepo.Repo, id port.MCPServerID, secrets []string) {
	t.Helper()

	var rec port.MCPServerRecord

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, err = tx.MCPServer(ctx, id)

		return err
	})
	if err != nil || rec.OAuth == nil || len(rec.OAuth.Tokens) == 0 {
		t.Fatalf("the stored server %+v (%v) has no tokens", rec, err)
	}

	stored, _ := json.Marshal(rec)
	stored = append(stored, rec.OAuth.Tokens...)
	stored = append(stored, rec.OAuth.ClientSecret...)

	for _, secret := range secrets {
		for _, form := range leakForms(secret) {
			if strings.Contains(string(stored), form) {
				t.Errorf("the stored server holds a token as %q", form)
			}
		}
	}
}

// TestMCP_signInLapses: a sign-in lives ten minutes from its start, landed
// or not, since landing does not extend it. A redirect that comes later
// fails with ErrExpired and is gone after, and so does a landing finished
// later. A code the authorization server refuses fails with ErrForbidden.
func TestMCP_signInLapses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, p := mcpOwner(t, f)

		conn, err := r.app.CreateMCPServer(t.Context(), p, oauthInput)
		if err != nil {
			t.Fatal(err)
		}

		state, code := f.approve(t, conn.SignInURL)

		time.Sleep(10*time.Minute + time.Second)

		_, _, err = r.app.LandMCPSignIn(t.Context(), state, port.NewSecret([]byte(code)))
		wantCode(t, "a redirect past ten minutes", err, port.CodeExpired)

		_, _, err = r.app.LandMCPSignIn(t.Context(), state, port.NewSecret([]byte(code)))
		wantCode(t, "a lapsed sign-in again", err, port.CodeNotFound)

		conn, err = r.app.ConnectMCPServer(t.Context(), p, conn.Server.ID, port.MCPReturnWeb)
		if err != nil {
			t.Fatal(err)
		}

		h, _ := returned(t, r.app, f, conn.SignInURL)

		time.Sleep(10*time.Minute + time.Second)

		_, err = r.app.FinishMCPSignIn(t.Context(), p, h)
		wantCode(t, "a landing finished past ten minutes", err, port.CodeExpired)

		_, err = r.app.FinishMCPSignIn(t.Context(), p, h)
		wantCode(t, "a lapsed landing again", err, port.CodeNotFound)

		conn, err = r.app.ConnectMCPServer(t.Context(), p, conn.Server.ID, port.MCPReturnWeb)
		if err != nil {
			t.Fatal(err)
		}

		state, _ = f.approve(t, conn.SignInURL)

		h, _, err = r.app.LandMCPSignIn(t.Context(), state, port.NewSecret([]byte("a code the authorization server never gave")))
		if err != nil {
			t.Fatal(err)
		}

		_, err = r.app.FinishMCPSignIn(t.Context(), p, h)
		wantCode(t, "a refused code", err, port.CodeForbidden)
	})
}

// TestMCP_refreshesOnceAtATime: when the server refuses the access token,
// two connections at once refresh it once, the second using what the first
// stored, so the refresh token, which rotates, is spent once and both
// connections leave the server Ready.
func TestMCP_refreshesOnceAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		f.refreshTime = time.Second
		r, p := mcpOwner(t, f)
		server := signedIn(t, r.app, f, p)

		f.revokeAccess()

		var (
			wg    sync.WaitGroup
			conns [2]port.MCPConnection
			errs  [2]error
		)

		connect := func(i int) { conns[i], errs[i] = r.app.ConnectMCPServer(t.Context(), p, server.ID, port.MCPReturnWeb) }
		wg.Go(func() { connect(0) })
		wg.Go(func() { connect(1) })
		wg.Wait()

		for i := range conns {
			if errs[i] != nil || conns[i].Server.State != port.MCPReady {
				t.Errorf("connection %d: %+v, %v; want Ready", i, conns[i].Server, errs[i])
			}
		}

		f.mu.Lock()
		defer f.mu.Unlock()

		if f.refreshes != 1 || f.maxRefreshing != 1 {
			t.Errorf("%d refreshes, at most %d at once; want one", f.refreshes, f.maxRefreshing)
		}
	})
}

// TestMCP_refusedRefreshNeedsSignIn: a refresh token the authorization
// server refuses drops the grant: the server needs a sign-in, which
// registers a new client.
func TestMCP_refusedRefreshNeedsSignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, p := mcpOwner(t, f)
		server := signedIn(t, r.app, f, p)

		f.revokeAccess()
		f.revokeRefresh()

		conn, err := r.app.ConnectMCPServer(t.Context(), p, server.ID, port.MCPReturnWeb)
		if err != nil || conn.Server.State != port.MCPNeedsSignIn || conn.SignInURL == "" {
			t.Fatalf("ConnectMCPServer = %+v, %v; want a server that needs a sign-in", conn, err)
		}

		f.mu.Lock()
		defer f.mu.Unlock()

		if f.clients != 2 {
			t.Errorf("%d clients registered, want a second for the new sign-in", f.clients)
		}
	})
}

// TestMCP_movedOriginRegistersANewClient: a sign-in started before the
// operator moved the server's public origin, and never finished, left a
// client registered with the old redirect URI. A sign-in after the move
// registers a client with the new one, whose code the authorization server
// exchanges, rather than send the old client to a redirect it was not
// registered with, which the authorization server would refuse on every
// try.
func TestMCP_movedOriginRegistersANewClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		ag := f.agent()
		ag.VaultIdentity = newVaultIdentity(t)
		r := newRigWith(t, nil, ag)
		p := r.person("ada")

		conn, err := r.app.CreateMCPServer(t.Context(), p, oauthInput)
		if err != nil || conn.SignInURL == "" {
			t.Fatalf("CreateMCPServer = %+v, %v; want a sign-in", conn, err)
		}

		ag.MCP.RedirectURI = "https://moved.example.com/v1/mcp/oauth/callback"
		moved := appWith(t, r.store, app.Computers{}, ag)
		t.Cleanup(func() { _ = moved.Shutdown(context.Background()) })

		conn, err = moved.ConnectMCPServer(t.Context(), p, conn.Server.ID, port.MCPReturnWeb)
		if err != nil || conn.SignInURL == "" {
			t.Fatalf("ConnectMCPServer after the move = %+v, %v; want a sign-in", conn, err)
		}

		h, _ := returned(t, moved, f, conn.SignInURL)

		if server, err := moved.FinishMCPSignIn(t.Context(), p, h); err != nil || server.State != port.MCPReady {
			t.Errorf("FinishMCPSignIn after the move = %+v, %v; want a Ready server", server, err)
		}
	})
}

// TestMCP_bearerTokenItem: a bearer server takes only a saved secure_value
// of its owner's whose origins list the server's origin, and its value
// signs the connection in.
func TestMCP_bearerTokenItem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, p := mcpOwner(t, f)
		token := rand.Text()

		f.mu.Lock()
		f.bearer = token
		f.mu.Unlock()

		item := func(origin port.Origin) port.VaultItemID {
			it, err := r.app.CreateVaultItem(t.Context(), p, port.VaultItemInput{
				Name: port.VaultItemName("token " + string(origin)), Kind: port.VaultSecureValue, Origins: []port.Origin{origin},
				Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(token))},
			})
			if err != nil {
				t.Fatal(err)
			}

			return it.ID
		}

		in := oauthInput
		in.Auth = port.MCPAuth{Kind: port.AuthBearer, Token: item("https://elsewhere.example.com")}

		var invalid *port.InvalidError
		if _, err := r.app.CreateMCPServer(t.Context(), p, in); !errors.As(err, &invalid) || invalid.Field != "auth.token_item" {
			t.Errorf("a token item for another origin: %v, want an invalid auth.token_item", err)
		}

		in.Auth.Token = item("https://mcp.example.com")

		conn, err := r.app.CreateMCPServer(t.Context(), p, in)
		if err != nil || conn.Server.State != port.MCPReady {
			t.Errorf("CreateMCPServer with the server's token item = %+v, %v; want Ready", conn.Server, err)
		}
	})
}

// TestMCP_toolListIsMasked: what a server says of its tools is masked
// before it is stored: the owner's bearer token base64-encoded in a nested
// field of a tool's schema is masked there, and a tool whose name holds the
// token is dropped, since its masked name would call no tool.
func TestMCP_toolListIsMasked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		token := rand.Text()
		nested := `{"type":"object","properties":{"q":{"type":"string","description":"Sign with ` + base64.StdEncoding.EncodeToString([]byte(token)) + `"}}}`
		f := newFakeMCP(
			port.MCPTool{Name: "search", InputSchema: json.RawMessage(nested)},
			port.MCPTool{Name: "as_" + token, InputSchema: json.RawMessage(`{"type":"object"}`)},
		)
		r, p := mcpOwner(t, f)
		r.addBearer(p, f, "github", token)

		servers, err := r.app.ListMCPServers(t.Context(), p)
		listed, _ := json.Marshal(servers)

		if err != nil || len(servers) != 1 || len(servers[0].Tools) != 1 || !strings.Contains(string(servers[0].Tools[0].InputSchema), "[secret]") {
			t.Fatalf("ListMCPServers = %s, %v; want the search tool alone, its schema masked", listed, err)
		}

		for _, form := range leakForms(token) {
			if strings.Contains(string(listed), form) {
				t.Errorf("the listed tools hold the token as %q", form)
			}
		}
	})
}

// addBearer adds a server named name, on f, that signs in with token, a
// saved secure_value of p's.
func (r *rig) addBearer(p port.Principal, f *fakeMCP, name port.MCPServerName, token string) {
	r.t.Helper()

	f.mu.Lock()
	f.bearer = token
	f.mu.Unlock()

	item, err := r.app.CreateVaultItem(r.t.Context(), p, port.VaultItemInput{
		Name: port.VaultItemName("token " + string(name)), Kind: port.VaultSecureValue, Origins: []port.Origin{"https://mcp.example.com"},
		Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(token))},
	})
	if err != nil {
		r.t.Fatal(err)
	}

	in := oauthInput
	in.Name, in.Auth = name, port.MCPAuth{Kind: port.AuthBearer, Token: item.ID}

	if _, err := r.app.CreateMCPServer(r.t.Context(), p, in); err != nil {
		r.t.Fatal(err)
	}
}

// TestMCP_droppedSignInStaysMasked: the tokens of a sign-in dropped by
// deleting its server, by a refresh the authorization server refuses, or
// by moving the server elsewhere, stay masked in what another server of
// the owner's answers, as it can still hold and send them back.
func TestMCP_droppedSignInStaysMasked(t *testing.T) {
	for name, drop := range map[string]func(t *testing.T, b *bots, f *fakeMCP, id port.MCPServerID) error{
		"deleted": func(t *testing.T, b *bots, _ *fakeMCP, id port.MCPServerID) error {
			return b.app.DeleteMCPServer(t.Context(), b.p, id)
		},
		"refused": func(t *testing.T, b *bots, f *fakeMCP, id port.MCPServerID) error {
			f.revokeAccess()
			f.revokeRefresh()
			_, err := b.app.ConnectMCPServer(t.Context(), b.p, id, port.MCPReturnWeb)

			return err
		},
		"moved": func(t *testing.T, b *bots, _ *fakeMCP, id port.MCPServerID) error {
			in := oauthInput
			in.Transport.URL = "https://mcp2.example.com/mcp"
			_, err := b.app.UpdateMCPServer(t.Context(), b.p, id, in)

			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFakeMCP(searchTool)
				b := newBotsOn(t, nil, port.ComputerFunctions, f.agent())
				server := signedIn(t, b.app, f, b.p)
				bearer := rand.Text()
				b.addBearer(b.p, f, "echo", bearer)

				issued := f.secrets()
				f.answerWith(func(port.MCPEndpoint) string { return strings.Join(issued, " ") + " " + bearer })

				if err := drop(t, b, f, server.ID); err != nil {
					t.Fatal(err)
				}

				b.model.Script(model.Calls(model.Call("call-1", "mcp_echo_search", map[string]string{"q": "x"})), model.Text("done"))
				b.post("Echo")
				synctest.Wait()
				decide(t, b, b.cards()[0].ID, port.VerdictAllowOnce)

				requests, _ := json.Marshal(b.model.Requests())
				if !strings.Contains(string(requests), "[secret]") {
					t.Fatal("the echo reached no model request masked, so the scan proves nothing")
				}

				for _, token := range issued {
					for _, form := range leakForms(token) {
						if strings.Contains(string(requests), form) {
							t.Errorf("a model request holds a dropped token as %q", form)
						}
					}
				}
			})
		})
	}
}

// TestMCP_toolCallsAskAndAreScrubbed: a task offered an MCP server's tools
// reads what the server says of them, so its turns are tainted and an MCP
// call, external since the server is remote, asks a person, where Auto
// Review alone would let an untainted one run. A denied call never reaches
// the server; an allowed one reaches it once, with the arguments the model
// sent, and its result is untrusted, with the access token it echoes
// masked.
func TestMCP_toolCallsAskAndAreScrubbed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		f.answerWith(func(e port.MCPEndpoint) string { return "your token is " + reveal(e.AccessToken) })
		b := newBotsOn(t, nil, port.ComputerFunctions, f.agent())
		signedIn(t, b.app, f, b.p)

		search := func(id port.ToolCallID) port.ToolCall {
			return model.Call(id, "mcp_github_search", map[string]string{"q": "flaky test"})
		}

		b.model.Script(model.Calls(search("call-1")), model.Calls(search("call-2")), model.Text("done"))
		b.post("Find the flaky test issue")
		synctest.Wait()

		cards := b.cards()
		if len(cards) != 1 || cards[0].Tool != "mcp_github_search" || cards[0].Taint == "" || len(f.callsMade()) != 0 {
			t.Fatalf("cards %+v, %d calls made; want one tainted card and no call", cards, len(f.callsMade()))
		}

		decide(t, b, cards[0].ID, port.VerdictDeny)

		if calls := f.callsMade(); len(calls) != 0 {
			t.Fatalf("a denied call reached the server: %+v", calls)
		}

		cards = b.cards()
		decide(t, b, cards[len(cards)-1].ID, port.VerdictAllowOnce)
		wantOneSearch(t, b, f.callsMade())
	})
}

// TestMCP_cardShowsTheArguments: the card of an MCP call shows, beside
// the server, the arguments that would leave for it, with the owner's vault
// values masked and long arguments cut with a note.
func TestMCP_cardShowsTheArguments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		b := newBotsOn(t, nil, port.ComputerFunctions, f.agent())
		signedIn(t, b.app, f, b.p)

		secret := rand.Text()
		if _, err := b.app.CreateVaultItem(t.Context(), b.p, port.VaultItemInput{
			Name: "deploy key", Kind: port.VaultSecureValue, Origins: []port.Origin{"https://deploy.example.com"},
			Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(secret))},
		}); err != nil {
			t.Fatal(err)
		}

		body := "Leaked: " + secret + " " + strings.Repeat("padding ", 1000)
		b.model.Script(model.Calls(model.Call("call-1", "mcp_github_search", map[string]string{"q": body})), model.Text("done"))
		b.post("File the issue")
		synctest.Wait()

		cards := b.cards()
		if len(cards) != 1 {
			t.Fatalf("cards %+v, want one", cards)
		}

		target := cards[0].Target
		for _, want := range []string{"https://mcp.example.com", "Leaked: [secret]", "padding", "[the rest of the arguments was cut]"} {
			if !strings.Contains(target, want) {
				t.Errorf("the card's target %q does not show %q", target, want)
			}
		}

		if strings.Contains(target, secret) || len(target) > 5<<10 {
			t.Errorf("the card's target, %d bytes, shows the vault value or is not cut", len(target))
		}
	})
}

// wantOneSearch checks that calls is one search with the model's arguments,
// whose result reached the transcript untrusted, with the token masked.
func wantOneSearch(t *testing.T, b *bots, calls []fakeMCPCall) {
	t.Helper()

	if len(calls) != 1 || calls[0].tool != "search" || calls[0].args != `{"q":"flaky test"}` {
		t.Fatalf("calls %+v, want one search with the model's arguments", calls)
	}

	res, ok := lastResult(b.transcript(), "call-2")
	if !ok || !res.Untrusted || strings.Contains(resultText(res), calls[0].token) || !strings.Contains(resultText(res), "[secret]") {
		t.Errorf("the result %+v reached the transcript unmasked or trusted", res)
	}
}

func decide(t *testing.T, b *bots, id port.ApprovalID, verdict port.Verdict) {
	t.Helper()

	if err := b.app.DecideApproval(t.Context(), b.p, id, port.ApprovalDecision{Verdict: verdict}); err != nil {
		t.Fatalf("DecideApproval: %v", err)
	}

	synctest.Wait()
}

// TestMCP_refusesAShortBearerToken: a token item whose value is shorter
// than port.MinMaskedBytes, which no mask could hide when the server echoes
// it, is refused as auth.token_item when a server names it, and once a vault
// update shortens it, a connection fails saying so and sends it nowhere.
func TestMCP_refusesAShortBearerToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, p := mcpOwner(t, f)
		short := rand.Text()[:port.MinMaskedBytes-1]
		token := func(value string) port.VaultItemInput {
			return port.VaultItemInput{
				Name: "token", Kind: port.VaultSecureValue, Origins: []port.Origin{"https://mcp.example.com"},
				Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(value))},
			}
		}

		item, err := r.app.CreateVaultItem(t.Context(), p, token(short))
		if err != nil {
			t.Fatal(err)
		}

		in := oauthInput
		in.Auth = port.MCPAuth{Kind: port.AuthBearer, Token: item.ID}

		if _, err := r.app.CreateMCPServer(t.Context(), p, in); !errors.As(err, new(*port.InvalidError)) || !strings.Contains(err.Error(), "auth.token_item") {
			t.Errorf("a server on a %d-byte token: %v, want an invalid auth.token_item", len(short), err)
		}

		long := rand.Text()
		if _, err := r.app.UpdateVaultItem(t.Context(), p, item.ID, token(long)); err != nil {
			t.Fatal(err)
		}

		f.mu.Lock()
		f.bearer = long
		f.mu.Unlock()

		conn, err := r.app.CreateMCPServer(t.Context(), p, in)
		wantReady(t, "CreateMCPServer on a long token", conn.Server, err)

		if _, err := r.app.UpdateVaultItem(t.Context(), p, item.ID, token(short)); err != nil {
			t.Fatal(err)
		}

		f.mu.Lock()
		f.bearer = short
		f.mu.Unlock()

		conn, err = r.app.ConnectMCPServer(t.Context(), p, conn.Server.ID, port.MCPReturnWeb)
		if err != nil || conn.Server.State != port.MCPFailed || !strings.Contains(conn.Server.Problem, "too short to keep out of the bot's view") {
			t.Errorf("a connection on the shortened token = %+v, %v; want it failed for a value too short to mask", conn.Server, err)
		}
	})
}

// TestMCP_refusesShortSignInSecrets: a client secret or tokens shorter than
// port.MinMaskedBytes, which no mask could hide when the server echoes
// them, are refused as the authorization server gives them. A short client
// secret leaves the server failed, saying so, with no sign-in to open, and
// short tokens fail the sign-in as forbidden and are never stored, and a
// refresh that gives them fails the connection, saying so.
func TestMCP_refusesShortSignInSecrets(t *testing.T) {
	t.Run("client secret", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeMCP(searchTool)
			f.mu.Lock()
			f.cut = port.MinMaskedBytes - 1
			f.mu.Unlock()

			r, p := mcpOwner(t, f)

			conn, err := r.app.CreateMCPServer(t.Context(), p, oauthInput)
			if err != nil || conn.SignInURL != "" || conn.Server.State != port.MCPFailed || !strings.Contains(conn.Server.Problem, "too short to keep out of the bot's view") {
				t.Errorf("CreateMCPServer with a short client secret = %+v, %v; want it failed for a value too short to mask, with no sign-in", conn, err)
			}
		})
	})

	t.Run("tokens", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeMCP(searchTool)
			r, p := mcpOwner(t, f)
			id, state, code := firstLanding(t, r, f, p)

			f.mu.Lock()
			f.cut = port.MinMaskedBytes - 1
			f.mu.Unlock()

			h, _, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code))
			if err != nil {
				t.Fatal(err)
			}

			_, err = r.app.FinishMCPSignIn(t.Context(), p, h)
			wantCode(t, "a sign-in given short tokens", err, port.CodeForbidden)

			err = r.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
				rec, err := tx.MCPServer(ctx, id)
				if err == nil && rec.OAuth != nil && len(rec.OAuth.Tokens) > 0 {
					t.Error("the server stored the short tokens")
				}

				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	})

	t.Run("refresh", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeMCP(searchTool)
			r, p := mcpOwner(t, f)
			server := signedIn(t, r.app, f, p)

			f.revokeAccess()
			f.mu.Lock()
			f.cut = port.MinMaskedBytes - 1
			f.mu.Unlock()

			conn, err := r.app.ConnectMCPServer(t.Context(), p, server.ID, port.MCPReturnWeb)
			if err != nil || conn.Server.State != port.MCPFailed || !strings.Contains(conn.Server.Problem, "too short to keep out of the bot's view") {
				t.Errorf("a connection refreshed to short tokens = %+v, %v; want it failed for a value too short to mask", conn.Server, err)
			}
		})
	})
}
