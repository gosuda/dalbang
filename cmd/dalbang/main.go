// Command dalbang is the dalbang server. Its subcommand serve runs the API
// until SIGINT or SIGTERM. On Linux, serve launches the subcommand computer
// once for each running computer, as that computer's locked gvx worker.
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

	httpin "gosuda.org/dalbang/internal/in/http"
)

const usage = "usage: dalbang serve [-config file]"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	commands := platformCommands()
	commands["serve"] = serveCommand

	command, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	if err := command(os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "dalbang %s: %v\n", os.Args[1], err)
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

	computers, err := cfg.computers(logger)
	if err != nil {
		return errors.Join(err, listeners.Close())
	}

	srv, err := openServer(cfg, computers, cfg.agent, logger)
	if err != nil {
		return errors.Join(err, listeners.Close())
	}

	return errors.Join(srv.run(ctx, listeners), srv.close(ctx))
}
