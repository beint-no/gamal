package version

import (
	_ "embed"
	"runtime"
	"strings"
)

// Version is the gamal release. Override at link time with
// -ldflags "-X github.com/beint-no/gamal/internal/version.Version=…".
//
//go:embed VERSION
var Version string

func init() { Version = strings.TrimSpace(Version) }

// ProxyRevision identifies the proxy code in this binary; package proxy sets it.
var ProxyRevision = "dev"

func Runtime() string {
	return runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH
}
