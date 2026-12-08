// Command dalbang is the dalbang server. Its subcommand serve runs the API
// until SIGINT or SIGTERM.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"gosuda.org/dalbang/internal/app"
	httpin "gosuda.org/dalbang/internal/in/http"
)

const usage = "usage: dalbang serve [-config file]"

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	if err := serveCommand(os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "dalbang serve:", err)
		os.Exit(1)
	}
}

// serveCommand binds the listeners before it opens storage or issues a setup
// token, so a start that cannot listen leaves nothing behind, and serves
// until SIGINT or SIGTERM.
func serveCommand(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	configPath := flags.String("config", "", "TOML config `file` (default "+defaultConfigPath+", read when it exists)")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}

		return err
	}

	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; %s", flags.Arg(0), usage)
	}

	cfg, err := loadConfig(*configPath, os.LookupEnv)
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listeners, err := httpin.Listen(ctx, cfg.Listen.http())
	if err != nil {
		return cfg.Listen.explain(err)
	}

	// No computer backend is part of this build, so the server runs no
	// computers and its computer routes say so.
	srv, err := openServer(cfg, app.Computers{}, cfg.agent, logger)
	if err != nil {
		return errors.Join(err, listeners.Close())
	}

	return errors.Join(srv.run(ctx, listeners), srv.close(ctx))
}
