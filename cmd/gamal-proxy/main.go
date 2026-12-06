package main

import (
	"os"

	"github.com/beint-no/gamal/internal/proxy"
)

func main() {
	os.Exit(proxy.Main(os.Args[1:], os.Stdout, os.Stderr))
}
