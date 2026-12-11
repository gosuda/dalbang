package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	nethttp "net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/port"
)

const confirmOrigin = "https://dalbang.example.org"

// mailbox is a mail relay that keeps what it is sent.
type mailbox struct {
	mu sync.Mutex
	// +checklocks:mu
	sent []port.NoticeEmail
}

func (r *mailbox) SendNotice(_ context.Context, n port.NoticeEmail) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.sent = append(r.sent, n)

	return nil
}

// linkOf returns the token of the link in the last email the mailbox took.
func (r *mailbox) linkOf(t *testing.T) string {
	t.Helper()

	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.sent) == 0 {
		t.Fatal("the mailbox took no email")
	}

	_, rest, found := strings.Cut(r.sent[len(r.sent)-1].Text, confirmOrigin+"/confirm-email#")
	token, _, _ := strings.Cut(rest, "\n")

	if !found || token == "" {
		t.Fatalf("the last email holds no confirmation link: %q", r.sent[len(r.sent)-1].Text)
	}

	return token
}

type (
	emailChangeBody struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	tokenBody struct {
		Token string `json:"token"`
	}
	addressBody struct {
		Email string `json:"email"`
	}
)

// wantEmailState checks what GET /v1/server/status tells the session about
// email.
func wantEmailState(t *testing.T, s *inProcess, session sessionBody, want string) {
	t.Helper()

	got := decodeAnswer[map[string]any](t, s.expect(t, get("/v1/server/status").as(session.AccessToken), nethttp.StatusOK))
	if got["email"] != want {
		t.Errorf("GET /v1/server/status email = %v, want %s", got["email"], want)
	}
}

// TestServe_confirmsAnAddressWithAMailedLink: through the server as dalbang
// serve wires it, with its storage and its wire, the holder of an open invite
// asks for the link, follows it once, and confirms the address; a new
// address is unconfirmed again, and signs in.
func TestServe_confirmsAnAddressWithAMailedLink(t *testing.T) {
	mail := &mailbox{}
	s := startInProcess(t, t.TempDir(), app.Computers{}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Notices = app.Notices{Mailer: mail, Origin: confirmOrigin}

		return ag, err
	})

	_, admin := s.claim(t)
	invite := decodeAnswer[inviteBody](t, s.expect(t, post("/v1/invites", inviteRequestBody{Role: "member"}).as(admin.AccessToken), nethttp.StatusCreated))
	zed := credentialsBody{Email: "zed@example.com", Password: rand.Text()}
	acceptance := inviteAcceptanceBody{Code: invite.Code, Email: zed.Email, Name: "Zed", Password: zed.Password}
	member := decodeAnswer[sessionBody](t, s.expect(t, post("/v1/invites/accept", acceptance), nethttp.StatusCreated))

	wantEmailState(t, s, admin, "available")
	wantEmailState(t, s, member, "unconfirmed")

	s.expect(t, post("/v1/email-confirmations", nil).as(member.AccessToken), nethttp.StatusNoContent)

	token := mail.linkOf(t)
	confirmed := decodeAnswer[addressBody](t, s.expect(t, post("/v1/email-confirmations/confirm", tokenBody{Token: token}), nethttp.StatusOK))

	if confirmed.Email != zed.Email {
		t.Errorf("the link confirmed %q, want %q", confirmed.Email, zed.Email)
	}

	s.expect(t, post("/v1/email-confirmations/confirm", tokenBody{Token: token}), nethttp.StatusNotFound)
	s.expect(t, post("/v1/email-confirmations", nil).as(member.AccessToken), nethttp.StatusConflict)
	wantEmailState(t, s, member, "available")

	moves := request{method: nethttp.MethodPut, path: "/v1/me/email"}
	moves.body = emailChangeBody{Email: "zed2@example.com", Password: "not " + zed.Password}
	s.expect(t, moves.as(member.AccessToken), nethttp.StatusBadRequest)

	moves.body = emailChangeBody{Email: "zed2@example.com", Password: zed.Password}
	moved := decodeAnswer[accountBody](t, s.expect(t, moves.as(member.AccessToken), nethttp.StatusOK))

	if moved.Email != "zed2@example.com" {
		t.Errorf("PUT /v1/me/email answered %+v, want the new address", moved)
	}

	wantEmailState(t, s, member, "unconfirmed")
	s.expect(t, post("/v1/sessions", credentialsBody{Email: "zed2@example.com", Password: zed.Password}), nethttp.StatusCreated)
	s.expect(t, post("/v1/sessions", zed), nethttp.StatusUnauthorized)
}

// holdEmailChange sends the headers of PUT /v1/me/email as session and holds
// its body back until the returned function sends it, and returns that
// request's status and answer. The request expects 100 Continue, which the
// server sends when its handler first reads the body, and the server
// authenticates a request before it reads the body: once this returns, the
// request has its principal, as one from a slow client does.
func holdEmailChange(t *testing.T, s *inProcess, session sessionBody) func(emailChangeBody) (int, []byte) {
	t.Helper()

	body, send := io.Pipe()

	req, err := nethttp.NewRequestWithContext(t.Context(), nethttp.MethodPut, s.base+"/v1/me/email", body)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+session.AccessToken)
	req.Header.Set("Expect", "100-continue")

	reading := make(chan struct{})
	trace := &httptrace.ClientTrace{Got100Continue: sync.OnceFunc(func() { close(reading) })}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))

	type answer struct {
		status int
		body   []byte
		err    error
	}

	done := make(chan answer, 1)
	// A zero ExpectContinueTimeout sends the body at once.
	client := &nethttp.Client{Transport: &nethttp.Transport{ExpectContinueTimeout: time.Minute}}

	var running sync.WaitGroup

	t.Cleanup(client.CloseIdleConnections)
	t.Cleanup(running.Wait)

	running.Go(func() {
		resp, err := client.Do(req)
		if err != nil {
			done <- answer{err: err}

			return
		}

		defer func() { _ = resp.Body.Close() }()

		answered, err := io.ReadAll(resp.Body)
		done <- answer{status: resp.StatusCode, body: answered, err: err}
	})

	select {
	case <-reading:
	case got := <-done:
		t.Fatalf("PUT /v1/me/email was answered before the server read its body: %d %s, %v", got.status, got.body, got.err)
	case <-time.After(time.Minute):
		t.Fatal("the server did not ask for the body of PUT /v1/me/email within a minute")
	}

	return func(in emailChangeBody) (int, []byte) {
		t.Helper()

		// The transport reads the body once the server has asked for it.
		if err := json.NewEncoder(send).Encode(in); err != nil {
			t.Fatalf("send the body of PUT /v1/me/email: %v", err)
		}

		_ = send.Close()

		select {
		case got := <-done:
			if got.err != nil {
				t.Fatalf("PUT /v1/me/email: %v", got.err)
			}

			return got.status, got.body
		case <-time.After(time.Minute):
			t.Fatal("PUT /v1/me/email was not answered within a minute of its body")

			return 0, nil
		}
	}
}

// TestServe_anEmailChangeNeedsThePasswordOfTheAccountItChanges: the server
// authenticates a request before it reads its body, so a client that is slow
// with the body holds a principal whose address can move to another account
// meanwhile. Through the server as dalbang serve wires it, the admin's change
// of address waits at its body, the admin leaves the address by another
// request, a member takes it, and the held request goes on with the member's
// password. It is refused: the password it needs is the admin's.
func TestServe_anEmailChangeNeedsThePasswordOfTheAccountItChanges(t *testing.T) {
	s := startInProcess(t, t.TempDir(), app.Computers{}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		return config{}.agent(blobs, logger)
	})

	adminLogin, admin := s.claim(t)
	invite := decodeAnswer[inviteBody](t, s.expect(t, post("/v1/invites", inviteRequestBody{Role: "member"}).as(admin.AccessToken), nethttp.StatusCreated))
	zed := credentialsBody{Email: "zed@example.com", Password: rand.Text()}
	acceptance := inviteAcceptanceBody{Code: invite.Code, Email: zed.Email, Name: "Zed", Password: zed.Password}
	member := decodeAnswer[sessionBody](t, s.expect(t, post("/v1/invites/accept", acceptance), nethttp.StatusCreated))

	finish := holdEmailChange(t, s, admin)

	moves := request{method: nethttp.MethodPut, path: "/v1/me/email"}

	moves.body = emailChangeBody{Email: "ada2@example.com", Password: adminLogin.Password}
	s.expect(t, moves.as(admin.AccessToken), nethttp.StatusOK)

	moves.body = emailChangeBody{Email: adminLogin.Email, Password: zed.Password}
	s.expect(t, moves.as(member.AccessToken), nethttp.StatusOK)

	status, answer := finish(emailChangeBody{Email: "elsewhere@example.com", Password: zed.Password})
	if status != nethttp.StatusBadRequest {
		t.Errorf("the held PUT /v1/me/email with the password of the account that has the address now answered %d %s, want 400", status, answer)
	}

	if got := s.me(t, admin).Email; got != "ada2@example.com" {
		t.Errorf("the admin's address is %q after the held change, want ada2@example.com, the one they moved to", got)
	}
}
