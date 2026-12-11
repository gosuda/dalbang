package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"filippo.io/age"

	"gosuda.org/dalbang/internal/port"
)

// xTokensFile is the file of the data directory that keeps the newest
// refresh token of the deployment's X account.
const xTokensFile = "x-refresh-token.age"

// xTokens keeps the refresh token the deployment's X account posts with,
// which X replaces on every reply, sealed to the server's vault identity
// in the data directory. Before the first reply it is the one the operator
// configured.
type xTokens struct {
	path     string
	identity *age.HybridIdentity
	initial  port.Secret
}

// xTokenStore is where c's X account keeps its refresh token.
func (c config) xTokenStore() xTokens {
	return xTokens{path: filepath.Join(c.DataDir, xTokensFile), identity: c.Vault.identity, initial: c.X.refreshToken}
}

func (t xTokens) PostingRefreshToken(context.Context) (port.Secret, error) {
	sealed, err := os.ReadFile(filepath.Clean(t.path))

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return t.initial, nil
	case err != nil:
		return port.Secret{}, fmt.Errorf("read the X refresh token: %w", err)
	}

	r, err := age.Decrypt(bytes.NewReader(sealed), t.identity)
	if err != nil {
		return port.Secret{}, fmt.Errorf("open the X refresh token: %w", err)
	}

	plain, err := io.ReadAll(r)
	defer clear(plain)

	if err != nil {
		return port.Secret{}, fmt.Errorf("open the X refresh token: %w", err)
	}

	return port.NewSecret(plain), nil
}

// SetPostingRefreshToken replaces the file whole, so a crash leaves the old
// token or the new one, never part of either.
func (t xTokens) SetPostingRefreshToken(_ context.Context, token port.Secret) error {
	var sealed bytes.Buffer

	w, err := age.Encrypt(&sealed, t.identity.Recipient())
	if err != nil {
		return err
	}

	err = token.Use(func(v []byte) error {
		_, err := w.Write(v)

		return err
	})
	if err = errors.Join(err, w.Close()); err != nil {
		return fmt.Errorf("seal the X refresh token: %w", err)
	}

	next := t.path + ".next"
	if err := os.WriteFile(next, sealed.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write the X refresh token: %w", err)
	}

	return os.Rename(next, t.path)
}
