// Command galactus-cluster-agent runs on every server of a cluster and lets
// another server take over what a dead one ran (internal/clusteragent).
// galactusd brings it there; nothing is to be installed.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/megakuul/galactus/internal/clusteragent"
)

// version is set at build time with -X main.version=...
var version = "dev"

func main() {
	what := ""
	if len(os.Args) == 2 {
		what = os.Args[1]
	}
	var err error
	switch what {
	case "run":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		err = clusteragent.Run(ctx, version, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	case "tell":
		ctx, stop := context.WithTimeout(context.Background(), 40*time.Second)
		defer stop()
		err = clusteragent.Say(ctx, os.Stdin, os.Stdout)
	default:
		fmt.Fprintln(os.Stderr, "usage: galactus-cluster-agent run   (as a service)\n       galactus-cluster-agent tell  (from galactusd, JSON on standard input)")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "galactus-cluster-agent:", err)
		os.Exit(1)
	}
}
