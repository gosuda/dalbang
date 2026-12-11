package main

import (
	"errors"
	"fmt"

	"gosuda.org/dalbang/internal/port"
)

// xAccount is the deployment's own X account and X app: posts that mention
// the account reach the bots of the people who linked their X accounts
// through the app. They are the deployment's, not an account's, so they
// come from the operator, as the provider keys do; the config names the
// environment variables of the secrets and never holds them. Without
// account_id the server reads no X.
type xAccount struct {
	// AccountID is the X user ID of the deployment's account.
	AccountID string `toml:"account_id"`
	// ClientID is the X app's OAuth 2.0 client ID.
	ClientID        string `toml:"client_id"`
	ClientSecretEnv string `toml:"client_secret_env"`
	// BearerTokenEnv names the app-only token that reads the mentions.
	BearerTokenEnv string `toml:"bearer_token_env"`
	// RefreshTokenEnv names the refresh token of the account's OAuth 2.0
	// sign-in, which posts the replies. X replaces it on every reply, and
	// the server keeps the newest in the data directory.
	RefreshTokenEnv string `toml:"refresh_token_env"`

	// The secrets resolve read from the environment.
	clientSecret, bearerToken, refreshToken port.Secret
}

// settings lists the X keys an environment variable may set.
func (x *xAccount) settings() []setting {
	return []setting{
		textSetting("x.account_id", &x.AccountID),
		textSetting("x.client_id", &x.ClientID),
		textSetting("x.client_secret_env", &x.ClientSecretEnv),
		textSetting("x.bearer_token_env", &x.BearerTokenEnv),
		textSetting("x.refresh_token_env", &x.RefreshTokenEnv),
	}
}

// resolveX resolves the X account, which needs the vault identity and the
// public origin resolve has settled.
func (c *config) resolveX(lookupEnv func(string) (string, bool)) error {
	origin, err := c.Listen.http().Origin()
	if err != nil {
		return err
	}

	if err := c.X.check(c.Vault.identity != nil, origin != ""); err != nil || c.X.AccountID == "" {
		return err
	}

	return c.X.readSecrets(lookupEnv)
}

// check refuses an X account the server cannot serve: one without its
// app's client ID, or on a server without the vault identity, which seals
// the refresh token X hands back, or without the public origin, where X
// sends a person back after a link. Its errors name what to set.
func (x *xAccount) check(vault, publicOrigin bool) error {
	switch {
	case x.AccountID == "" && x.ClientID+x.ClientSecretEnv+x.BearerTokenEnv+x.RefreshTokenEnv != "":
		return fmt.Errorf("x sets keys but not x.account_id (%s), the deployment's X user ID; set it, or remove the [x] keys", envName("x.account_id"))
	case x.AccountID == "":
		return nil
	case x.ClientID == "":
		return fmt.Errorf("x.client_id (%s) is not set; set it to the X app's OAuth 2.0 client ID", envName("x.client_id"))
	case !vault:
		return errors.New("x needs the vault identity, which seals the account's refresh token: set vault.identity_file or vault.identity_env")
	case !publicOrigin:
		return fmt.Errorf("x needs listen.public_origin (%s), where X sends a person back after a link", envName("listen.public_origin"))
	default:
		return nil
	}
}

// readSecrets reads the X account's secrets from the variables the config
// names, each at least port.MinMaskedBytes long, as no mask could hide a
// shorter one when X echoes it. Its errors name the variables but never
// quote what they hold.
func (x *xAccount) readSecrets(lookupEnv func(string) (string, bool)) error {
	secrets := []struct {
		key, env string
		dst      *port.Secret
	}{
		{"x.client_secret_env", x.ClientSecretEnv, &x.clientSecret},
		{"x.bearer_token_env", x.BearerTokenEnv, &x.bearerToken},
		{"x.refresh_token_env", x.RefreshTokenEnv, &x.refreshToken},
	}

	for _, s := range secrets {
		value, ok := lookupEnv(s.env)
		if s.env == "" || !ok || value == "" {
			return fmt.Errorf("%s (%s) must name a set environment variable that holds the secret", s.key, envName(s.key))
		}

		secret := port.NewSecret([]byte(value))
		if !secret.Maskable() {
			return fmt.Errorf("%s (%s) must name an environment variable that holds at least %d bytes, since no mask could hide a shorter secret", s.key, envName(s.key), port.MinMaskedBytes)
		}

		*s.dst = secret
	}

	return nil
}
