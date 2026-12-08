package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/port"
)

// TestOpenServer_logsNoSecrets drives the stack that serve wires through
// every route that carries a secret: to success, to refusal, into a stored
// hash that makes the server fail, and into closed storage, so the error
// chain of each use case reaches the failure log. No secret may appear in
// the log in any common encoding.
func TestOpenServer_logsNoSecrets(t *testing.T) {
	var logs bytes.Buffer

	cfg := config{DataDir: t.TempDir()}
	cfg.Vault.identity = testVaultIdentity(t)

	srv, err := openServer(cfg, app.Computers{}, cfg.agent, slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.repo.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	setupToken, err := srv.app.IssueSetupToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	api := &recordingAPI{t: t, handler: srv.handler, secrets: []string{cfg.Vault.identity.String()}}
	api.enroll(setupToken)
	api.failOnStoredHash(srv)

	if err := srv.close(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.failOnClosedStorage()

	if failed := len(logRecords(t, logs.String(), "request failed")); failed != api.serverFailures {
		t.Errorf("%d failure log records, want one per 5xx answer (%d)", failed, api.serverFailures)
	}

	for _, secret := range api.secrets {
		for _, form := range leakForms(secret) {
			if strings.Contains(logs.String(), form) {
				t.Errorf("the log holds a secret as %q", form)
			}
		}
	}
}

// recordingAPI sends requests to handler and keeps every secret they carry
// or get back.
type recordingAPI struct {
	t              *testing.T
	handler        nethttp.Handler
	secrets        []string
	serverFailures int
}

// fresh returns a new random secret and keeps it.
func (a *recordingAPI) fresh() string {
	s := rand.Text()
	a.secrets = append(a.secrets, s)

	return s
}

// send sends r, requires status want, and returns the answer.
func (a *recordingAPI) send(r request, want int) []byte {
	a.t.Helper()

	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, r.build(a.t, "http://dalbang.test"))

	if rec.Code != want {
		a.t.Fatalf("%s %s: status %d, want %d: %s", r.method, r.path, rec.Code, want, rec.Body)
	}
	if rec.Code >= nethttp.StatusInternalServerError {
		a.serverFailures++
	}

	return rec.Body.Bytes()
}

// session sends r, which must start or rotate a session, and keeps its
// tokens.
func (a *recordingAPI) session(r request, want int) sessionBody {
	a.t.Helper()

	s := decodeAnswer[sessionBody](a.t, a.send(r, want))
	a.secrets = append(a.secrets, s.AccessToken, s.RefreshToken)

	return s
}

// enroll claims the instance, signs in and refreshes, invites a member who
// accepts, and signs out, with a refusal beside each success.
func (a *recordingAPI) enroll(setupToken string) {
	a.secrets = append(a.secrets, setupToken)
	password := a.fresh()

	a.send(post("/v1/setup", setupBody{Token: a.fresh(), Email: "ada@example.com", Name: "Ada", Password: password}), nethttp.StatusUnauthorized)
	admin := a.session(post("/v1/setup", setupBody{Token: setupToken, Email: "ada@example.com", Name: "Ada", Password: password}), nethttp.StatusCreated)

	a.send(post("/v1/sessions", credentialsBody{Email: "ada@example.com", Password: a.fresh()}), nethttp.StatusUnauthorized)
	signedIn := a.session(post("/v1/sessions", credentialsBody{Email: "ada@example.com", Password: password}), nethttp.StatusCreated)
	a.session(post("/v1/sessions/refresh", refreshBody{RefreshToken: signedIn.RefreshToken}), nethttp.StatusOK)
	a.send(post("/v1/sessions/refresh", refreshBody{RefreshToken: signedIn.RefreshToken}), nethttp.StatusUnauthorized)

	invite := decodeAnswer[inviteBody](a.t, a.send(post("/v1/invites", inviteRequestBody{Role: "member"}).as(admin.AccessToken), nethttp.StatusCreated))
	a.secrets = append(a.secrets, invite.Code)
	a.send(post("/v1/invites/accept", inviteAcceptanceBody{Code: a.fresh(), Email: "grace@example.com", Name: "Grace", Password: a.fresh()}), nethttp.StatusNotFound)
	a.session(post("/v1/invites/accept", inviteAcceptanceBody{Code: invite.Code, Email: "grace@example.com", Name: "Grace", Password: a.fresh()}), nethttp.StatusCreated)

	a.keepInVault(admin.AccessToken)
	a.send(request{method: nethttp.MethodDelete, path: "/v1/sessions/current", bearer: admin.AccessToken}, nethttp.StatusNoContent)
}

// keepInVault stores a value in the vault, and sends one the vault refuses.
func (a *recordingAPI) keepInVault(token string) {
	item := func(kind, field, value string) map[string]any {
		return map[string]any{"name": "Item " + kind, "kind": kind, "origins": []string{"https://shop.example.com"}, "values": map[string]string{field: value}}
	}

	a.send(post("/v1/vault/items", item("login", "password", a.fresh())).as(token), nethttp.StatusCreated)
	a.send(post("/v1/vault/items", item("card", "number", a.fresh())).as(token), nethttp.StatusBadRequest)
	a.send(get("/v1/vault/items").as(token), nethttp.StatusOK)
}

// failOnStoredHash signs in to an account whose stored hash is malformed,
// which the server answers with 500.
func (a *recordingAPI) failOnStoredHash(srv *server) {
	err := srv.repo.Tx(a.t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateAccount(ctx, port.Account{ID: "broken", Email: "broken@example.com", Name: "B", Role: port.RoleMember}, "$argon2id$v=19$m=0,t=1,p=1$AAAA$AAAA")
	})
	if err != nil {
		a.t.Fatal(err)
	}

	a.send(post("/v1/sessions", credentialsBody{Email: "broken@example.com", Password: a.fresh()}), nethttp.StatusInternalServerError)
}

// failOnClosedStorage sends each route that carries a secret to storage that
// is closed, which the server answers with 503.
func (a *recordingAPI) failOnClosedStorage() {
	a.send(post("/v1/setup", setupBody{Token: a.fresh(), Email: "eve@example.com", Name: "Eve", Password: a.fresh()}), nethttp.StatusServiceUnavailable)
	a.send(post("/v1/sessions", credentialsBody{Email: "eve@example.com", Password: a.fresh()}), nethttp.StatusServiceUnavailable)
	a.send(post("/v1/sessions/refresh", refreshBody{RefreshToken: a.fresh()}), nethttp.StatusServiceUnavailable)
	a.send(post("/v1/invites/accept", inviteAcceptanceBody{Code: a.fresh(), Email: "eve@example.com", Name: "Eve", Password: a.fresh()}), nethttp.StatusServiceUnavailable)
	a.send(get("/v1/me").as(a.fresh()), nethttp.StatusServiceUnavailable)
	a.send(post("/v1/vault/items", map[string]any{"name": "Shop", "kind": "login", "values": map[string]string{"password": a.fresh()}}).as(a.fresh()), nethttp.StatusServiceUnavailable)
}

// leakForms returns secret and the spellings a leak of it would most likely
// take: hex and base64 of its bytes, of the bytes it decodes to as a token,
// and of its SHA-256, which is what storage keeps of a token.
func leakForms(secret string) []string {
	sum := sha256.Sum256([]byte(secret))
	raws := [][]byte{[]byte(secret), sum[:]}

	if decoded, err := base64.RawURLEncoding.DecodeString(secret); err == nil {
		raws = append(raws, decoded)
	}

	forms := []string{secret}
	for _, b := range raws {
		forms = append(forms,
			hex.EncodeToString(b),
			base64.StdEncoding.EncodeToString(b),
			base64.RawStdEncoding.EncodeToString(b),
			base64.URLEncoding.EncodeToString(b),
			base64.RawURLEncoding.EncodeToString(b))
	}

	return forms
}

// logRecords returns the records of a JSON log whose message is msg.
func logRecords(t *testing.T, log, msg string) []map[string]any {
	t.Helper()

	var records []map[string]any

	for line := range strings.Lines(log) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}

		if record["msg"] == msg {
			records = append(records, record)
		}
	}

	return records
}
