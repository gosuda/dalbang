package port_test

import (
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const email = "ada@example.com"

// address returns a well-formed email address exactly n bytes long.
func address(n int) string {
	return "a@" + strings.Repeat("b", n-len("a@.com")) + ".com"
}

func claim(edit func(*port.SetupClaim)) port.SetupClaim {
	c := port.SetupClaim{Token: rand.Text(), Email: email, Name: "Ada Lovelace", Password: rand.Text()}
	edit(&c)

	return c
}

func acceptance(edit func(*port.InviteAcceptance)) port.InviteAcceptance {
	a := port.InviteAcceptance{Code: rand.Text(), Email: email, Name: "Ada Lovelace", Password: rand.Text()}
	edit(&a)

	return a
}

func resolveErr(o port.ComputerOptions) error {
	_, err := o.Resolve()

	return err
}

// rejectedField returns the field err rejects, or "" when err is nil, and
// fails the test unless err is an *InvalidError classified as invalid.
func rejectedField(t *testing.T, err error) string {
	t.Helper()

	if err == nil {
		return ""
	}

	inv, ok := errors.AsType[*port.InvalidError](err)
	if code, _ := port.Classify(err); !ok || code != port.CodeInvalid {
		t.Fatalf("%q is not an *InvalidError with code invalid", err)
	}

	return inv.Field
}

// TestValidate_rejectsTheBadField: every adapter relies on these methods for
// the same input rules, and a client fixes its request by the field named.
func TestValidate_rejectsTheBadField(t *testing.T) {
	keep := func(*port.SetupClaim) {}
	hangul := func(n int) string { return strings.Repeat("가", n) }

	cases := []struct {
		name  string
		err   error
		field string
	}{
		{"setup claim", claim(keep).Validate(), ""},
		{"setup token missing", claim(func(c *port.SetupClaim) { c.Token = "" }).Validate(), "token"},
		{"email with display name", claim(func(c *port.SetupClaim) { c.Email = "Ada <" + email + ">" }).Validate(), "email"},
		{"email without domain", claim(func(c *port.SetupClaim) { c.Email = "ada" }).Validate(), "email"},
		{"email with leading space", claim(func(c *port.SetupClaim) { c.Email = " " + email }).Validate(), "email"},
		{"email of 254 bytes", claim(func(c *port.SetupClaim) { c.Email = address(254) }).Validate(), ""},
		{"email of 255 bytes", claim(func(c *port.SetupClaim) { c.Email = address(255) }).Validate(), "email"},
		{"name blank", claim(func(c *port.SetupClaim) { c.Name = " \t " }).Validate(), "name"},
		{"name with newline", claim(func(c *port.SetupClaim) { c.Name = "Ada\nLovelace" }).Validate(), "name"},
		{"name not UTF-8", claim(func(c *port.SetupClaim) { c.Name = "Ada \xff" }).Validate(), "name"},
		{"name of 100 characters", claim(func(c *port.SetupClaim) { c.Name = hangul(100) }).Validate(), ""},
		{"name of 101 characters", claim(func(c *port.SetupClaim) { c.Name = hangul(101) }).Validate(), "name"},
		{"new password of 14 characters", claim(func(c *port.SetupClaim) { c.Password = hangul(14) }).Validate(), "password"},
		{"new password of 15 characters", claim(func(c *port.SetupClaim) { c.Password = hangul(15) }).Validate(), ""},
		{"new password of 256 characters", claim(func(c *port.SetupClaim) { c.Password = hangul(256) }).Validate(), ""},
		{"new password of 257 characters", claim(func(c *port.SetupClaim) { c.Password = hangul(257) }).Validate(), "password"},

		{"invite acceptance", acceptance(func(*port.InviteAcceptance) {}).Validate(), ""},
		{"invite code missing", acceptance(func(a *port.InviteAcceptance) { a.Code = "" }).Validate(), "code"},
		{"invite email invalid", acceptance(func(a *port.InviteAcceptance) { a.Email = "ada" }).Validate(), "email"},
		{"invite name blank", acceptance(func(a *port.InviteAcceptance) { a.Name = "" }).Validate(), "name"},
		{"invite password short", acceptance(func(a *port.InviteAcceptance) { a.Password = hangul(14) }).Validate(), "password"},

		{"sign-in with a short password", port.Credentials{Email: email, Password: "x"}.Validate(), ""},
		{"sign-in without password", port.Credentials{Email: email}.Validate(), "password"},
		{"sign-in with a 257-character password", port.Credentials{Email: email, Password: hangul(257)}.Validate(), "password"},
		{"sign-in with a bad email", port.Credentials{Email: "ada", Password: "x"}.Validate(), "email"},

		{"email change", port.EmailChange{Email: email, Password: "x"}.Validate(), ""},
		{"email change without password", port.EmailChange{Email: email}.Validate(), "password"},
		{"email change with a 257-character password", port.EmailChange{Email: email, Password: hangul(257)}.Validate(), "password"},
		{"email change to a bad email", port.EmailChange{Email: "ada", Password: "x"}.Validate(), "email"},

		{"invite for anyone", port.InviteRequest{Role: port.RoleMember}.Validate(), ""},
		{"invite for one address", port.InviteRequest{Email: email, Role: port.RoleAdmin}.Validate(), ""},
		{"invite with a bad email", port.InviteRequest{Email: "ada", Role: port.RoleMember}.Validate(), "email"},
		{"invite without role", port.InviteRequest{}.Validate(), "role"},
		{"invite as owner", port.InviteRequest{Role: "owner"}.Validate(), "role"},
		{"invite with role in capitals", port.InviteRequest{Role: "Admin"}.Validate(), "role"},

		{"key a", port.KeyInput{Keysym: 'a', Down: true}.Validate(), ""},
		{"key NoSymbol", port.KeyInput{}.Validate(), "keysym"},
		{"pointer at the origin", port.PointerInput{}.Validate(), ""},
		{"pointer at the protocol's far corner", port.PointerInput{X: 65535, Y: 65535}.Validate(), ""},
		{"pointer left of the screen", port.PointerInput{X: -1}.Validate(), "x"},
		{"pointer past the protocol's reach", port.PointerInput{Y: 65536}.Validate(), "y"},
		{"Korean text", port.TextInput{Text: "안녕하세요"}.Validate(), ""},
		{"text with newline and tab", port.TextInput{Text: "line\n\tindented"}.Validate(), ""},
		{"text of 4096 characters", port.TextInput{Text: hangul(4096)}.Validate(), ""},
		{"empty text", port.TextInput{}.Validate(), "text"},
		{"text with escape", port.TextInput{Text: "a\x1b[2Jb"}.Validate(), "text"},
		{"text not UTF-8", port.TextInput{Text: "a\xffb"}.Validate(), "text"},
		{"text of 4097 characters", port.TextInput{Text: hangul(4097)}.Validate(), "text"},

		{"negative idle timeout", resolveErr(port.ComputerOptions{IdleTimeout: -time.Minute}), "idle_timeout"},
		{"negative lease timeout", resolveErr(port.ComputerOptions{LeaseTimeout: -time.Second}), "lease_timeout"},
	}

	for _, tc := range cases {
		if got := rejectedField(t, tc.err); got != tc.field {
			t.Errorf("%s: rejected field %q (%v), want %q", tc.name, got, tc.err, tc.field)
		}
	}
}
