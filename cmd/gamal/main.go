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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := cli.ExecuteContext(ctx, os.Args[1:]); err != nil {
		os.Exit(1)
	}
}
