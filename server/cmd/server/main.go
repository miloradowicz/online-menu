// Command server is the Online TV Menu server (SPEC §3, §14.2).
//
//	server              runs the server
//	server healthcheck  checks the server running in this container and prints its version
//
// Its configuration comes from the environment and from a file in the secrets folder (package
// config). It logs JSON lines to standard output, where Docker collects them (SPEC §3.2), and stops
// gracefully on SIGTERM, which Docker sends when it stops the container, or on an interrupt (Ctrl+C).
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/miloradowicz/online-tv-menu/server/internal/config"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := command(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	if err != nil {
		os.Exit(1)
	}
}

// command runs what args ask for: the server, or the health check.
func command(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	switch {
	case len(args) == 0:
		return run(ctx, getenv, stdout)
	case len(args) == 1 && args[0] == "healthcheck":
		return runHealthcheck(ctx, getenv, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "usage: server [healthcheck]\n")
		return fmt.Errorf("unknown arguments %q", args)
	}
}

// run runs the server until ctx is cancelled, logging to stdout. It returns an error, already
// logged, when the server can't start or a listener fails.
func run(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	log := slog.New(slog.NewJSONHandler(stdout, nil))

	cfg, err := config.Load(getenv)
	if err != nil {
		log.Error("the configuration is invalid; the server doesn't start", "err", err)
		return err
	}
	s, err := start(ctx, cfg, log)
	if err != nil {
		log.Error("the server can't start", "err", err)
		return err
	}

	log.Info("server started", "version", cfg.Version, "admin", s.adminLn.Addr().String(), "tv", s.tvLn.Addr().String())
	err = s.serve(ctx)
	if err != nil {
		log.Error("server stopped with an error", "version", cfg.Version, "err", err)
		return err
	}
	log.Info("server stopped", "version", cfg.Version)
	return nil
}

// runHealthcheck runs the health check, printing the version to stdout or the problem to stderr.
func runHealthcheck(ctx context.Context, getenv func(string) string, stdout, stderr io.Writer) error {
	cfg, err := config.Load(getenv)
	if err == nil {
		err = healthcheck(ctx, cfg, stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "unhealthy: %v\n", err)
	}
	return err
}
