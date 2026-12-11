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
	"sync"
	"time"

	"github.com/go-co-op/gocron/v2"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/dal"
	httpin "gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/in/web"
	"gosuda.org/dalbang/internal/out/disk"
	"gosuda.org/dalbang/internal/port"
)

// server is dalbang serve wired: storage, the use cases, and the HTTP API
// with the web client.
type server struct {
	repo      *dal.Repo
	app       *app.App
	retention *app.Retention
	handler   nethttp.Handler
	logger    *slog.Logger
}

// computerShutdownWait bounds how long a stop waits for the hibernations of
// the running computers. A checkpoint took 2.6 to 3.5 s in the Wave 0 spikes
// (docs/spikes.md) and the app saves four at a time, so a minute covers some
// sixty computers. A save still under way then is abandoned, and the next
// start finds its computer Failed.
const computerShutdownWait = time.Minute

// openServer wires storage, the use cases with computers as their computer
// backend and the bots' agent that agent builds, and the HTTP API with the
// embedded web client. It takes no context because the database pool it
// opens lives until close, past the signal context that run serves under.
func openServer(cfg config, computers app.Computers, agent agentFor, logger *slog.Logger) (*server, error) {
	// The directory holds the database, its backups and the ACME account
	// key, so only its owner may enter it.
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}

	repo, err := dal.Open(filepath.Join(cfg.DataDir, "dalbang.db"))
	if err != nil {
		return nil, err
	}

	ag, err := agent(repo, logger)
	if err != nil {
		return nil, errors.Join(err, repo.Close())
	}

	ag.VaultIdentity = cfg.Vault.identity

	if ag.Scheduler, err = gocron.NewScheduler(gocron.WithLocation(time.UTC)); err != nil {
		return nil, errors.Join(err, repo.Close())
	}

	release := func(err error) error { return errors.Join(err, ag.Scheduler.Shutdown(), repo.Close()) }

	a, err := app.New(repo, computers, ag, disk.Dir(cfg.DataDir))
	if err != nil {
		return nil, release(err)
	}

	site, err := web.Handler()
	if err != nil {
		return nil, release(err)
	}

	handler, err := httpin.New(a, cfg.Listen.http(), httpin.Build{Version: buildVersion(), Site: site}, logger)
	if err != nil {
		return nil, release(err)
	}

	// With a collector, the sweep keeps every event the export has yet to
	// send.
	return &server{
		repo:      repo,
		app:       a,
		retention: app.NewRetention(repo, ag.Telemetry != nil),
		handler:   handler,
		logger:    logger,
	}, nil
}

// run starts the server and serves on listeners until ctx ends, while the
// telemetry export runs beside it; it returns once the export has stopped,
// so close never closes storage under it. The listeners are bound already,
// so a setup token start logs belongs to a server that accepts
// connections.
func (s *server) run(ctx context.Context, listeners *httpin.Listeners) error {
	if err := s.start(ctx); err != nil {
		return errors.Join(err, listeners.Close())
	}

	exportCtx, stopExport := context.WithCancel(ctx)

	var (
		export    sync.WaitGroup
		exportErr error
	)

	export.Go(func() {
		exportErr = s.app.ExportTelemetry(exportCtx, func(err error) {
			s.logger.WarnContext(exportCtx, "the telemetry export failed and will retry", slog.Any("error", err))
		})
	})

	err := httpin.Serve(ctx, listeners, s.handler, s.logger)
	stopExport()
	export.Wait()

	return errors.Join(err, exportErr)
}

// start migrates storage, settles the computers that ran when the server
// last stopped, resumes the bots' tasks that had not ended, starts the
// routines' scheduler with every stored routine, the channels' listeners and
// the escalation of the attentions, sending the rungs that came due while it
// was down, the computers' daily retention pass and the daily messages
// retention sweep, and logs a setup token while the instance is unclaimed.
func (s *server) start(ctx context.Context) error {
	err := s.repo.Migrate(ctx)
	if err == nil {
		err = s.app.ReconcileComputers(ctx)
	}

	if err == nil {
		err = s.app.ResumeTasks(ctx)
	}

	if err == nil {
		err = s.app.StartRoutines(ctx)
	}

	if err == nil {
		err = s.app.StartChannels(ctx)
	}

	if err == nil {
		err = s.app.StartEscalation(ctx)
	}

	if err == nil {
		s.app.StartComputerRetention(ctx)
		s.retention.Start(ctx)
	}

	if err == nil {
		err = s.announceSetup(ctx)
	}

	return err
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

// close stops the messages retention sweep, then the app: the routines'
// scheduler, the computers' retention pass and the bots' tasks, leaving the
// tasks open for the next start, and hibernates every running computer;
// then it closes storage, which all of them write to. The signal context
// has ended by the time a stop gets here, so the hibernations wait on a
// deadline of their own.
func (s *server) close(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), computerShutdownWait)
	defer cancel()

	s.retention.Stop()
	shutdownErr := s.app.Shutdown(ctx)

	return errors.Join(shutdownErr, s.repo.Close())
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
