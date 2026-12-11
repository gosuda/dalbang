package app_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sync/errgroup"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

const appRedirect port.AppRedirect = "http://127.0.0.1:51234/oauth/callback"

// challengeOf is the S256 challenge of verifier as RFC 7636 section 4.2
// defines it, written apart from port.CodeVerifier.Challenge.
func challengeOf(verifier string) port.CodeChallenge {
	sum := sha256.Sum256([]byte(verifier))

	return port.CodeChallenge(base64.RawURLEncoding.EncodeToString(sum[:]))
}

// approved has ada approve an app sign-in on a fresh app and returns the
// app, the code and the verifier the app kept.
func approved(t *testing.T) (*app.App, port.Principal, string, string) {
	t.Helper()

	a, _, p, code, verifier := approvedOn(t)

	return a, p, code, verifier
}

// approvedOn is approved that also returns the app's storage.
func approvedOn(t *testing.T) (*app.App, *memrepo.Repo, port.Principal, string, string) {
	t.Helper()

	a, repo := newApp(t)
	_, admin := setUp(t, a)
	p := authenticate(t, a, admin.AccessToken)
	verifier := rand.Text() + rand.Text()

	code, err := a.AuthorizeApp(t.Context(), p, port.AppAuthorization{Redirect: appRedirect, Challenge: challengeOf(verifier)})
	if err != nil {
		t.Fatalf("AuthorizeApp: %v", err)
	}

	return a, repo, p, code, verifier
}

func exchange(t *testing.T, a *app.App, code, verifier string) (port.Session, error) {
	return exchangeTo(t, a, port.AppCodeExchange{Code: code, Verifier: port.CodeVerifier(verifier), Redirect: appRedirect})
}

func exchangeTo(t *testing.T, a *app.App, ex port.AppCodeExchange) (port.Session, error) {
	return a.ExchangeAppCode(t.Context(), ex)
}

// TestExchangeAppCode_signsTheAppIn: the code, its verifier and its
// redirect give a session of the approving account, logged as started.
func TestExchangeAppCode_signsTheAppIn(t *testing.T) {
	a, p, code, verifier := approved(t)

	sess, err := exchange(t, a, code, verifier)
	if err != nil {
		t.Fatalf("ExchangeAppCode: %v", err)
	}

	if got := authenticate(t, a, sess.AccessToken); got.Account.ID != p.Account.ID || got.SessionID == p.SessionID {
		t.Errorf("the app's session is %+v, want a new session of %s", got, p.Account.ID)
	}

	if len(code) < 26 {
		t.Errorf("the code %q carries fewer than 128 random bits", code)
	}
}

// TestExchangeAppCode_anyAttemptSpendsTheCode: a wrong verifier or
// redirect fails as an unknown or spent code does, and spends the code, so
// the right verifier after it fails too.
func TestExchangeAppCode_anyAttemptSpendsTheCode(t *testing.T) {
	cases := map[string]func(code, verifier string) (string, string, port.AppRedirect){
		"wrong verifier": func(code, _ string) (string, string, port.AppRedirect) {
			return code, rand.Text() + rand.Text(), appRedirect
		},
		"wrong redirect": func(code, verifier string) (string, string, port.AppRedirect) {
			return code, verifier, port.AppSchemeRedirect
		},
		"other loopback port": func(code, verifier string) (string, string, port.AppRedirect) {
			return code, verifier, "http://127.0.0.1:51235/oauth/callback"
		},
	}

	for name, attempt := range cases {
		t.Run(name, func(t *testing.T) {
			a, _, code, verifier := approved(t)
			c, v, r := attempt(code, verifier)

			_, err := exchangeTo(t, a, port.AppCodeExchange{Code: c, Verifier: port.CodeVerifier(v), Redirect: r})
			wantCode(t, name, err, port.CodeUnauthenticated)

			_, err = exchange(t, a, code, verifier)
			wantCode(t, "the right exchange after "+name, err, port.CodeUnauthenticated)
		})
	}

	for name, ex := range map[string]func(code, verifier string) port.AppCodeExchange{
		"malformed verifier": func(code, _ string) port.AppCodeExchange {
			return port.AppCodeExchange{Code: code, Verifier: "abc", Redirect: appRedirect}
		},
		"malformed redirect": func(code, verifier string) port.AppCodeExchange {
			return port.AppCodeExchange{Code: code, Verifier: port.CodeVerifier(verifier), Redirect: "dalbang://x"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, _, code, verifier := approved(t)

			_, err := exchangeTo(t, a, ex(code, verifier))
			wantCode(t, name, err, port.CodeInvalid)

			_, err = exchange(t, a, code, verifier)
			wantCode(t, "the right exchange after a "+name, err, port.CodeUnauthenticated)
		})
	}

	a, _, code, verifier := approved(t)

	_, err := exchange(t, a, rand.Text(), verifier)
	wantCode(t, "an unknown code", err, port.CodeUnauthenticated)

	if _, err := exchange(t, a, code, verifier); err != nil {
		t.Fatalf("the code after an unknown one was tried: %v", err)
	}

	_, err = exchange(t, a, code, verifier)
	wantCode(t, "a spent code", err, port.CodeUnauthenticated)
}

// TestAuthorizeApp_capsTheCodesWaiting: an account gets at most
// MaxAppCodes codes waiting for their exchange; once they lapse they are
// deleted, and it gets new ones.
func TestAuthorizeApp_capsTheCodesWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, repo, p, _, _ := approvedOn(t)
		req := port.AppAuthorization{Redirect: appRedirect, Challenge: challengeOf(rand.Text() + rand.Text())}

		for range port.MaxAppCodes - 1 {
			if _, err := a.AuthorizeApp(t.Context(), p, req); err != nil {
				t.Fatalf("AuthorizeApp: %v", err)
			}
		}

		_, err := a.AuthorizeApp(t.Context(), p, req)
		wantCode(t, "a code past the cap", err, port.CodeRateLimited)

		time.Sleep(port.AppCodeLifetime)

		if _, err := a.AuthorizeApp(t.Context(), p, req); err != nil {
			t.Fatalf("AuthorizeApp once the codes lapsed: %v", err)
		}

		var stored int

		err = repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			stored, err = tx.CountAppCodes(ctx, p.Account.ID)

			return err
		})
		if err != nil || stored != 1 {
			t.Errorf("storage keeps %d codes (%v), want the new one alone", stored, err)
		}
	})
}

// TestExchangeAppCode_lapses: a code lapses five minutes after it was
// made, and the lapsed exchange spends it too.
func TestExchangeAppCode_lapses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, _, code, verifier := approved(t)

		time.Sleep(port.AppCodeLifetime)

		_, err := exchange(t, a, code, verifier)
		wantCode(t, "a lapsed code", err, port.CodeExpired)

		_, err = exchange(t, a, code, verifier)
		wantCode(t, "a lapsed code again", err, port.CodeUnauthenticated)
	})

	synctest.Test(t, func(t *testing.T) {
		a, _, code, verifier := approved(t)

		time.Sleep(port.AppCodeLifetime - time.Second)

		if _, err := exchange(t, a, code, verifier); err != nil {
			t.Errorf("a code a second before it lapses: %v", err)
		}
	})
}

// TestExchangeAppCode_oneSessionPerCode: of many exchanges of one code at
// once, one starts a session and logs session.started.
func TestExchangeAppCode_oneSessionPerCode(t *testing.T) {
	a, repo, _, code, verifier := approvedOn(t)
	before := countKind(storedEvents(t, repo), port.KindSessionStarted)

	const tries = 16

	var (
		g    errgroup.Group
		wins atomic.Int32
	)

	g.SetLimit(tries)

	for range tries {
		g.Go(func() error {
			if _, err := exchange(t, a, code, verifier); err == nil {
				wins.Add(1)
			}

			return nil
		})
	}

	_ = g.Wait()

	if after := countKind(storedEvents(t, repo), port.KindSessionStarted); wins.Load() != 1 || after-before != 1 {
		t.Errorf("%d exchanges won and %d sessions started, want one of each", wins.Load(), after-before)
	}
}

func countKind(events []port.Event, kind port.EventKind) int {
	n := 0

	for _, e := range events {
		if e.Kind == kind {
			n++
		}
	}

	return n
}

// TestAuthorizeApp_refusesBadRequests: only the two redirect forms and an
// S256 challenge are approved.
func TestAuthorizeApp_refusesBadRequests(t *testing.T) {
	a, p, _, _ := approved(t)

	for _, req := range []port.AppAuthorization{
		{Redirect: "http://localhost:51234/oauth/callback", Challenge: challengeOf(rand.Text())},
		{Redirect: "dalbang://open", Challenge: challengeOf(rand.Text())},
		{Redirect: appRedirect, Challenge: port.CodeChallenge(rand.Text() + rand.Text())},
	} {
		_, err := a.AuthorizeApp(t.Context(), p, req)
		wantCode(t, "authorize "+string(req.Redirect), err, port.CodeInvalid)
	}
}
