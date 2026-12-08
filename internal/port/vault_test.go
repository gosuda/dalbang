package port_test

import (
	crand "crypto/rand"
	"errors"
	"maps"
	"math/rand/v2"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func secret(s string) port.Secret { return port.NewSecret([]byte(s)) }

// TestVaultField_FitsInto: a password goes only into a password input, a
// card's code also into an input marked cc-csc, an address also into a
// textarea, and nothing into a search box, a hidden field or a post.
func TestVaultField_FitsInto(t *testing.T) {
	password := port.FillTarget{Tag: "INPUT", Type: "Password"}
	text := port.FillTarget{Tag: "INPUT"}
	csc := port.FillTarget{Tag: "INPUT", Type: "tel", Autocomplete: "section-pay billing CC-CSC"}
	post := port.FillTarget{Tag: "TEXTAREA"}

	for _, c := range []struct {
		field  port.VaultField
		target port.FillTarget
		want   bool
	}{
		{port.FieldPassword, password, true},
		{port.FieldPassword, text, false},
		{port.FieldPassword, post, false},
		{port.FieldPassword, csc, false},
		{port.FieldCardCode, password, true},
		{port.FieldCardCode, csc, true},
		{port.FieldCardCode, text, false},
		{port.FieldCardNumber, text, true},
		{port.FieldCardNumber, port.FillTarget{Tag: "INPUT", Type: "search"}, false},
		{port.FieldCardNumber, port.FillTarget{Tag: "INPUT", Type: "hidden"}, false},
		{port.FieldCardNumber, post, false},
		{port.FieldEmail, port.FillTarget{Tag: "INPUT", Type: "email"}, true},
		{port.FieldBillingAddress, post, true},
		{port.FieldAddress, text, true},
		{port.FieldName, port.FillTarget{Tag: "DIV"}, false},
	} {
		if got := c.field.FitsInto(c.target); got != c.want {
			t.Errorf("%s.FitsInto(%+v) = %v, want %v", c.field, c.target, got, c.want)
		}
	}
}

// TestOrigin_Validate: only a canonical https origin, or http://localhost,
// passes, since a fill compares origins as bytes.
func TestOrigin_Validate(t *testing.T) {
	for _, c := range []struct {
		origin port.Origin
		valid  bool
	}{
		{"https://example.com", true},
		{"https://login.example.com:8443", true},
		{"http://localhost:3000", true},
		{"http://localhost", true},
		{"https://example.com:443", false},
		{"https://example.com/", false},
		{"https://example.com/login", false},
		{"https://Example.com", false},
		{"http://example.com", false},
		{"https://user@example.com", false},
		{"https://example.com:0", false},
		{"https://example.com:08443", false},
		{"https://127.0.0.1", false},
		{"null", false},
		{"", false},
	} {
		if err := c.origin.Validate(); (err == nil) != c.valid {
			t.Errorf("%q: Validate = %v, want valid %v", c.origin, err, c.valid)
		}
	}
}

func invalidField(err error) string {
	var invalid *port.InvalidError
	if !errors.As(err, &invalid) {
		return ""
	}

	return invalid.Field
}

// TestVaultItemInput_Validate: each kind takes only its own fields, in their
// formats; fillable kinds need origins and a command variable none; and no
// error quotes a value.
func TestVaultItemInput_Validate(t *testing.T) {
	login := port.VaultItemInput{
		Name: "Shop", Kind: port.VaultLogin, Origins: []port.Origin{"https://shop.example.com"},
		Username: "ada", Values: port.VaultValues{port.FieldPassword: secret("correct horse")},
	}
	card := port.VaultItemInput{
		Name: "Visa", Kind: port.VaultCard, Origins: []port.Origin{"https://shop.example.com"},
		Values: port.VaultValues{port.FieldCardNumber: secret("4242424242424242"), port.FieldCardExpiry: secret("09/29")},
	}
	variable := port.VaultItemInput{
		Name: "OpenAI key", Kind: port.VaultCommandVariable, EnvName: "OPENAI_API_KEY",
		Values: port.VaultValues{port.FieldValue: secret("sk-" + crand.Text())},
	}

	with := func(in port.VaultItemInput, change func(*port.VaultItemInput)) port.VaultItemInput {
		in.Values = maps.Clone(in.Values)
		in.Origins = slices.Clone(in.Origins)
		change(&in)

		return in
	}

	for _, c := range []struct {
		name  string
		in    port.VaultItemInput
		field string
	}{
		{"login", login, ""},
		{"card", card, ""},
		{"command variable", variable, ""},
		{"no origins", with(login, func(in *port.VaultItemInput) { in.Origins = nil }), "origins"},
		{"origin with a path", with(login, func(in *port.VaultItemInput) { in.Origins = []port.Origin{"https://shop.example.com/login"} }), "origins"},
		{"origins on a variable", with(variable, func(in *port.VaultItemInput) { in.Origins = login.Origins }), "origins"},
		{"field of another kind", with(login, func(in *port.VaultItemInput) { in.Values[port.FieldCardNumber] = secret("4242424242424242") }), "values.number"},
		{"card number with letters", with(card, func(in *port.VaultItemInput) { in.Values[port.FieldCardNumber] = secret("4242-4242-4242") }), "values.number"},
		{"month 13", with(card, func(in *port.VaultItemInput) { in.Values[port.FieldCardExpiry] = secret("13/29") }), "values.expiry"},
		{"empty value", with(login, func(in *port.VaultItemInput) { in.Values[port.FieldPassword] = port.Secret{} }), "values.password"},
		{"huge value", with(login, func(in *port.VaultItemInput) { in.Values[port.FieldPassword] = secret(strings.Repeat("a", 4097)) }), "values.password"},
		{"username on a card", with(card, func(in *port.VaultItemInput) { in.Username = "ada" }), "username"},
		{"reserved variable", with(variable, func(in *port.VaultItemInput) { in.EnvName = "LD_PRELOAD" }), "env_name"},
		{"lowercase variable", with(variable, func(in *port.VaultItemInput) { in.EnvName = "api_key" }), "env_name"},
		{"variable name on a login", with(login, func(in *port.VaultItemInput) { in.EnvName = "API_KEY" }), "env_name"},
		{"unknown kind", with(login, func(in *port.VaultItemInput) { in.Kind = "note" }), "kind"},
	} {
		err := c.in.Validate()
		if got := invalidField(err); got != c.field || (c.field != "" && err == nil) {
			t.Errorf("%s: Validate = %v, want a failure on %q", c.name, err, c.field)
		}

		for _, v := range c.in.Values {
			_ = v.Use(func(value []byte) error {
				if err != nil && len(value) > 0 && strings.Contains(err.Error(), string(value)) {
					t.Errorf("%s: the error quotes a value: %v", c.name, err)
				}

				return nil
			})
		}
	}

	if err := with(card, func(in *port.VaultItemInput) { delete(in.Values, port.FieldCardExpiry) }).RequireValues(); invalidField(err) != "values.expiry" {
		t.Errorf("a card without an expiry: RequireValues = %v", err)
	}

	contact := port.VaultItemInput{Name: "Home", Kind: port.VaultContact, Origins: login.Origins}
	if err := contact.RequireValues(); invalidField(err) != "values" {
		t.Errorf("an empty contact: RequireValues = %v", err)
	}
}

// TestSealed_Validate: only bytes that open as an age v1 file pass.
func TestSealed_Validate(t *testing.T) {
	if err := port.Sealed("age-encryption.org/v1\n-> mlkem768x25519 x").Validate(); err != nil {
		t.Errorf("an age file: %v", err)
	}

	for _, s := range []port.Sealed{nil, port.Sealed("hunter2"), port.Sealed("age-encryption.org/v1"), port.Sealed("-----BEGIN AGE ENCRYPTED FILE-----")} {
		if s.Validate() == nil {
			t.Errorf("%q passed Validate", s)
		}
	}
}

// TestExecSpec_Environ: secrets follow Env, and a secret that an Env entry
// would shadow, or whose name is not a command variable's, is refused.
func TestExecSpec_Environ(t *testing.T) {
	value := crand.Text()
	spec := port.ExecSpec{Env: []string{"LANG=C"}, Secrets: []port.SecretVar{{Name: "API_KEY", Value: secret(value)}}}

	env, err := spec.Environ()
	if err != nil || !slices.Equal(env, []string{"LANG=C", "API_KEY=" + value}) {
		t.Errorf("Environ = %q, %v", env, err)
	}

	if len(spec.Env) != 1 {
		t.Errorf("Environ changed Env to %q", spec.Env)
	}

	for _, bad := range []port.ExecSpec{
		{Env: []string{"API_KEY=other"}, Secrets: spec.Secrets},
		{Secrets: []port.SecretVar{{Name: "PATH", Value: secret(value)}}},
		{Secrets: []port.SecretVar{{Name: "api key", Value: secret(value)}}},
	} {
		if _, err := bad.Environ(); err == nil || strings.Contains(err.Error(), value) {
			t.Errorf("Environ of %+v: %v, want a refusal that does not quote the value", bad.Env, err)
		}
	}
}

// TestCardDecision_Validate: only a person allows, and an always_allow and
// only an always_allow names the rule it saved (Invariant 3).
func TestCardDecision_Validate(t *testing.T) {
	for _, c := range []struct {
		d     port.CardDecision
		valid bool
	}{
		{port.CardDecision{Verdict: port.VerdictAlwaysAllow, Source: port.DecidedByPerson, Rule: "r"}, true},
		{port.CardDecision{Verdict: port.VerdictAlwaysAllow, Source: port.DecidedByPerson}, false},
		{port.CardDecision{Verdict: port.VerdictAlwaysAllow, Source: port.DecidedByStop, Rule: "r"}, false},
		{port.CardDecision{Verdict: port.VerdictAllowOnce, Source: port.DecidedByPerson, Rule: "r"}, false},
		{port.CardDecision{Verdict: port.VerdictDeny, Source: port.DecidedOnExpiry}, true},
	} {
		if err := c.d.Validate(); (err == nil) != c.valid {
			t.Errorf("%+v: Validate = %v, want valid %v", c.d, err, c.valid)
		}
	}
}

// TestApprovalCard_LapsedAt: a card without an expiry never lapses; one with
// lapses at its expiry, not before.
func TestApprovalCard_LapsedAt(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	background := port.ApprovalCard{ExpiresAt: now.Add(port.BackgroundCardLifetime)}

	switch {
	case (port.ApprovalCard{}).LapsedAt(now.AddDate(10, 0, 0)):
		t.Error("a chat card lapsed")
	case background.LapsedAt(now.Add(port.BackgroundCardLifetime - time.Nanosecond)):
		t.Error("a background card lapsed before its expiry")
	case !background.LapsedAt(now.Add(port.BackgroundCardLifetime)):
		t.Error("a background card did not lapse at its expiry")
	}
}

// TestGuestPath_Validate_staysInVolumes: on random paths built from
// components that include "..", "." and lookalike names, a path passes
// exactly when its components, resolved as text, are one of the two
// directories or under them.
func TestGuestPath_Validate_staysInVolumes(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	parts := []string{"home", "ubuntu", "ubuntu2", "workspace", "workspaces", "..", ".", "", "etc", "a"}

	for range 20000 {
		components := make([]string, 1+r.IntN(5))
		for i := range components {
			components[i] = parts[r.IntN(len(parts))]
		}

		p := "/" + strings.Join(components, "/")
		clean := path.Clean(p) == p
		resolved := strings.Split(strings.TrimPrefix(p, "/"), "/")
		inHome := len(resolved) >= 2 && resolved[0] == "home" && resolved[1] == "ubuntu"
		inWorkspace := resolved[0] == "workspace"
		want := clean && (inHome || inWorkspace)

		if got := port.GuestPath(p).Validate() == nil; got != want {
			t.Fatalf("GuestPath(%q).Validate passes = %v, want %v", p, got, want)
		}
	}
}

// TestDiskStateOf: the disk is nearly full below 10 GiB free or below a
// tenth of its size, whichever is larger.
func TestDiskStateOf(t *testing.T) {
	const gib = 1 << 30

	for _, c := range []struct {
		free, total uint64
		want        port.DiskState
	}{
		{10 * gib, 50 * gib, port.DiskOK},
		{10*gib - 1, 50 * gib, port.DiskNearlyFull},
		{20 * gib, 200 * gib, port.DiskOK},
		{20*gib - 1, 200 * gib, port.DiskNearlyFull},
	} {
		if got := port.DiskStateOf(c.free, c.total); got != c.want {
			t.Errorf("DiskStateOf(%d, %d) = %s, want %s", c.free, c.total, got, c.want)
		}
	}
}
