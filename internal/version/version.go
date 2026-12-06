package version

import "runtime"

// Version is the gamal release. Override at link time with
// -ldflags "-X github.com/beint-no/gamal/internal/version.Version=…".
var Version = "0.5.0"

// ProxyRevision identifies the proxy code in this binary; package proxy sets it.
var ProxyRevision = "dev"

func Runtime() string {
	return runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH
}
