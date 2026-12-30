package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/beint-no/gamal/internal/cli"
	"github.com/beint-no/gamal/internal/proxy"
)

func main() {
	// The proxy container runs this same binary as its server and command line.
	if len(os.Args) > 1 && os.Args[1] == "proxyd" {
		os.Exit(proxy.Main(os.Args[2:], os.Stdout, os.Stderr))
	}
	// Don't terminate on SIGPIPE if the caller disconnects stdout/stderr mid-deploy: writes return
	// EPIPE so failed-container cleanup and deploy lock release still run. Child processes keep
	// SIG_DFL because Notify installs a handler rather than SIG_IGN.
	sigpipe := make(chan os.Signal, 1)
	signal.Notify(sigpipe, syscall.SIGPIPE)
	defer signal.Stop(sigpipe)

	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()
	if err := cli.ExecuteContext(ctx, os.Args[1:]); err != nil {
		os.Exit(1)
	}
}
