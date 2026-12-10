package port_test

import (
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestSSOStart_validate: an S256 challenge is 43 base64url characters.
func TestSSOStart_validate(t *testing.T) {
	good := port.SSOStart{Email: "ada@example.com", ClientChallenge: "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM", ReturnTo: port.SSOReturnWeb}
	if err := good.Validate(); err != nil {
		t.Fatalf("a valid start: %v", err)
	}

	for name, change := range map[string]func(*port.SSOStart){
		"a short challenge":  func(s *port.SSOStart) { s.ClientChallenge = s.ClientChallenge[:42] },
		"a padded challenge": func(s *port.SSOStart) { s.ClientChallenge = s.ClientChallenge[:42] + "=" },
		"a base64 challenge": func(s *port.SSOStart) { s.ClientChallenge = strings.Replace(s.ClientChallenge, "-", "+", 1) },
		"an unknown return":  func(s *port.SSOStart) { s.ReturnTo = "desktop" },
		"a named email":      func(s *port.SSOStart) { s.Email = "Ada <ada@example.com>" },
	} {
		s := good
		change(&s)

		if s.Validate() == nil {
			t.Errorf("%s: valid", name)
		}
	}
}

// TestSSOProviderInput_validate: an issuer is a bare https URL and a domain
// a lowercase host name.
func TestSSOProviderInput_validate(t *testing.T) {
	for _, tc := range []struct {
		in    port.SSOProviderInput
		valid bool
	}{
		{port.SSOProviderInput{Issuer: "https://accounts.example.com", ClientID: "c", EmailDomain: "example.com"}, true},
		{port.SSOProviderInput{Issuer: "https://login.example.com/tenant/v2.0", ClientID: "c", EmailDomain: "example.com"}, true},
		{port.SSOProviderInput{Issuer: "http://accounts.example.com", ClientID: "c", EmailDomain: "example.com"}, false},
		{port.SSOProviderInput{Issuer: "https://accounts.example.com?x=1", ClientID: "c", EmailDomain: "example.com"}, false},
		{port.SSOProviderInput{Issuer: "https://user@accounts.example.com", ClientID: "c", EmailDomain: "example.com"}, false},
		{port.SSOProviderInput{Issuer: "https://accounts.example.com", EmailDomain: "example.com"}, false},
		{port.SSOProviderInput{Issuer: "https://accounts.example.com", ClientID: "c", EmailDomain: "Example.com"}, false},
		{port.SSOProviderInput{Issuer: "https://accounts.example.com", ClientID: "c", EmailDomain: "com"}, false},
	} {
		if err := tc.in.Validate(); (err == nil) != tc.valid {
			t.Errorf("%+v: Validate = %v, want valid %v", tc.in, err, tc.valid)
		}
	}
}
