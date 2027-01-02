// Command galactusd is the Galactus control plane. All wiring is in
// internal/app; this file is flags, configuration, logging and signals.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/megakuul/galactus/internal/app"
	"github.com/megakuul/galactus/internal/backup"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/deploy"
)

// version is set at build time with -X main.version=...
var version = "dev"

func main() {
	deploy.MaybeRunInstall()
	backup.MaybeRun()
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("galactusd", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", os.Getenv("GALACTUS_CONFIG"), "path of the JSON config file (default $GALACTUS_CONFIG; without one the built-in defaults apply)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	checkConfig := fs.Bool("check-config", false, "check the configuration, print the result and exit (status 1 if it is invalid)")
	passkeyLink := fs.String("passkey-link", "", "print a link with which `USER` makes a new passkey, for somebody who cannot log in any more, and exit; galactusd has to run")
	projectOwner := fs.String("project-owner", "", "make a user the owner of a project, as `PROJECT=USER`, when its owner is gone, and exit; galactusd has to run")
	logJSON := fs.Bool("log-json", false, "write logs as JSON lines instead of text")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "galactusd: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, version)
		return 0
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "galactusd: config: %v\n", err)
		return 1
	}
	if *checkConfig {
		return printCheck(app.Check(cfg), *configPath, stdout)
	}

	if *passkeyLink != "" || *projectOwner != "" {
		if *passkeyLink != "" && *projectOwner != "" {
			fmt.Fprintln(stderr, "galactusd: one of -passkey-link and -project-owner at a time")
			return 2
		}
		text, err := app.AskServer(cfg, app.ServerRequest{PasskeyLink: *passkeyLink, ProjectOwner: *projectOwner}, 20*time.Second)
		if err != nil {
			fmt.Fprintf(stderr, "galactusd: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, text)
		return 0
	}

	var handler slog.Handler = slog.NewTextHandler(stderr, nil)
	if *logJSON {
		handler = slog.NewJSONHandler(stderr, nil)
	}
	log := slog.New(handler)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	app.Version = version
	a, err := app.New(cfg, log)
	if err != nil {
		log.Error("galactusd cannot start", "error", err)
		return 1
	}

	runCtx, endRun := context.WithCancel(context.Background())
	defer endRun()
	go func() {
		<-ctx.Done()
		// A second signal ends the waiting.
		hold, done := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer done()
		a.AwaitInstalls(hold)
		endRun()
	}()

	code := 0
	if err := a.Run(runCtx); err != nil {
		log.Error("galactusd stops after a failure", "error", err)
		code = 1
	}
	// From here a second signal kills the process the default way, for the
	// case that the shutdown itself hangs.
	stop()

	shutCtx, cancel := context.WithTimeout(context.Background(), app.ShutdownTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Close(shutCtx) }()
	select {
	case err := <-done:
		if err != nil {
			code = 1
		}
	case <-time.After(app.ShutdownTimeout + 2*time.Second):
		// Close waits on other packages; the bound must hold even when one
		// of them ignores its context.
		log.Error("shutdown did not finish in time, exiting anyway", "after", app.ShutdownTimeout)
		return 1
	}
	log.Info("galactusd stopped")
	return code
}

func printCheck(rep app.Report, path string, w io.Writer) int {
	if path == "" {
		path = "built-in defaults (no -config and no $GALACTUS_CONFIG)"
	}
	fmt.Fprintf(w, "configuration: %s\n", path)
	for _, e := range rep.Errors {
		fmt.Fprintf(w, "error: %s\n", e)
	}
	for _, m := range rep.Warnings {
		fmt.Fprintf(w, "warning: %s\n", m)
	}
	if len(rep.Errors) > 0 {
		fmt.Fprintf(w, "invalid: %d error(s), %d warning(s)\n", len(rep.Errors), len(rep.Warnings))
		return 1
	}
	fmt.Fprintf(w, "ok: %d warning(s)\n", len(rep.Warnings))
	return 0
}
