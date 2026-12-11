package port_test

import (
	"errors"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestAppRedirect_Validate: only the app's private-use scheme and the two
// loopback literals on a port, with the callback path and nothing more,
// may receive a sign-in code (RFC 8252 sections 7.1 and 7.3).
func TestAppRedirect_Validate(t *testing.T) {
	accepted := []port.AppRedirect{
		"org.gosuda.dalbang:/oauth/callback",
		"http://127.0.0.1:1/oauth/callback",
		"http://127.0.0.1:49152/oauth/callback",
		"http://[::1]:65535/oauth/callback",
	}
	for _, r := range accepted {
		if err := r.Validate(); err != nil {
			t.Errorf("%q: %v, want accepted", r, err)
		}
	}

	refused := []port.AppRedirect{
		"",
		"dalbang://oauth/callback",
		"org.gosuda.dalbang://oauth/callback",
		"org.gosuda.dalbang:/oauth/callback?x=1",
		"http://localhost:8080/oauth/callback",
		"https://127.0.0.1:8080/oauth/callback",
		"http://127.0.0.1/oauth/callback",
		"http://127.0.0.1:0/oauth/callback",
		"http://127.0.0.1:65536/oauth/callback",
		"http://127.0.0.1:080/oauth/callback",
		"http://127.0.0.1:+80/oauth/callback",
		"http://127.0.0.1:8080/oauth/callback/",
		"http://127.0.0.1:8080/oauth/callback?code=stolen",
		"http://127.0.0.1:8080/oauth/callback#x",
		"http://evil@127.0.0.1:8080/oauth/callback",
		"http://127.0.0.2:8080/oauth/callback",
		"http://[::1]:8080/other",
	}
	for _, r := range refused {
		if inv, ok := errors.AsType[*port.InvalidError](r.Validate()); !ok || inv.Field != "redirect_uri" {
			t.Errorf("%q: %v, want an *InvalidError for redirect_uri", r, r.Validate())
		}
	}
}

// TestCodeVerifier_Challenge: the S256 challenge is RFC 7636 Appendix B's
// for its verifier.
func TestCodeVerifier_Challenge(t *testing.T) {
	v := port.CodeVerifier("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk")
	if err := v.Validate(); err != nil {
		t.Fatal(err)
	}

	if got, want := v.Challenge(), port.CodeChallenge("E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"); got != want {
		t.Errorf("challenge = %q, want %q", got, want)
	}

	if err := v.Challenge().Validate(); err != nil {
		t.Errorf("the challenge of a verifier fails Validate: %v", err)
	}
}

// TestCodeVerifier_Validate: 43 to 128 unreserved characters (RFC 7636
// section 4.1).
func TestCodeVerifier_Validate(t *testing.T) {
	for _, v := range []string{strings.Repeat("a", 43), strings.Repeat("Z9-._~", 21) + "ab"} {
		if err := port.CodeVerifier(v).Validate(); err != nil {
			t.Errorf("%d characters: %v, want accepted", len(v), err)
		}
	}

	for _, v := range []string{strings.Repeat("a", 42), strings.Repeat("a", 129), strings.Repeat("a", 42) + "+", strings.Repeat("가", 43)} {
		if port.CodeVerifier(v).Validate() == nil {
			t.Errorf("%q accepted, want refused", v)
		}
	}
}

// TestCodeChallenge_Validate: only the 43-character unpadded base64url of 32
// bytes passes, so a plain challenge, which is the verifier itself, is
// refused.
func TestCodeChallenge_Validate(t *testing.T) {
	for _, c := range []port.CodeChallenge{
		"",
		"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM=",
		"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-c",
		"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cN",
		"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw+cM",
		"dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk0",
	} {
		if c.Validate() == nil {
			t.Errorf("%q accepted, want refused", c)
		}
	}
}

// TestAppCodeExchange_Validate: each field is checked, and all are
// reported.
func TestAppCodeExchange_Validate(t *testing.T) {
	ok := port.AppCodeExchange{Code: "CODE", Verifier: port.CodeVerifier(strings.Repeat("v", 43)), Redirect: port.AppSchemeRedirect}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}

	err := port.AppCodeExchange{Code: strings.Repeat("c", 65), Verifier: "short", Redirect: "dalbang://x"}.Validate()
	for _, field := range []string{"code", "code_verifier", "redirect_uri"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("error %q does not name %s", err, field)
		}
	}
}
