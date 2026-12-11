package main

import (
	"crypto/rand"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// xEnv is the environment of a whole X account: its settings name the
// variables of its three secrets, each a random value.
func xEnv(t *testing.T) map[string]string {
	t.Helper()

	return map[string]string{
		"DALBANG_X_ACCOUNT_ID": "1234567890", "DALBANG_X_CLIENT_ID": "dalbang-app",
		"DALBANG_X_CLIENT_SECRET_ENV": "X_CLIENT_SECRET", "DALBANG_X_BEARER_TOKEN_ENV": "X_BEARER_TOKEN", "DALBANG_X_REFRESH_TOKEN_ENV": "X_REFRESH_TOKEN",
		"X_CLIENT_SECRET": rand.Text(), "X_BEARER_TOKEN": rand.Text(), "X_REFRESH_TOKEN": rand.Text(),
		"DALBANG_VAULT_IDENTITY_ENV": "VAULT_KEY", "VAULT_KEY": testVaultIdentity(t).String(),
	}
}

// loadX loads the config that env gives.
func loadX(env map[string]string) (config, error) {
	return loadConfig("", func(name string) (string, bool) { v, ok := env[name]; return v, ok })
}

// TestConfig_xAccount: an X account needs its client ID, each secret from
// a set variable, the vault identity and a public origin, and every
// refusal names what to set without quoting a secret.
func TestConfig_xAccount(t *testing.T) {
	whole := xEnv(t)
	without := func(keys ...string) map[string]string {
		env := maps.Clone(whole)
		for _, k := range keys {
			delete(env, k)
		}

		return env
	}

	hidden := []string{whole["X_CLIENT_SECRET"], whole["X_BEARER_TOKEN"], whole["X_REFRESH_TOKEN"], whole["VAULT_KEY"]}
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
		_, err := loadX(tc.env)
		saysAll(t, err, tc.want, hidden)
	}
}

// TestConfig_xSecretsNeedTheMaskMinimum: each X secret holds at least
// port.MinMaskedBytes, since no mask could hide a shorter one in what X
// echoes. A shorter one is refused with its setting, the variable that
// overrides it and the minimum, never the value, and one of exactly that
// many bytes loads.
func TestConfig_xSecretsNeedTheMaskMinimum(t *testing.T) {
	short := rand.Text()[:port.MinMaskedBytes-1]
	atLeast := fmt.Sprintf("%d bytes", port.MinMaskedBytes)

	for _, tc := range []struct{ setting, override, variable string }{
		{"x.client_secret_env", "DALBANG_X_CLIENT_SECRET_ENV", "X_CLIENT_SECRET"},
		{"x.bearer_token_env", "DALBANG_X_BEARER_TOKEN_ENV", "X_BEARER_TOKEN"},
		{"x.refresh_token_env", "DALBANG_X_REFRESH_TOKEN_ENV", "X_REFRESH_TOKEN"},
	} {
		env := xEnv(t)
		env[tc.variable] = short

		_, err := loadX(env)
		saysAll(t, err, []string{tc.setting, tc.override, atLeast}, []string{short})

		env[tc.variable] = rand.Text()[:port.MinMaskedBytes]
		if _, err := loadX(env); err != nil {
			t.Errorf("%s of %d bytes: %v, want it to load", tc.setting, port.MinMaskedBytes, err)
		}
	}
}

// TestConfig_xAccountTurnsXOn: a whole X account turns X on, with the
// callback at the public origin and its three secrets in the scrubber's
// list.
func TestConfig_xAccountTurnsXOn(t *testing.T) {
	env := xEnv(t)

	c, err := loadX(env)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}

	ch, err := c.channels()
	if err != nil {
		t.Fatalf("channels: %v", err)
	}

	if ch.X == nil || ch.Secrets == nil || ch.XRedirectURI != "http://127.0.0.1:8080/v1/x/oauth/callback" {
		t.Fatalf("channels %+v, want X on, with its callback at the loopback origin and its secrets to mask", ch)
	}

	if secrets := ch.Secrets(); len(secrets) != 3 || reveal(secrets[1]) != env["X_BEARER_TOKEN"] {
		t.Errorf("%d secrets to mask, want the three the operator set", len(secrets))
	}
}

// TestXAdapter_needsAStoredTokenItCanUse: the server does not start with an X
// account whose sealed refresh token the vault identity does not open or
// that holds fewer than port.MinMaskedBytes, which the scrubber could not
// mask. The error names the file to delete and quotes no token; a token the
// adapter can use is among the secrets the scrubber masks.
func TestXAdapter_needsAStoredTokenItCanUse(t *testing.T) {
	account := func() config {
		cfg := bubbleConfig(t)
		cfg.X = xAccount{AccountID: "1234567890", ClientID: "dalbang-app"}
		cfg.X.clientSecret, cfg.X.bearerToken, cfg.X.refreshToken = port.NewSecret([]byte(rand.Text())), port.NewSecret([]byte(rand.Text())), port.NewSecret([]byte(rand.Text()))

		return cfg
	}
	seal := func(cfg config, token string) {
		t.Helper()

		if err := cfg.xTokenStore().SetPostingRefreshToken(t.Context(), port.NewSecret([]byte(token))); err != nil {
			t.Fatalf("SetPostingRefreshToken: %v", err)
		}
	}

	stored := rand.Text()
	cfg := account()
	seal(cfg, stored)

	_, secrets, err := cfg.xAdapter(nil)
	if err != nil || !slices.ContainsFunc(secrets(), port.NewSecret([]byte(stored)).Equal) {
		t.Fatalf("an adapter over a token the server can use: %v, want the stored token among the secrets to mask", err)
	}

	short := rand.Text()[:port.MinMaskedBytes-1]

	for name, prepare := range map[string]func(config){
		"a token too short":                       func(cfg config) { seal(cfg, short) },
		"a file the vault identity does not open": func(cfg config) { _ = os.WriteFile(cfg.xTokenStore().path, []byte(rand.Text()), 0o600) },
	} {
		cfg := account()
		prepare(cfg)

		_, _, err := cfg.xAdapter(nil)
		if err == nil || !strings.Contains(err.Error(), xTokensFile) || strings.Contains(err.Error(), short) {
			t.Errorf("an adapter over %s: %v, want an error that names %s and quotes no token", name, err, xTokensFile)
		}
	}
}
