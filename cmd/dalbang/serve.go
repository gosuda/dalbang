package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	nethttp "net/http"
	"os"
	"path/filepath"
	"runtime/debug"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/dal"
	httpin "gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/port"
)

// server is dalbang serve wired: storage, the use cases and the HTTP API.
type server struct {
	repo    *dal.Repo
	app     *app.App
	handler nethttp.Handler
	logger  *slog.Logger
}

// openServer wires storage, the use cases and the HTTP API. It takes no
// context because the database pool it opens lives until close, past the
// signal context that run serves under.
func openServer(cfg config, logger *slog.Logger) (*server, error) {
	// The directory holds the database, its backups and the ACME account
	// key, so only its owner may enter it.
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}

	repo, err := dal.Open(filepath.Join(cfg.DataDir, "dalbang.db"))
	if err != nil {
		return nil, err
	}

	// No computer backend is part of this build, so the server runs no
	// computers.
	a, err := app.New(repo, app.Computers{})
	if err != nil {
		return nil, errors.Join(err, repo.Close())
	}

	handler, err := httpin.New(a, cfg.Listen.http(), buildVersion(), logger)
	if err != nil {
		return nil, errors.Join(err, repo.Close())
	}

	return &server{
		repo:    repo,
		app:     a,
		handler: handler,
		logger:  logger,
	}, nil
}

// run migrates storage, logs a setup token while the instance is unclaimed,
// and serves on listeners until ctx ends. The listeners are bound already, so
// a logged token belongs to a server that accepts connections.
func (s *server) run(ctx context.Context, listeners *httpin.Listeners) error {
	err := s.repo.Migrate(ctx)
	if err == nil {
		err = s.announceSetup(ctx)
	}

	if err != nil {
		return errors.Join(err, listeners.Close())
	}

	return httpin.Serve(ctx, listeners, s.handler, s.logger)
}

// announceSetup issues a setup token and logs it, the only time it is
// logged. Each start of an unclaimed instance replaces the token, so only
// the latest log line claims it.
func (s *server) announceSetup(ctx context.Context) error {
	token, err := s.app.IssueSetupToken(ctx)

	switch {
	case errors.Is(err, port.ErrSetupClaimed):
		return nil
	case err != nil:
		return err
	}

	s.logger.InfoContext(ctx, "this instance is unclaimed: claim it with POST /v1/setup, sending this setup token "+
		"with the first admin's email, name and password",
		slog.String("setup_token", token))

	return nil
}

func (s *server) close() error {
	return s.repo.Close()
}

// buildVersion is the module version the binary was built at, which
// GET /v1/version reports.
func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}

	return info.Main.Version
}
