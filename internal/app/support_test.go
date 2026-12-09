package app_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/disk"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

const (
	adminEmail   = "ada@example.com"
	inviteeEmail = "bob@example.com"
)

// newApp returns an App without computers on a fresh memrepo.
func newApp(t *testing.T) (*app.App, *memrepo.Repo) {
	t.Helper()

	repo := memrepo.New()

	return appOn(t, repo, app.Computers{}), repo
}

func appOn(t *testing.T, repo port.Repo, c app.Computers) *app.App {
	t.Helper()

	return appWith(t, repo, c, app.Agent{})
}

// appWith returns an App on repo with c and ag, and a vault identity of its
// own when ag has none. Its disk measures as empty.
func appWith(t *testing.T, repo port.Repo, c app.Computers, ag app.Agent) *app.App {
	t.Helper()

	if ag.VaultIdentity == nil {
		ag.VaultIdentity = newVaultIdentity(t)
	}

	a, err := app.New(repo, c, ag, &disk.Meter{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return a
}

func newVaultIdentity(t *testing.T) *age.HybridIdentity {
	t.Helper()

	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatalf("GenerateHybridIdentity: %v", err)
	}

	return id
}

// issue returns a fresh setup token.
func issue(t *testing.T, a *app.App) string {
	t.Helper()

	token, err := a.IssueSetupToken(t.Context())
	if err != nil {
		t.Fatalf("IssueSetupToken: %v", err)
	}

	return token
}

func claimWith(token string) port.SetupClaim {
	return port.SetupClaim{Token: token, Email: adminEmail, Name: "Ada Lovelace", Password: rand.Text()}
}

// setUp claims a and returns the claim and the admin's first session.
func setUp(t *testing.T, a *app.App) (port.SetupClaim, port.Session) {
	t.Helper()

	claim := claimWith(issue(t, a))

	sess, err := a.Setup(t.Context(), claim)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	return claim, sess
}

func authenticate(t *testing.T, a *app.App, accessToken string) port.Principal {
	t.Helper()

	p, err := a.Authenticate(t.Context(), accessToken)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}

	return p
}

// invite has the admin of a fresh claim invite email as a member.
func invite(t *testing.T, a *app.App, admin port.Session, email string) port.Invite {
	t.Helper()

	inv, err := a.CreateInvite(t.Context(), authenticate(t, a, admin.AccessToken), port.InviteRequest{Email: email, Role: port.RoleMember})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}

	return inv
}

func acceptanceOf(inv port.Invite, email string) port.InviteAcceptance {
	return port.InviteAcceptance{Code: inv.Code, Email: email, Name: "Bob", Password: rand.Text()}
}

// wantCode fails the test unless err carries code, as a client would see it.
func wantCode(t *testing.T, what string, err error, code port.Code) {
	t.Helper()

	if got, _ := port.Classify(err); err == nil || got != code {
		t.Errorf("%s: error %v (code %q), want code %q", what, err, got, code)
	}
}

func storedEvents(t *testing.T, repo port.Repo) []port.Event {
	t.Helper()

	var events []port.Event

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		events, err = tx.Events(ctx, 0, 1000)

		return err
	})
	if err != nil {
		t.Fatalf("Events: %v", err)
	}

	return events
}

func kinds(events []port.Event) []port.EventKind {
	out := make([]port.EventKind, len(events))
	for i, e := range events {
		out[i] = e.Kind
	}

	return out
}

func wantKinds(t *testing.T, events []port.Event, want ...port.EventKind) {
	t.Helper()

	if got := kinds(events); !slices.Equal(got, want) {
		t.Errorf("event kinds %v, want %v", got, want)
	}
}

// decode returns the payload of the first event of kind in events.
func decode[P any](t *testing.T, events []port.Event, kind port.EventKind) P {
	t.Helper()

	var p P

	i := slices.IndexFunc(events, func(e port.Event) bool { return e.Kind == kind })
	if i < 0 {
		t.Fatalf("no %s event in %v", kind, kinds(events))
	}

	if err := json.Unmarshal(events[i].Payload, &p); err != nil {
		t.Fatalf("decode %s payload %s: %v", kind, events[i].Payload, err)
	}

	return p
}

func storedPasswordHash(t *testing.T, repo port.Repo, email string) port.PasswordHash {
	t.Helper()

	var h port.PasswordHash

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		_, h, err = tx.AccountByEmail(ctx, email)

		return err
	})
	if err != nil {
		t.Fatalf("AccountByEmail(%s): %v", email, err)
	}

	return h
}

// leakForms returns secret and the spellings a leak of it would most likely
// take: hex and base64 of its bytes, of the bytes it decodes to when it is a
// token, and of its SHA-256, which is what storage keeps of a token.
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

// wantNoSecrets fails the test when any field of any event holds a secret in
// any of its leak forms.
func wantNoSecrets(t *testing.T, events []port.Event, secrets []string) {
	t.Helper()

	var forms []string
	for _, secret := range secrets {
		forms = append(forms, leakForms(secret)...)
	}

	for _, e := range events {
		fields := strings.Join([]string{string(e.ID), e.Stream, string(e.Kind), e.Actor, string(e.Payload)}, "\n")

		for _, form := range forms {
			if strings.Contains(fields, form) {
				t.Errorf("%s event %s holds a secret as %q", e.Kind, e.ID, form)
			}
		}
	}
}
