package app_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"golang.org/x/sync/errgroup"

	"gosuda.org/dalbang/internal/port"
)

// firstLanding starts a sign-in of p's to oauthInput, approved, and returns
// its server and the state and code its redirect carries, not yet landed.
func firstLanding(t *testing.T, r *rig, f *fakeMCP, p port.Principal) (port.MCPServerID, string, string) {
	t.Helper()

	conn, err := r.app.CreateMCPServer(t.Context(), p, oauthInput)
	if err != nil {
		t.Fatal(err)
	}

	state, code := f.approve(t, conn.SignInURL)

	return conn.Server.ID, state, code
}

func secretOf(s string) port.Secret { return port.NewSecret([]byte(s)) }

// wantReady fails the test unless finishing the sign-in left a Ready server.
func wantReady(t *testing.T, what string, server port.MCPServer, err error) {
	t.Helper()

	if err != nil || server.State != port.MCPReady {
		t.Errorf("%s = %+v, %v; want a Ready server", what, server, err)
	}
}

// wantWaiting fails the test unless p's one server still waits for its
// sign-in and the authorization server issued no token.
func wantWaiting(t *testing.T, r *rig, f *fakeMCP, p port.Principal) {
	t.Helper()

	servers, err := r.app.ListMCPServers(t.Context(), p)
	if err != nil || len(servers) != 1 || servers[0].State != port.MCPNeedsSignIn || len(f.secrets()) != 0 {
		t.Fatalf("the servers %+v, %v, %d tokens issued; want one server waiting for its sign-in and no exchange", servers, err, len(f.secrets()))
	}
}

// TestMCP_signInNeedsTheHandoffSecret: the owner's session and the state of
// the sign-in, which whoever started it knows, finish nothing without the
// handoff secret that only the browser the redirect reached was given: with
// none, or another, the code is not exchanged and the landing is spent, so
// the right secret finishes nothing afterwards either.
func TestMCP_signInNeedsTheHandoffSecret(t *testing.T) {
	for name, secret := range map[string]func(h port.MCPHandoff, code string) port.Secret{
		"no secret":      func(port.MCPHandoff, string) port.Secret { return port.Secret{} },
		"another secret": func(port.MCPHandoff, string) port.Secret { return secretOf(rand.Text()) },
		"the code":       func(_ port.MCPHandoff, code string) port.Secret { return secretOf(code) },
		"the state":      func(h port.MCPHandoff, _ string) port.Secret { return secretOf(h.State) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFakeMCP(searchTool)
				r, ada := mcpOwner(t, f)

				conn, err := r.app.CreateMCPServer(t.Context(), ada, oauthInput)
				if err != nil {
					t.Fatal(err)
				}

				h, code := returned(t, r.app, f, conn.SignInURL)

				_, err = r.app.FinishMCPSignIn(t.Context(), ada, port.MCPHandoff{State: h.State, Secret: secret(h, code)})
				wantCode(t, "the owner finishing without the handoff secret", err, port.CodeNotFound)
				wantWaiting(t, r, f, ada)

				_, err = r.app.FinishMCPSignIn(t.Context(), ada, h)
				wantCode(t, "the right handoff after a refused try", err, port.CodeNotFound)
			})
		})
	}
}

// TestMCP_aSignInThatHasNotLandedIsFinishedByNothing: before its redirect,
// the state is all anyone holds, the owner who started the sign-in included.
// A finish of it is not found and spends nothing: the redirect lands it
// afterwards, and its handoff finishes it.
func TestMCP_aSignInThatHasNotLandedIsFinishedByNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		_, state, code := firstLanding(t, r, f, ada)

		_, err := r.app.FinishMCPSignIn(t.Context(), ada, port.MCPHandoff{State: state, Secret: secretOf(code)})
		wantCode(t, "a finish before the redirect", err, port.CodeNotFound)

		h, _, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code))
		if err != nil {
			t.Fatalf("LandMCPSignIn after the refused finish: %v; want the sign-in still waiting for its redirect", err)
		}

		server, err := r.app.FinishMCPSignIn(t.Context(), ada, h)
		wantReady(t, "FinishMCPSignIn", server, err)
	})
}

// TestMCP_aRedirectLandsOnce: the second load of a redirect's address, with
// the same state and code, lands nothing and gives no handoff, while the
// handoff of the first load still finishes the sign-in.
func TestMCP_aRedirectLandsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		_, state, code := firstLanding(t, r, f, ada)

		first, _, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code))
		if err != nil || first.Secret.IsZero() {
			t.Fatalf("the first landing = %+v, %v; want a handoff", first, err)
		}

		second, ret, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code))
		wantCode(t, "the second landing", err, port.CodeNotFound)

		if !second.Secret.IsZero() || second.State != "" || ret != "" {
			t.Errorf("the second landing gave %+v, %q; want nothing", second, ret)
		}

		server, err := r.app.FinishMCPSignIn(t.Context(), ada, first)
		wantReady(t, "FinishMCPSignIn with the first handoff", server, err)
	})
}

// TestMCP_landingRefusesWhatNoSignInSends: a redirect with no state, or with
// a code that is empty or longer than 4 KiB, is invalid before anything is
// taken, so the sign-in still lands with the real code.
func TestMCP_landingRefusesWhatNoSignInSends(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		_, state, code := firstLanding(t, r, f, ada)

		for what, in := range map[string][2]string{
			"no state":          {"", code},
			"no code":           {state, ""},
			"an over-long code": {state, strings.Repeat("c", 4<<10+1)},
		} {
			_, _, err := r.app.LandMCPSignIn(t.Context(), in[0], secretOf(in[1]))
			wantCode(t, what, err, port.CodeInvalid)
		}

		if _, _, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code)); err != nil {
			t.Errorf("LandMCPSignIn after the invalid ones: %v; want the sign-in still waiting for its redirect", err)
		}
	})
}

// TestMCP_aServerParksOneLanding: of two sign-ins of one server that landed,
// the newest parks the code, and only its handoff finishes.
func TestMCP_aServerParksOneLanding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		id, state, code := firstLanding(t, r, f, ada)

		older, _, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code))
		if err != nil {
			t.Fatal(err)
		}

		conn, err := r.app.ConnectMCPServer(t.Context(), ada, id, port.MCPReturnWeb)
		if err != nil {
			t.Fatal(err)
		}

		newer, _ := returned(t, r.app, f, conn.SignInURL)

		_, err = r.app.FinishMCPSignIn(t.Context(), ada, older)
		wantCode(t, "the older landing of a server", err, port.CodeNotFound)

		server, err := r.app.FinishMCPSignIn(t.Context(), ada, newer)
		wantReady(t, "FinishMCPSignIn with the newest handoff", server, err)
	})
}

// TestMCP_landingParksTheCodeSealed: storage holds the code only sealed to
// its owner, and the handoff secret only as its hash.
func TestMCP_landingParksTheCodeSealed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		_, state, code := firstLanding(t, r, f, ada)

		h, _, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code))
		if err != nil {
			t.Fatal(err)
		}

		landing, err := parked(t, r, state)
		if err != nil {
			t.Fatal(err)
		}

		secret := reveal(h.Secret)

		if landing.Code.Validate() != nil || landing.Handoff != sha256.Sum256([]byte(secret)) {
			t.Errorf("the parked landing holds a code that is not sealed, or a hash that is not the secret's")
		}

		for _, kept := range [][]byte{landing.Code, landing.Verifier, landing.Handoff[:]} {
			for _, plain := range []string{code, secret} {
				if bytes.Contains(kept, []byte(plain)) {
					t.Errorf("the parked landing holds %q in the clear", plain)
				}
			}
		}
	})
}

// TestMCP_aClientRegisteredAtTheRedirectIsKept: a sign-in that starts again
// at the redirect address its client was registered with signs in with that
// client, where one that starts after the address moved registers a new one.
func TestMCP_aClientRegisteredAtTheRedirectIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		id, _, _ := firstLanding(t, r, f, ada)

		if _, err := r.app.ConnectMCPServer(t.Context(), ada, id, port.MCPReturnWeb); err != nil {
			t.Fatal(err)
		}

		f.mu.Lock()
		defer f.mu.Unlock()

		if f.clients != 1 {
			t.Errorf("%d clients registered for two sign-ins at one redirect address, want one", f.clients)
		}
	})
}

// TestMCP_signInRemembersItsReturn: the return a sign-in started with comes
// back with its landing, whichever use case started it.
func TestMCP_signInRemembersItsReturn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)

		for _, ret := range []port.MCPReturn{port.MCPReturnApp, port.MCPReturnWeb} {
			in := oauthInput
			in.Name, in.Return = port.MCPServerName("via"+string(ret)), ret

			conn, err := r.app.CreateMCPServer(t.Context(), ada, in)
			if err != nil {
				t.Fatal(err)
			}

			state, code := f.approve(t, conn.SignInURL)

			if _, got, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code)); err != nil || got != ret {
				t.Errorf("a sign-in started for %q lands as %q, %v", ret, got, err)
			}

			conn, err = r.app.ConnectMCPServer(t.Context(), ada, conn.Server.ID, ret)
			if err != nil {
				t.Fatal(err)
			}

			state, code = f.approve(t, conn.SignInURL)

			if _, got, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code)); err != nil || got != ret {
				t.Errorf("a connection started for %q lands as %q, %v", ret, got, err)
			}
		}
	})
}

// TestMCP_aReturnThatIsNoneOfWebAndAppIsInvalid: each use case that starts a
// sign-in refuses a return that is none of web and app, and starts and stores
// nothing.
func TestMCP_aReturnThatIsNoneOfWebAndAppIsInvalid(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		id := signedIn(t, r.app, f, ada).ID

		for _, ret := range []port.MCPReturn{"", "email"} {
			in := oauthInput
			in.Name, in.Return = "other", ret

			_, create := r.app.CreateMCPServer(t.Context(), ada, in)
			_, update := r.app.UpdateMCPServer(t.Context(), ada, id, in)
			_, connect := r.app.ConnectMCPServer(t.Context(), ada, id, ret)

			for use, err := range map[string]error{"create": create, "update": update, "connect": connect} {
				var invalid *port.InvalidError
				if !errors.As(err, &invalid) || invalid.Field != "return_to" {
					t.Errorf("%s with the return %q: %v, want an invalid return_to", use, ret, err)
				}
			}
		}

		if servers, err := r.app.ListMCPServers(t.Context(), ada); err != nil || len(servers) != 1 {
			t.Errorf("ada lists %d servers, %v; want the one she signed in to", len(servers), err)
		}
	})
}

// TestMCP_aLandingAndAFinishUseUpOnceAmongMany: of many redirects with one
// state at once, one lands; of many finishes with one handoff at once, one
// exchanges the code, whatever the order they run in.
func TestMCP_aLandingAndAFinishUseUpOnceAmongMany(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		r, ada := mcpOwner(t, f)
		_, state, code := firstLanding(t, r, f, ada)

		const tries = 8

		var (
			landed   atomic.Int32
			finished atomic.Int32
			handoffs = make(chan port.MCPHandoff, tries)
			group    errgroup.Group
		)

		group.SetLimit(tries)

		for range tries {
			group.Go(func() error {
				if h, _, err := r.app.LandMCPSignIn(t.Context(), state, secretOf(code)); err == nil {
					landed.Add(1)
					handoffs <- h
				}

				return nil
			})
		}

		_ = group.Wait()

		if landed.Load() != 1 {
			t.Fatalf("%d redirects of one state landed, want one", landed.Load())
		}

		h := <-handoffs

		for range tries {
			group.Go(func() error {
				if _, err := r.app.FinishMCPSignIn(t.Context(), ada, h); err == nil {
					finished.Add(1)
				}

				return nil
			})
		}

		_ = group.Wait()

		if finished.Load() != 1 || len(f.secrets()) != 2 {
			t.Errorf("%d finishes of one handoff succeeded and %d tokens were issued, want one finish and one pair of tokens", finished.Load(), len(f.secrets()))
		}
	})
}
