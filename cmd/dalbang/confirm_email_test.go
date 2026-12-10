package main

import (
	"context"
	"crypto/rand"
	"log/slog"
	nethttp "net/http"
	"strings"
	"sync"
	"testing"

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
