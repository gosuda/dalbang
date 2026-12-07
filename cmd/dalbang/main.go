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

// serveCommand wires the server before it takes the signal context, since
// the database pool outlives that context, and runs it under the context.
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

	srv, err := openServer(cfg, logger)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return errors.Join(srv.run(ctx), srv.close())
}
