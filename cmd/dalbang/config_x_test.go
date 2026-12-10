package main

import (
	"crypto/rand"
	"maps"
	"testing"
)

// TestConfig_xAccount: an X account needs its client ID, each secret from
// a set variable, the vault identity and a public origin, and every
// refusal names what to set without quoting a secret; a whole one turns X
// on with the callback at the public origin and its secrets in the
// scrubber's list.
func TestConfig_xAccount(t *testing.T) {
	clientSecret, bearer, refresh := rand.Text(), rand.Text(), rand.Text()
	identity := testVaultIdentity(t).String()
	whole := map[string]string{
		"DALBANG_X_ACCOUNT_ID": "1234567890", "DALBANG_X_CLIENT_ID": "dalbang-app",
		"DALBANG_X_CLIENT_SECRET_ENV": "X_CLIENT_SECRET", "DALBANG_X_BEARER_TOKEN_ENV": "X_BEARER_TOKEN", "DALBANG_X_REFRESH_TOKEN_ENV": "X_REFRESH_TOKEN",
		"X_CLIENT_SECRET": clientSecret, "X_BEARER_TOKEN": bearer, "X_REFRESH_TOKEN": refresh,
		"DALBANG_VAULT_IDENTITY_ENV": "VAULT_KEY", "VAULT_KEY": identity,
	}
	without := func(keys ...string) map[string]string {
		env := maps.Clone(whole)
		for _, k := range keys {
			delete(env, k)
		}

		return env
	}

	hidden := []string{clientSecret, bearer, refresh, identity}
	cases := []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"no account ID", without("DALBANG_X_ACCOUNT_ID"), []string{"x.account_id", "DALBANG_X_ACCOUNT_ID"}},
		{"no client ID", without("DALBANG_X_CLIENT_ID"), []string{"x.client_id", "DALBANG_X_CLIENT_ID"}},
		{"no vault", without("DALBANG_VAULT_IDENTITY_ENV"), []string{"vault identity"}},
		{"an unset secret", without("X_BEARER_TOKEN"), []string{"x.bearer_token_env", "DALBANG_X_BEARER_TOKEN_ENV"}},
	}

	for _, tc := range cases {
		_, err := loadConfig("", func(name string) (string, bool) { v, ok := tc.env[name]; return v, ok })
		saysAll(t, err, tc.want, hidden)
	}

	c, err := loadConfig("", func(name string) (string, bool) { v, ok := whole[name]; return v, ok })
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}

	ch := c.channels()
	if ch.X == nil || ch.XRedirectURI != "http://127.0.0.1:8080/v1/x/oauth/callback" || len(ch.Secrets) != 3 || reveal(ch.Secrets[1]) != bearer {
		t.Errorf("channels %+v, want X on, its callback at the loopback origin, and its three secrets to mask", ch)
	}
}
